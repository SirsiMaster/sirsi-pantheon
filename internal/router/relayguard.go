package router

// relayguard.go — the backstop for the host relay LaunchDaemon (ai.sirsi.router.relay).
//
// On 2026-12-19 the relay was booted out on the M1 and a bootstrap that raced the asynchronous
// bootout failed, leaving the job unloaded for 26 minutes. KeepAlive does nothing for a job that is
// not loaded, so nothing could bring it back. `sirsi router relay guard` runs as its own root
// LaunchDaemon (ai.sirsi.router.relay-guard) and every ~5 s checks launchd directly. It depends on
// nothing the relay provides: not the spool protocol, the router service, the Ma'at gate,
// agents.json or Horus. It reads only launchd, the relay plist, and directory metadata.
//
//   - not loaded (2 consecutive checks): verify the plist and bootstrap it, retrying with capped
//     backoff; success means loaded AND a pid on a LATER check.
//   - loaded without a pid for over a minute, or a request stalled in a spool lane: kickstart -k,
//     at most once per 5 minutes and never twice for the same stalled file.
//   - bad plist: restore the last-known-good copy (kept root-only, refreshed after 10 healthy minutes).
//
// The plist holds the host token. It is only ever copied file-to-file with O_NOFOLLOW and 0600 from
// creation; its bytes are never logged, hashed into logs, or put in argv or env.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

const (
	// RelayGuardLabel is the launchd label of the guard daemon.
	RelayGuardLabel = "ai.sirsi.router.relay-guard"

	guardRelayProgram = "/usr/local/libexec/sirsi-pantheon/sirsi"
	guardLKGName      = "last-known-good.plist"
	guardRejectedName = "rejected.plist"
	guardHoldName     = "hold"
	guardLockName     = "guard.lock"
	guardKickName     = "last-kick"
	guardLogCap       = 256 << 10

	guardPoll            = 5 * time.Second
	guardKickEvery       = 5 * time.Minute
	guardNoPIDAfter      = time.Minute
	guardLKGHealthy      = 10 * time.Minute
	guardHoldMax         = 30 * time.Minute
	guardBootFailRestore = time.Minute
	guardMaxLanes        = 512
	guardMaxReqFiles     = 256
)

// guardPaths are fixed in production; tests build their own under a temp dir. Nothing here is read
// from config, env or any user-writable place.
type guardPaths struct {
	Plist      string // the relay's plist
	GuardPlist string // this daemon's own plist (reloaded by `guard --once`)
	LockFile   string // the relay lifecycle lock the installer's relay maintenance flocks
	StateDir   string // root-only 0700: last-known-good copy, hold file, guard lock
	Spool      string
	Log        string
	Status     string
	RelayBin   string
	SelfBin    string
}

func defaultGuardPaths() guardPaths {
	self, _ := os.Executable()
	if r, err := filepath.EvalSymlinks(self); err == nil {
		self = r
	}
	return guardPaths{
		Plist:      "/Library/LaunchDaemons/" + RelayLaunchAgentLabel + ".plist",
		GuardPlist: "/Library/LaunchDaemons/" + RelayGuardLabel + ".plist",
		LockFile:   "/Library/LaunchDaemons/." + RelayLaunchAgentLabel + ".plist.lifecycle-lock",
		StateDir:   "/var/db/sirsi-relay-guard",
		Spool:      "/var/sirsipantheon/relay",
		// Not under /var/sirsipantheon: that folder belongs to _sirsipantheon, and root must not append
		// to or rename files in a folder another account controls.
		Log:      "/var/log/sirsi-relay-guard/relay-guard.log",
		Status:   "/var/log/sirsi-relay-guard/status.json",
		RelayBin: guardRelayProgram,
		SelfBin:  self,
	}
}

type guardCounts struct {
	Bootstraps        int `json:"bootstraps"`
	BootstrapFailures int `json:"bootstrap_failures"`
	Restores          int `json:"restores"`
	Kickstarts        int `json:"kickstarts"`
}

// guardStatus is the world-readable status file. No secrets, by construction: fixed strings only.
type guardStatus struct {
	State      string    `json:"state"`
	LastAction string    `json:"last_action"`
	Reason     string    `json:"reason"`
	Updated    time.Time `json:"updated"`
	Loaded     bool      `json:"loaded"`
	// UnclaimedSeconds is the resident guard's current unclaimed window; 45 means stalled.
	UnclaimedSeconds   int         `json:"unclaimed_seconds"`
	RestartsDidNotHelp bool        `json:"restarts_did_not_help"`
	PID                int         `json:"pid"`
	GuardPID           int         `json:"guard_pid"`
	Counts             guardCounts `json:"counts"`
}

type guardPlistInfo struct {
	Label            string   `json:"Label"`
	ProgramArguments []string `json:"ProgramArguments"`
	ProcessType      string   `json:"ProcessType"`
}

type relayGuard struct {
	paths   guardPaths
	rootUID uint32
	run     func(args ...string) ([]byte, error) // launchctl; the seam tests replace
	toJSON  func([]byte) ([]byte, error)         // plist -> JSON; plutil in production
	now     func() time.Time
	sleep   func(time.Duration)
	selfID  os.FileInfo

	oneShot                                  bool
	onceTick, onceStable, onceDeadline, wait time.Duration

	state, reason, lastAction string
	actions                   []string
	counts                    guardCounts
	dirty                     bool
	lastStatusAt              time.Time
	lastLogKey                string
	loaded                    bool
	pid                       int

	notLoaded       int
	verifying       bool
	nextAttempt     time.Time
	backoffN        int
	bootFailSince   time.Time
	enabledTried    bool
	noPidSince      time.Time
	healthySince    time.Time
	healthyPID      int
	healthyID       string
	lkgFor          string
	win             stallWindow
	windowPublished bool
	kickMem         time.Time
}

func newRelayGuard(p guardPaths, rootUID uint32, run func(...string) ([]byte, error), toJSON func([]byte) ([]byte, error), now func() time.Time) *relayGuard {
	g := &relayGuard{paths: p, rootUID: rootUID, run: run, toJSON: toJSON, now: now, sleep: time.Sleep,
		onceTick: time.Second, onceStable: 5 * time.Second, onceDeadline: 25 * time.Second, wait: 10 * time.Second,
		win:   stallWindow{seen: map[string]bool{}, excluded: map[string]bool{}},
		state: "starting", reason: "guard started"}
	if fi, err := os.Lstat(p.SelfBin); err == nil {
		g.selfID = fi
	}
	return g
}

// ---- real launchctl / plutil, absolute paths, empty environment, no shell ----

func guardLaunchctl(args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/launchctl", args...)
	cmd.Env = []string{}
	return cmd.Output()
}

// plutilToJSON converts a plist (XML or binary) to JSON. The plist reaches plutil on stdin only.
func plutilToJSON(b []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/plutil", "-convert", "json", "-o", "-", "-")
	cmd.Env = []string{}
	cmd.Stdin = bytes.NewReader(b)
	return cmd.Output()
}

// ---- trusted file helpers ----

var (
	errGuardNotRegular = errors.New("not a regular file (symlink?)")
	errGuardOwner      = errors.New("not root-owned")
	errGuardMode       = errors.New("unsafe mode")
)

func (g *relayGuard) ownedByRoot(fi os.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && st.Uid == g.rootUID
}

// readTrusted reads a regular, non-symlink, root-owned file whose mode satisfies okMode, through
// O_NOFOLLOW and a same-file check, bounded by max bytes.
func (g *relayGuard) readTrusted(path string, max int64, okMode func(os.FileMode) bool) ([]byte, os.FileInfo, error) {
	li, err := os.Lstat(path)
	if err != nil {
		return nil, nil, err
	}
	if li.Mode()&os.ModeSymlink != 0 || !li.Mode().IsRegular() {
		return nil, nil, errGuardNotRegular
	}
	if !g.ownedByRoot(li) {
		return nil, nil, errGuardOwner
	}
	if !okMode(li.Mode().Perm()) {
		return nil, nil, errGuardMode
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !os.SameFile(li, fi) || fi.Size() > max {
		return nil, nil, errGuardNotRegular
	}
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil || int64(len(b)) > max {
		return nil, nil, errGuardNotRegular
	}
	return b, fi, nil
}

func private(m os.FileMode) bool  { return m&0o077 == 0 }
func exact600(m os.FileMode) bool { return m == 0o600 }

func (g *relayGuard) stateDirOK() bool {
	fi, err := os.Lstat(g.paths.StateDir)
	return err == nil && fi.Mode()&os.ModeSymlink == 0 && fi.IsDir() && g.ownedByRoot(fi) && fi.Mode().Perm() == 0o700
}

// secureBinaryFor refuses a binary, or its directory, that is not root-owned or is writable by others.
func secureBinaryFor(rootUID uint32, what, path string) error {
	own := func(fi os.FileInfo) bool {
		st, ok := fi.Sys().(*syscall.Stat_t)
		return ok && st.Uid == rootUID
	}
	li, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("%s binary unavailable", what)
	}
	if li.Mode()&os.ModeSymlink != 0 || !li.Mode().IsRegular() {
		return fmt.Errorf("%s binary is a symlink or not a regular file", what)
	}
	if !own(li) || li.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%s binary is not root-owned or is writable by others", what)
	}
	di, err := os.Lstat(filepath.Dir(path))
	if err != nil || di.Mode()&os.ModeSymlink != 0 || !di.IsDir() || !own(di) || di.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%s binary directory is not root-owned or is writable by others", what)
	}
	return nil
}

// guardWriteFile creates a fresh temp file in dir (O_EXCL, O_NOFOLLOW, final mode from creation),
// then renames it into place. Safe against a pre-planted symlink at the leaf.
func guardWriteFile(dir, name string, data []byte, mode os.FileMode) error {
	tmp := filepath.Join(dir, fmt.Sprintf(".%s.%d.%d", name, os.Getpid(), time.Now().UnixNano()))
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, mode)
	if err != nil {
		return err
	}
	err = f.Chmod(mode)
	if err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, filepath.Join(dir, name))
	}
	if err != nil {
		_ = os.Remove(tmp)
	}
	return err
}

// ---- logging and status: state changes only, size-capped, never a secret ----

// outDirOK is checked before every log or status write: the folder must be a real directory owned
// by root and not writable by group or others. Root never writes into a folder another account controls.
func (g *relayGuard) outDirOK(file string) bool {
	fi, err := os.Lstat(filepath.Dir(file))
	return err == nil && fi.Mode()&os.ModeSymlink == 0 && fi.IsDir() && g.ownedByRoot(fi) && fi.Mode().Perm()&0o022 == 0
}

func (g *relayGuard) appendLog(line string) {
	if !g.outDirOK(g.paths.Log) {
		return
	}
	if st, err := os.Lstat(g.paths.Log); err == nil && st.Mode().IsRegular() && st.Size()+int64(len(line)) > guardLogCap {
		_ = os.Rename(g.paths.Log, g.paths.Log+".1")
	}
	f, err := os.OpenFile(g.paths.Log, os.O_WRONLY|os.O_APPEND|os.O_CREATE|syscall.O_NOFOLLOW, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return
	}
	_, _ = f.WriteString(line)
}

// event is an action (always logged); setState is a observation (logged only when it changes).
func (g *relayGuard) event(kind, msg string) {
	g.lastAction = kind + ": " + msg
	g.dirty = true
	switch kind {
	case "bootstrap", "restore", "kickstart", "guard-reload":
		g.actions = append(g.actions, kind)
	}
	g.appendLog(fmt.Sprintf("%s %s %s\n", g.now().UTC().Format(time.RFC3339), kind, msg))
}

func (g *relayGuard) setState(state, reason string) {
	g.state, g.reason = state, reason
	if key := state + "|" + reason; key != g.lastLogKey {
		g.lastLogKey = key
		g.dirty = true
		g.appendLog(fmt.Sprintf("%s state=%s reason=%s\n", g.now().UTC().Format(time.RFC3339), state, reason))
	}
}

func (g *relayGuard) flushStatus(now time.Time) {
	if !g.dirty && now.Sub(g.lastStatusAt) < 30*time.Second && !g.lastStatusAt.IsZero() {
		return
	}
	g.dirty, g.lastStatusAt = false, now
	b, err := json.Marshal(guardStatus{State: g.state, LastAction: g.lastAction, Reason: g.reason, Updated: now.UTC(),
		Loaded: g.loaded, PID: g.pid, GuardPID: os.Getpid(), Counts: g.counts,
		UnclaimedSeconds: int(g.win.accrued.Seconds()), RestartsDidNotHelp: g.win.fruitless >= guardMaxFruitless})
	if err == nil && g.outDirOK(g.paths.Status) {
		_ = guardWriteFile(filepath.Dir(g.paths.Status), filepath.Base(g.paths.Status), b, 0o644)
	}
}

// ---- the hold file (intentional stop) ----

// holdActive honors a root-owned, private hold file containing an RFC3339 expiry, for at most 30
// minutes from the file's own mtime, so a forgotten hold cannot disable the guard.
func (g *relayGuard) holdActive(now time.Time) (bool, string) {
	if !g.stateDirOK() {
		return false, ""
	}
	b, fi, err := g.readTrusted(filepath.Join(g.paths.StateDir, guardHoldName), 128, private)
	if err != nil {
		return false, ""
	}
	exp, err := time.Parse(time.RFC3339, strings.TrimSpace(string(b)))
	if err != nil {
		return false, ""
	}
	if limit := fi.ModTime().Add(guardHoldMax); limit.Before(exp) {
		exp = limit
	}
	if !now.Before(exp) {
		return false, ""
	}
	return true, "hold file until " + exp.UTC().Format(time.RFC3339)
}

// writeGuardHold writes the hold file, capped at 30 minutes.
func writeGuardHold(stateDir string, now time.Time, d time.Duration) error {
	if d > guardHoldMax {
		d = guardHoldMax
	}
	if d <= 0 {
		return errors.New("hold duration must be positive")
	}
	return guardWriteFile(stateDir, guardHoldName, []byte(now.Add(d).UTC().Format(time.RFC3339)+"\n"), 0o600)
}

// ---- plist verification, last-known-good ----

func (g *relayGuard) validPlistBytes(b []byte) (bool, string) {
	j, err := g.toJSON(b)
	if err != nil {
		return false, "unparseable"
	}
	var info guardPlistInfo
	if json.Unmarshal(j, &info) != nil {
		return false, "unparseable"
	}
	if info.Label != RelayLaunchAgentLabel {
		return false, "wrong label"
	}
	// /var is a symlink to /private/var, so the same spool may be spelled either way (the Studio's
	// plist uses the /private form). Exactly those two spellings; any other path is a different program.
	spellings := []string{g.paths.Spool}
	if strings.HasPrefix(g.paths.Spool, "/var/") {
		spellings = append(spellings, "/private"+g.paths.Spool)
	}
	a := info.ProgramArguments
	if len(a) == 6 && strings.Join(a[:5], "\x00") == strings.Join([]string{g.paths.RelayBin, "router", "relay", "serve", "--spool"}, "\x00") {
		for _, s := range spellings {
			if a[5] == s {
				return true, ""
			}
		}
	}
	return false, "wrong program"
}

func (g *relayGuard) plistValid() (bool, string) {
	b, _, err := g.readTrusted(g.paths.Plist, 64<<10, exact600)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, "missing"
		}
		return false, err.Error()
	}
	return g.validPlistBytes(b)
}

func (g *relayGuard) plistIdentity() string {
	fi, err := os.Lstat(g.paths.Plist)
	if err != nil {
		return ""
	}
	ino := uint64(0)
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		ino = uint64(st.Ino)
	}
	return fmt.Sprintf("%d/%d/%d", ino, fi.Size(), fi.ModTime().UnixNano())
}

func (g *relayGuard) readLKG() ([]byte, error) {
	if !g.stateDirOK() {
		return nil, errors.New("state directory is not root-only 0700")
	}
	b, _, err := g.readTrusted(filepath.Join(g.paths.StateDir, guardLKGName), 64<<10, exact600)
	if err != nil {
		return nil, errors.New("no usable last-known-good copy")
	}
	if ok, _ := g.validPlistBytes(b); !ok {
		return nil, errors.New("last-known-good copy does not verify")
	}
	return b, nil
}

func (g *relayGuard) restoreLKG(why string) error {
	b, err := g.readLKG()
	if err != nil {
		return err
	}
	if _, serr := os.Lstat(g.paths.Plist); serr == nil {
		_ = os.Rename(g.paths.Plist, filepath.Join(g.paths.StateDir, guardRejectedName)) // best effort; same root-only dir
	}
	if err := guardWriteFile(filepath.Dir(g.paths.Plist), filepath.Base(g.paths.Plist), b, 0o600); err != nil {
		return errors.New("could not write the restored plist")
	}
	g.counts.Restores++
	g.event("restore", "RESTORED the relay plist from the last-known-good copy ("+why+")")
	return nil
}

func (g *relayGuard) refreshLKG() {
	if !g.stateDirOK() {
		return
	}
	cur, _, err := g.readTrusted(g.paths.Plist, 64<<10, exact600)
	if err != nil {
		return
	}
	if ok, _ := g.validPlistBytes(cur); !ok {
		return
	}
	if old, _, err := g.readTrusted(filepath.Join(g.paths.StateDir, guardLKGName), 64<<10, exact600); err == nil && bytes.Equal(old, cur) {
		return
	}
	if guardWriteFile(g.paths.StateDir, guardLKGName, cur, 0o600) == nil {
		g.event("lkg", "refreshed the last-known-good copy after 10 healthy minutes")
	}
}

// ---- launchd observation ----

var guardPIDRE = regexp.MustCompile(`(?m)^\s*pid = ([0-9]+)\s*$`)

func guardPIDOf(out []byte) int {
	m := guardPIDRE.FindSubmatch(out)
	if len(m) != 2 {
		return 0
	}
	n := 0
	for _, c := range m[1] {
		n = n*10 + int(c-'0')
		if n > 1<<30 {
			return 0
		}
	}
	return n
}

func (g *relayGuard) probe() (loaded bool, pid int) {
	out, err := g.run("print", "system/"+RelayLaunchAgentLabel)
	if err != nil {
		return false, 0
	}
	return true, guardPIDOf(out)
}

// lifecycleBusy reports whether the installer's relay maintenance holds its lifecycle lock; the
// guard then keeps its hands off so the two never fight over the same bootout/bootstrap.
func (g *relayGuard) lifecycleBusy() bool {
	f, err := os.OpenFile(g.paths.LockFile, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		return errors.Is(err, syscall.EWOULDBLOCK)
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return false
}

// acquire takes the guard lock shared by the resident guard and `guard --once`.
func (g *relayGuard) acquire(wait time.Duration) (func(), bool) {
	if !g.stateDirOK() {
		return func() {}, true // without a trusted directory there is nothing safe to lock on
	}
	f, err := os.OpenFile(filepath.Join(g.paths.StateDir, guardLockName), os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return func() {}, true
	}
	deadline := g.now().Add(wait)
	for {
		if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil {
			return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); _ = f.Close() }, true
		}
		if !g.now().Before(deadline) {
			_ = f.Close()
			return nil, false
		}
		g.sleep(100 * time.Millisecond)
	}
}

func (g *relayGuard) selfChanged() bool {
	fi, err := os.Lstat(g.paths.SelfBin)
	if err != nil || g.selfID == nil {
		return false
	}
	return !os.SameFile(g.selfID, fi) || fi.Size() != g.selfID.Size() || !fi.ModTime().Equal(g.selfID.ModTime())
}

func (g *relayGuard) checkBinaries() error {
	if err := secureBinaryFor(g.rootUID, "relay", g.paths.RelayBin); err != nil {
		return err
	}
	return secureBinaryFor(g.rootUID, "guard", g.paths.SelfBin)
}

func (g *relayGuard) reset() {
	g.notLoaded, g.verifying, g.noPidSince, g.healthySince = 0, false, time.Time{}, time.Time{}
}

// ---- the stall signal: an "unclaimed window" ----
//
// A live relay claims a request by renaming it from <lane>/req/ into <lane>/inflight/ within about
// 150 ms, BEFORE it forwards. A request that is at least 5 s old and still in req/ is therefore one a
// working relay has not claimed. Clients withdraw their own request after 30 s and retry, so on a
// busy Mac a frozen relay never leaves one old file: it leaves a steady supply of 5-30 s old ones. We
// add up the time of the polls that saw such a request, across different files, since the last sign of
// relay activity:
//
//   - unclaimed poll: some readable request in req/ is >= 5 s old. If claimed work sits in any
//     inflight/ at a counting poll (a slow cloud, or a frozen relay's hung forwards), the window
//     needs 150 s instead of 45 s: a restart turns in-flight requests into OUTCOME UNKNOWN, so the
//     bar is above two forward timeouts plus 30 s (see guardWindowNeedInflight);
//   - activity: the newest modification time of any lane's inflight/, outbox/ or res/ changed (the
//     relay claimed, held or answered something). It resets the window. An empty poll between two
//     requests neither adds nor resets, so sparse clients still accumulate;
//   - a gap of more than 30 s between our own polls (the Mac slept, or this guard was starved) adds
//     nothing, resets the window, and starts a 60 s grace;
//   - stalled at the bar (45 s, or 150 s with in-flight work) added up over at least 5 polls. Slow cloud, no internet (held in outbox/ by a
//     live relay), an idle Mac, a wedged lane beside lanes that keep working, and a healthy relay
//     under constant traffic (its requests are never 5 s old when we look) all fail one condition.
//
// Files present in a window that already earned a restart never count again, so an unreadable
// leftover cannot loop, and after two restarts with no activity between them the guard stops
// restarting on this signal until it sees activity, and says so ("restarts did not help").
const (
	guardUnclaimedAge   = 5 * time.Second
	guardWindowNeed     = 45 * time.Second
	guardWindowPolls    = 5
	guardGapMax         = 30 * time.Second
	guardWakeGrace      = 60 * time.Second
	guardMaxFruitless   = 2
	guardWindowFresh    = 15 * time.Second
	guardWindowFileName = "stall-window"
	// guardWindowNeedInflight is the bar when claimed work sits in any inflight/ at a counting poll.
	// From spool.go: a lane runs up to 8 forwards at once, claims are concurrent with forwards (a
	// claim is a rename into inflight/ as soon as a slot frees), and a forward is bounded by the
	// 25 s client timeout (a never-reached re-dial may add one more attempt: ~50 s). A live relay
	// under a slow cloud, even with every slot hung, therefore claims, holds or answers something
	// within ~50 s, and each of those changes an inflight/, outbox/ or res/ folder, which is
	// activity and resets the window. 150 s with requests waiting 5+ s and not one claim, hold or
	// answer in ANY lane is above two forward timeouts plus 30 s (80 s) and is not a slow cloud.
	guardWindowNeedInflight = 150 * time.Second
)

type stallWindow struct {
	lastPoll, graceUntil, start, newest time.Time
	accrued                             time.Duration
	polls, fruitless                    int
	sawInflight                         bool
	seen, excluded                      map[string]bool
}

func (w *stallWindow) clear() {
	w.accrued, w.polls, w.start, w.seen, w.sawInflight = 0, 0, time.Time{}, map[string]bool{}, false
}

// scanSpool reads directory metadata only: never a request's contents.
func (g *relayGuard) scanSpool(now time.Time) (newest time.Time, inflight bool, files map[string]bool) {
	files = map[string]bool{}
	root, err := os.Lstat(g.paths.Spool)
	if err != nil || root.Mode()&os.ModeSymlink != 0 || !root.IsDir() {
		return
	}
	lanes, err := os.ReadDir(g.paths.Spool)
	if err != nil {
		return
	}
	for i, lane := range lanes {
		if i >= guardMaxLanes {
			break
		}
		if !lane.IsDir() || strings.HasPrefix(lane.Name(), ".") {
			continue
		}
		base := filepath.Join(g.paths.Spool, lane.Name())
		for _, d := range []string{"inflight", "outbox", "res"} {
			fi, err := os.Lstat(filepath.Join(base, d))
			if err != nil || !fi.IsDir() {
				continue
			}
			if d == "inflight" && dirNonEmpty(filepath.Join(base, d)) {
				inflight = true
			}
			if fi.ModTime().After(newest) {
				newest = fi.ModTime()
			}
		}
		reqDir := filepath.Join(base, "req")
		if fi, err := os.Lstat(reqDir); err != nil || !fi.IsDir() {
			continue
		}
		ents, _ := os.ReadDir(reqDir)
		for j, e := range ents {
			if j >= guardMaxReqFiles {
				break
			}
			if !strings.HasSuffix(e.Name(), ".json") {
				continue
			}
			fi, err := os.Lstat(filepath.Join(reqDir, e.Name()))
			if err != nil || !fi.Mode().IsRegular() || fi.ModTime().After(now.Add(time.Minute)) {
				continue
			}
			if now.Sub(fi.ModTime()) >= guardUnclaimedAge {
				files[filepath.Join(reqDir, e.Name())] = true
			}
		}
	}
	return
}

// stallPoll advances the unclaimed window by one poll and reports whether it is stalled.
func (g *relayGuard) stallPoll(now time.Time) bool {
	w := &g.win
	newest, inflight, files := g.scanSpool(now)
	var dt time.Duration
	gap := false
	if !w.lastPoll.IsZero() {
		dt = now.Sub(w.lastPoll)
		gap = dt > guardGapMax
		dt = min(dt, 2*guardPoll)
	}
	w.lastPoll = now
	if gap {
		w.clear()
		w.graceUntil, w.newest = now.Add(guardWakeGrace), newest
		return false
	}
	if newest.After(w.newest) {
		if !w.newest.IsZero() { // activity, not the first look
			w.clear()
			w.fruitless = 0
		}
		w.newest = newest
	}
	// A restart (ours or `guard --once`'s) while this window was open: its files do not count again.
	if !w.start.IsZero() && g.readKick().After(w.start) {
		for f := range w.seen {
			w.excluded[f] = true
		}
		w.clear()
		w.fruitless++
	}
	for f := range w.excluded {
		if !files[f] {
			delete(w.excluded, f)
		}
	}
	if now.Before(w.graceUntil) {
		return false
	}
	n := 0
	for f := range files {
		if !w.excluded[f] {
			n++
			w.seen[f] = true
		}
	}
	if n > 0 {
		if w.start.IsZero() {
			w.start = now
		}
		w.accrued += dt
		w.polls++
		if inflight {
			w.sawInflight = true
		}
	}
	return w.accrued >= w.need() && w.polls >= guardWindowPolls
}

// need is the bar for this window: higher once claimed work was in any inflight/ at a counting poll.
func (w *stallWindow) need() time.Duration {
	if w.sawInflight {
		return guardWindowNeedInflight
	}
	return guardWindowNeed
}

// publishWindow records the resident guard's current window in the root-only state directory so
// `guard --once` (which cannot watch for 45 s itself) can act on it. Written only while there is
// something to say.
func (g *relayGuard) publishWindow(now time.Time) {
	w := &g.win
	if w.accrued == 0 && !g.windowPublished {
		return
	}
	g.windowPublished = w.accrued > 0
	if g.stateDirOK() {
		_ = guardWriteFile(g.paths.StateDir, guardWindowFileName, []byte(fmt.Sprintf("%s\t%d\t%d\t%d\t%d\n",
			now.UTC().Format(time.RFC3339), int(w.accrued.Seconds()), w.polls, w.fruitless, int(w.need().Seconds()))), 0o600)
	}
}

// residentSaysStalled reads the resident guard's own, fresh verdict.
func (g *relayGuard) residentSaysStalled(now time.Time) bool {
	if !g.stateDirOK() {
		return false
	}
	b, _, err := g.readTrusted(filepath.Join(g.paths.StateDir, guardWindowFileName), 256, private)
	if err != nil {
		return false
	}
	f := strings.Fields(string(b))
	if len(f) != 5 {
		return false
	}
	ts, err := time.Parse(time.RFC3339, f[0])
	var secs, polls, fruitless, need int
	_, e1 := fmt.Sscanf(f[1], "%d", &secs)
	_, e2 := fmt.Sscanf(f[2], "%d", &polls)
	_, e3 := fmt.Sscanf(f[3], "%d", &fruitless)
	_, e4 := fmt.Sscanf(f[4], "%d", &need)
	// The record carries its own bar (45 s, or 150 s with claimed work in flight); it can never be
	// read as lower than the 45 s floor.
	bar := max(time.Duration(need)*time.Second, guardWindowNeed)
	return err == nil && e1 == nil && e2 == nil && e3 == nil && e4 == nil && now.Sub(ts) <= guardWindowFresh && ts.Sub(now) < time.Minute &&
		time.Duration(secs)*time.Second >= bar && polls >= guardWindowPolls && fruitless < guardMaxFruitless
}

func dirNonEmpty(p string) bool {
	f, err := os.Open(p)
	if err != nil {
		return false
	}
	defer f.Close()
	names, _ := f.Readdirnames(1)
	return len(names) > 0
}

// ---- actions ----

func (g *relayGuard) readKick() time.Time {
	last := g.kickMem
	if g.stateDirOK() {
		if b, _, err := g.readTrusted(filepath.Join(g.paths.StateDir, guardKickName), 4096, private); err == nil {
			if t, err := time.Parse(time.RFC3339, strings.TrimSpace(string(b))); err == nil && t.After(last) {
				last = t
			}
		}
	}
	return last
}

// kick restarts the relay (kickstart -k), at most once per 5 minutes across the resident guard and
// `guard --once` (the record is in the root-only state directory).
func (g *relayGuard) kick(now time.Time, why string) {
	if last := g.readKick(); !last.IsZero() && now.Sub(last) < guardKickEvery {
		return
	}
	if _, err := g.run("kickstart", "-k", "system/"+RelayLaunchAgentLabel); err != nil {
		g.event("kickstart-failed", "launchctl kickstart failed")
		return
	}
	g.counts.Kickstarts++
	g.kickMem = now
	if g.stateDirOK() {
		_ = guardWriteFile(g.paths.StateDir, guardKickName, []byte(now.UTC().Format(time.RFC3339)+"\n"), 0o600)
	}
	g.event("kickstart", "restarted the relay: "+why)
}

func (g *relayGuard) backoff(now time.Time) {
	g.backoffN++
	d := guardPoll << (g.backoffN - 1)
	if g.backoffN > 4 || d > 30*time.Second {
		d = 30 * time.Second
	}
	g.nextAttempt = now.Add(d)
}

func (g *relayGuard) recoverRelay(now time.Time) {
	if now.Before(g.nextAttempt) {
		return
	}
	ok, why := g.plistValid()
	switch {
	case !ok:
		if err := g.restoreLKG(why); err != nil {
			g.setState("refused", "relay plist unusable ("+why+") and "+err.Error())
			g.backoff(now)
			return
		}
		g.bootFailSince = time.Time{}
	case !g.bootFailSince.IsZero() && now.Sub(g.bootFailSince) >= guardBootFailRestore:
		// Bootstrap of the current plist has failed for over a minute. Restore only when a verified
		// copy exists that differs; a valid plist that merely differs is otherwise never touched.
		if lkg, err := g.readLKG(); err == nil {
			if cur, _, rerr := g.readTrusted(g.paths.Plist, 64<<10, exact600); rerr != nil || !bytes.Equal(cur, lkg) {
				if g.restoreLKG("bootstrap of the current plist failed for over a minute") == nil {
					g.bootFailSince = time.Time{}
				}
			}
		}
	}
	g.setState("recovering", "relay not loaded; bootstrapping")
	if g.backoffN > 0 && !g.enabledTried {
		g.enabledTried = true
		_, _ = g.run("enable", "system/"+RelayLaunchAgentLabel) // a persistently disabled label cannot bootstrap
	}
	if _, err := g.run("bootstrap", "system", g.paths.Plist); err != nil {
		g.counts.BootstrapFailures++
		if g.bootFailSince.IsZero() {
			g.bootFailSince = now
		}
		g.backoff(now)
		g.event("bootstrap-failed", fmt.Sprintf("launchctl bootstrap failed (retry %d)", g.backoffN))
		return
	}
	g.counts.Bootstraps++
	g.verifying = true
	g.nextAttempt = now
	g.event("bootstrap", "bootstrapped the relay; waiting for a pid on a later check")
}

// Step is one guard evaluation. It returns true when the guard should exit so launchd starts the
// replacement binary. The resident guard skips a step while `guard --once` holds the lock.
func (g *relayGuard) Step() (exit bool) {
	rel, ok := g.acquire(0)
	if !ok {
		return false
	}
	defer rel()
	return g.stepLocked()
}

func (g *relayGuard) stepLocked() (exit bool) {
	defer func() {
		if r := recover(); r != nil {
			g.event("panic", "guard step recovered from a panic")
		}
	}()
	now := g.now()
	if !g.oneShot && g.selfChanged() {
		g.event("exit", "guard binary replaced; exiting so launchd starts the new one")
		return true
	}
	defer func() { g.flushStatus(now) }()
	if held, why := g.holdActive(now); held {
		g.reset()
		g.setState("held", why)
		return false
	}
	if g.lifecycleBusy() {
		g.reset()
		g.setState("maintenance", "relay lifecycle lock held by the installer; not acting")
		return false
	}
	if err := g.checkBinaries(); err != nil {
		g.setState("refused", err.Error())
		return false
	}
	loaded, pid := g.probe()
	g.loaded, g.pid = loaded, pid
	if !loaded {
		g.healthySince, g.noPidSince = time.Time{}, time.Time{}
		g.notLoaded++
		if g.verifying && g.notLoaded < 2 {
			g.notLoaded = 2 // bootstrap exit 0 was not success: the job vanished again
		}
		if g.notLoaded < 2 {
			g.setState("recovering", "relay not loaded (1 check)")
			return false
		}
		g.recoverRelay(now)
		return false
	}
	g.notLoaded = 0
	if pid == 0 {
		g.healthySince = time.Time{}
		if g.noPidSince.IsZero() {
			g.noPidSince = now
		}
		g.setState("starting", "relay loaded without a pid")
		if now.Sub(g.noPidSince) >= guardNoPIDAfter {
			g.kick(now, "loaded without a pid for over a minute")
		}
		return false
	}
	g.noPidSince = time.Time{}
	if g.verifying {
		g.verifying, g.backoffN, g.enabledTried, g.bootFailSince = false, 0, false, time.Time{}
		g.event("recovered", "relay is loaded with a pid")
	}
	g.bootFailSince = time.Time{}
	if id := g.plistIdentity(); pid != g.healthyPID || id != g.healthyID || g.healthySince.IsZero() {
		g.healthyPID, g.healthyID, g.healthySince = pid, id, now
	}
	stalled := g.stallPoll(now) || (g.oneShot && g.residentSaysStalled(now))
	g.publishWindow(now)
	if g.win.fruitless >= guardMaxFruitless {
		g.setState("degraded", "restarts did not help: the relay was restarted twice with no activity in between; not restarting again until it shows activity")
	} else {
		g.setState("healthy", "relay loaded with a pid")
	}
	if key := fmt.Sprint(g.healthyPID, g.healthyID); now.Sub(g.healthySince) >= guardLKGHealthy && g.lkgFor != key {
		g.lkgFor = key
		g.refreshLKG()
	}
	if stalled && g.win.fruitless < guardMaxFruitless {
		g.kick(now, "requests stayed unclaimed (45 s of polling, 150 s with work in flight) with no relay activity in any lane")
	}
	return false
}

// RunRelayGuard is the resident daemon loop.
func RunRelayGuard(ctx context.Context) error {
	if os.Geteuid() != 0 {
		return errors.New("relay guard: must run as root (it is a system LaunchDaemon)")
	}
	g := newRelayGuard(defaultGuardPaths(), 0, guardLaunchctl, plutilToJSON, time.Now)
	if !g.stateDirOK() {
		_ = os.Mkdir(g.paths.StateDir, 0o700)
		_ = os.Chmod(g.paths.StateDir, 0o700)
	}
	g.event("start", "guard started")
	t := time.NewTicker(guardPoll)
	defer t.Stop()
	for {
		if g.Step() {
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

// ---- `guard --once`: one bounded evaluation for a remote caller ----

// Exit codes of `guard --once`.
const (
	GuardOnceHealthy  = 0
	GuardOnceRepaired = 10
	GuardOnceHeld     = 11
	GuardOnceFailed   = 12
	GuardOnceCannot   = 13
)

type guardOnceResult struct {
	Code   int    `json:"-"`
	State  string `json:"state"`
	Action string `json:"action"`
	Reason string `json:"reason"`
}

func (r guardOnceResult) line() string {
	b, _ := json.Marshal(r)
	return string(b)
}

// once evaluates and repairs through exactly the resident guard's decision code (stepLocked),
// holding the same lock, then waits (bounded) for the relay to be loaded with a stable pid, and
// reloads the resident guard daemon if it is not loaded. It never restarts a relay that looks
// loaded with a pid just because the caller could not reach the Mac: only the stall rule decides.
func (g *relayGuard) once() guardOnceResult {
	g.oneShot = true
	rel, ok := g.acquire(g.wait)
	if !ok {
		return guardOnceResult{GuardOnceCannot, "cannot-act", "none", "another guard evaluation holds the lock"}
	}
	defer rel()
	end := g.now().Add(g.onceDeadline)
	var stableSince time.Time
	stablePID := 0
	var relay guardOnceResult
	for {
		g.stepLocked()
		now := g.now()
		if g.state == "held" || g.state == "maintenance" {
			return guardOnceResult{GuardOnceHeld, g.state, "none", g.reason}
		}
		if g.state == "refused" {
			return guardOnceResult{GuardOnceCannot, "refused", "none", g.reason}
		}
		if g.state == "healthy" {
			if g.healthyPID != stablePID || stableSince.IsZero() {
				stablePID, stableSince = g.healthyPID, now
			}
			if now.Sub(stableSince) >= g.onceStable {
				relay = guardOnceResult{GuardOnceHealthy, "healthy", "", "relay loaded with a stable pid"}
				break
			}
		} else {
			stablePID, stableSince = 0, time.Time{}
		}
		if now.After(end) {
			relay = guardOnceResult{GuardOnceFailed, g.state, "", "relay not loaded with a stable pid within the time bound: " + g.reason}
			break
		}
		g.sleep(g.onceTick)
	}
	guardRes := g.ensureGuardDaemon()
	res := relay
	if guardRes.Code > res.Code {
		res = guardRes
	}
	acts := map[string]bool{}
	var names []string
	for _, a := range g.actions {
		if !acts[a] {
			acts[a] = true
			names = append(names, a)
		}
	}
	res.Action = "none"
	if len(names) > 0 {
		res.Action = strings.Join(names, "+")
	}
	if res.Code == GuardOnceHealthy && len(names) > 0 {
		res.Code, res.State, res.Reason = GuardOnceRepaired, "repaired", "relay is loaded with a stable pid after: "+res.Action
	}
	return res
}

func (g *relayGuard) ensureGuardDaemon() guardOnceResult {
	ok := guardOnceResult{Code: GuardOnceHealthy}
	if _, err := g.run("print", "system/"+RelayGuardLabel); err == nil {
		return ok
	}
	if _, _, err := g.readTrusted(g.paths.GuardPlist, 64<<10, func(m os.FileMode) bool { return m&0o022 == 0 }); err != nil {
		return guardOnceResult{GuardOnceCannot, "refused", "", "guard daemon is not loaded and its plist is missing or unsafe"}
	}
	if _, err := g.run("bootstrap", "system", g.paths.GuardPlist); err != nil {
		return guardOnceResult{GuardOnceFailed, "failed", "", "guard daemon is not loaded and bootstrap failed"}
	}
	g.event("guard-reload", "reloaded the resident guard daemon")
	return ok
}

type guardSudoRun func(argv []string) (code int, stdout []byte, err error)

func realGuardSudo(argv []string) (int, []byte, error) {
	cmd := exec.Command(argv[0], argv[1:]...) // #nosec G204 -- fixed argv: sudo, -n, our own root-owned binary, fixed words
	cmd.Env = []string{}
	out, err := cmd.Output()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), out, nil
	}
	return 0, out, err
}

// onceViaSudo re-executes this same binary through sudo -n with the fixed argv. Nothing else is
// passed: no environment, no input.
func onceViaSudo(rootUID uint32, self string, run guardSudoRun) (int, string) {
	cannot := func(reason string) (int, string) {
		return GuardOnceCannot, guardOnceResult{GuardOnceCannot, "cannot-act", "none", reason}.line()
	}
	if err := secureBinaryFor(rootUID, "guard", self); err != nil {
		return cannot(err.Error())
	}
	code, out, err := run([]string{"/usr/bin/sudo", "-n", self, "router", "relay", "guard", "--once"})
	if err != nil {
		return cannot("could not run sudo")
	}
	line := strings.TrimSpace(string(out))
	if i := strings.LastIndex(line, "\n"); i >= 0 {
		line = line[i+1:]
	}
	var parsed guardOnceResult
	valid := code == 0 || (code >= GuardOnceRepaired && code <= GuardOnceCannot)
	if !valid || json.Unmarshal([]byte(line), &parsed) != nil || parsed.State == "" {
		return cannot("sudo refused or failed (non-interactive sudo is required)")
	}
	return code, line
}

// RunRelayGuardOnce implements `guard --once`: it returns the exit code and the one JSON line.
func RunRelayGuardOnce() (int, string) {
	if os.Geteuid() != 0 {
		self, err := os.Executable()
		if err == nil {
			self, err = filepath.EvalSymlinks(self)
		}
		if err != nil {
			return GuardOnceCannot, guardOnceResult{GuardOnceCannot, "cannot-act", "none", "cannot resolve own binary"}.line()
		}
		return onceViaSudo(0, self, realGuardSudo)
	}
	g := newRelayGuard(defaultGuardPaths(), 0, guardLaunchctl, plutilToJSON, time.Now)
	r := g.once()
	return r.Code, r.line()
}

// WriteRelayGuardHold implements `guard hold`: it pauses the guard for at most 30 minutes.
func WriteRelayGuardHold(d time.Duration) error {
	if os.Geteuid() != 0 {
		return errors.New("relay guard hold: must run as root")
	}
	p := defaultGuardPaths()
	g := newRelayGuard(p, 0, guardLaunchctl, plutilToJSON, time.Now)
	if !g.stateDirOK() {
		return errors.New("relay guard hold: " + p.StateDir + " is missing or not root-only 0700; run `sirsi router relay guard install`")
	}
	return writeGuardHold(p.StateDir, time.Now(), d)
}

// ---- install ----

// renderGuardPlist renders the guard daemon's plist. ProcessType is Standard and never Background.
func renderGuardPlist(bin, errPath string) string {
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>%s</string>
  <key>ProgramArguments</key>
  <array>
    <string>%s</string>
    <string>router</string>
    <string>relay</string>
    <string>guard</string>
  </array>
  <key>KeepAlive</key>
  <true/>
  <key>RunAtLoad</key>
  <true/>
  <key>ThrottleInterval</key>
  <integer>10</integer>
  <key>ProcessType</key>
  <string>Standard</string>
  <key>StandardOutPath</key>
  <string>%s</string>
  <key>StandardErrorPath</key>
  <string>%s</string>
</dict>
</plist>
`, RelayGuardLabel, escapeXML(bin), escapeXML(errPath), escapeXML(errPath))
}

type guardInstaller struct {
	paths    guardPaths
	rootUID  uint32
	run      func(args ...string) ([]byte, error)
	sleep    func(time.Duration)
	plistDir string
	selfExe  string
}

func (in guardInstaller) install() error {
	if filepath.Clean(in.selfExe) != filepath.Clean(in.paths.RelayBin) {
		return fmt.Errorf("relay guard install: run it from %s (the signed system copy), not %s", in.paths.RelayBin, in.selfExe)
	}
	if err := secureBinaryFor(in.rootUID, "system", in.paths.RelayBin); err != nil {
		return fmt.Errorf("relay guard install: %w", err)
	}
	if fi, err := os.Lstat(in.paths.StateDir); errors.Is(err, fs.ErrNotExist) {
		if err := os.Mkdir(in.paths.StateDir, 0o700); err != nil {
			return fmt.Errorf("relay guard install: %w", err)
		}
		_ = os.Chmod(in.paths.StateDir, 0o700)
	} else if err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return errors.New("relay guard install: state directory is not a plain directory")
	} else {
		_ = os.Chmod(in.paths.StateDir, 0o700)
	}
	// The log folder is root-owned and 0755 (never a folder another account controls); the guard
	// re-checks it before every write.
	logDir := filepath.Dir(in.paths.Log)
	if fi, err := os.Lstat(logDir); errors.Is(err, fs.ErrNotExist) {
		if err := os.Mkdir(logDir, 0o755); err != nil {
			return fmt.Errorf("relay guard install: %w", err)
		}
		_ = os.Chmod(logDir, 0o755)
	} else if err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() || !(&relayGuard{rootUID: in.rootUID}).ownedByRoot(fi) {
		return errors.New("relay guard install: " + logDir + " is not a root-owned directory")
	} else {
		_ = os.Chmod(logDir, 0o755)
	}
	plist := filepath.Join(in.plistDir, RelayGuardLabel+".plist")
	if err := guardWriteFile(in.plistDir, RelayGuardLabel+".plist", []byte(renderGuardPlist(in.paths.RelayBin, filepath.Join(logDir, "guard.err"))), 0o644); err != nil {
		return fmt.Errorf("relay guard install: write plist: %w", err)
	}
	target := "system/" + RelayGuardLabel
	loaded := func() bool { _, err := in.run("print", target); return err == nil }
	if loaded() {
		_, _ = in.run("bootout", target)
		for i := 0; i < 50 && loaded(); i++ {
			in.sleep(200 * time.Millisecond)
		}
		if loaded() {
			return errors.New("relay guard install: the previous guard is still leaving; re-run in a moment")
		}
	}
	var err error
	for i := 0; i < 30; i++ {
		if _, err = in.run("bootstrap", "system", plist); err == nil {
			break
		}
		in.sleep(time.Second)
	}
	if err != nil {
		return errors.New("relay guard install: bootstrap kept failing")
	}
	for i := 0; i < 15; i++ {
		if out, perr := in.run("print", target); perr == nil && guardPIDOf(out) > 0 {
			return nil
		}
		in.sleep(time.Second)
	}
	return errors.New("relay guard install: loaded but no pid appeared")
}

// InstallRelayGuard installs or refreshes the guard daemon. Root only; idempotent; replaces a
// running guard (bootout, wait, bootstrap) so an update runs the new binary. It never touches the relay.
func InstallRelayGuard() error {
	if os.Geteuid() != 0 {
		return errors.New("relay guard install: must run as root (sudo)")
	}
	self, err := os.Executable()
	if err == nil {
		self, err = filepath.EvalSymlinks(self)
	}
	if err != nil {
		return fmt.Errorf("relay guard install: %w", err)
	}
	return guardInstaller{paths: defaultGuardPaths(), rootUID: 0, run: guardLaunchctl, sleep: time.Sleep,
		plistDir: "/Library/LaunchDaemons", selfExe: self}.install()
}
