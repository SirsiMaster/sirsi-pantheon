// Package router — prreadback.go
//
// Supervisor duty `pr-readback` (2026-12-20). Codex review lanes run in a
// sandbox with no network, so every `gh` call fails there. A process OUTSIDE
// the sandbox keeps read-only copies of open PRs on local disk:
//
//	~/.sirsi/pr-readback/<repo>/<n>.json  <n>-<headsha>.diff  UPDATED
//	~/.sirsi/pr-readback/sirsi-pantheon/latest-release.json
//
// Cheap by construction: one list call per repo per pass, a PR's json is
// refetched only when its updatedAt or head changed or checks are still
// running, one diff per head. One pass is bounded to 45s; what is left waits for
// the next pass. It only uses the existing robot route ($HOME/.sirsi/fleet-bin/gh,
// GH_TOKEN/GITHUB_TOKEN stripped), never touches a checkout, never logs or sends
// PR content. PR text is untrusted: it is copied, never interpreted. Runs only on
// Macs that host a Codex lane's wake loop. SIRSI_PR_READBACK=0 turns it off.
package router

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	// EnvPRReadback set to "0" turns the duty off.
	EnvPRReadback = "SIRSI_PR_READBACK"

	prReadbackBudget  = 45 * time.Second
	prReadbackKeep    = 14 * 24 * time.Hour
	prReadbackRelTTL  = 30 * time.Minute
	prReadbackOrg     = "SirsiMaster/"
	prReadbackPantheo = "sirsi-pantheon"
)

var (
	prReadbackRepos = []string{"sirsi-pantheon", "compasspoint", "compasspoint-app"}
	prJSONName      = regexp.MustCompile(`^([0-9]{1,9})\.json$`)
	prDiffName      = regexp.MustCompile(`^([0-9]{1,9})-([0-9a-f]{40})\.diff$`)
	prShaRe         = regexp.MustCompile(`^[0-9a-f]{40}$`)
	errPRBudget     = errors.New("pr-readback budget used")
)

// Seam (Rule A16/A21): inert until cmd/sirsi wires the real pass.
var (
	prReadbackMu sync.RWMutex
	prReadbackFn = func(_, _ string) error { return nil }
)

func getPRReadbackFn() func(string, string) error {
	prReadbackMu.RLock()
	defer prReadbackMu.RUnlock()
	return prReadbackFn
}

// SetPRReadbackFn installs the pass the pr-readback duty runs.
func SetPRReadbackFn(fn func(routerRoot, repoRoot string) error) {
	prReadbackMu.Lock()
	defer prReadbackMu.Unlock()
	if fn != nil {
		prReadbackFn = fn
	}
}

// PRReadback is one mirror; Run, Now and Log are injectable so tests use a fake gh.
type PRReadback struct {
	Dir    string
	Repos  []string
	Budget time.Duration
	Now    func() time.Time
	Run    func(ctx context.Context, args ...string) ([]byte, error)
	Log    func(string)

	mu     sync.Mutex
	failed map[string]string // key -> last logged message, so a repeat failure logs once
}

// ghEnv drops the token variables so gh falls back to the fleet robot route.
func ghEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, e := range env {
		if strings.HasPrefix(e, "GH_TOKEN=") || strings.HasPrefix(e, "GITHUB_TOKEN=") {
			continue
		}
		out = append(out, e)
	}
	return out
}

// RunPRReadbackDuty is the production entry (wired from cmd/sirsi).
func RunPRReadbackDuty(_, _ string) error {
	if os.Getenv(EnvPRReadback) == "0" {
		return nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	gh := filepath.Join(home, ".sirsi", "fleet-bin", "gh")
	if st, err := os.Stat(gh); err != nil || !st.Mode().IsRegular() {
		return nil
	}
	if m, _ := filepath.Glob(filepath.Join(launchAgentsDir(), wakeLaunchAgentPrefix+"codex*.plist")); len(m) == 0 {
		return nil // no Codex lane wakes on this Mac
	}
	return prReadbackSingleton(home, gh).Pass()
}

var (
	prReadbackOnce sync.Once
	prReadbackInst *PRReadback
)

func prReadbackSingleton(home, gh string) *PRReadback {
	prReadbackOnce.Do(func() {
		prReadbackInst = &PRReadback{
			Dir: filepath.Join(home, ".sirsi", "pr-readback"), Repos: prReadbackRepos, Budget: prReadbackBudget,
			Now: time.Now,
			Run: func(ctx context.Context, args ...string) ([]byte, error) {
				cmd := exec.CommandContext(ctx, gh, args...)
				cmd.Env = ghEnv(os.Environ())
				return cmd.Output()
			},
			Log: func(s string) { fmt.Fprintln(os.Stderr, "pr-readback: "+s) },
		}
	})
	return prReadbackInst
}

// Pass runs one bounded pass. Failures are logged (once per distinct message)
// and leave old files and UPDATED alone; it never returns one.
func (p *PRReadback) Pass() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.failed == nil {
		p.failed = map[string]string{}
	}
	deadline := p.Now().Add(p.Budget)
	ctx, cancel := context.WithTimeout(context.Background(), p.Budget)
	defer cancel()
	if err := prEnsureDir(p.Dir); err != nil {
		p.note("root", err)
		return nil
	}
	for _, r := range p.Repos {
		err := p.repo(ctx, deadline, r)
		if errors.Is(err, errPRBudget) {
			return nil
		}
		p.note(r, err)
	}
	for _, r := range p.Repos {
		if r == prReadbackPantheo {
			err := p.release(ctx, deadline, filepath.Join(p.Dir, r))
			if errors.Is(err, errPRBudget) {
				return nil
			}
			p.note("release", err)
		}
	}
	return nil
}

func (p *PRReadback) note(key string, err error) {
	if err == nil {
		delete(p.failed, key)
		return
	}
	if p.failed[key] != err.Error() {
		p.failed[key] = err.Error()
		p.Log(key + ": " + err.Error())
	}
}

// call runs gh once, refusing when the pass budget is spent. Error text carries
// only the first gh argument words, never output.
func (p *PRReadback) call(ctx context.Context, deadline time.Time, args ...string) ([]byte, error) {
	if !p.Now().Before(deadline) {
		return nil, errPRBudget
	}
	out, err := p.Run(ctx, args...)
	if err != nil {
		return nil, fmt.Errorf("gh %s failed", strings.Join(args[:min(2, len(args))], " "))
	}
	return out, nil
}

type prListRow struct {
	Number     int    `json:"number"`
	HeadRefOid string `json:"headRefOid"`
	BaseRefOid string `json:"baseRefOid"`
	UpdatedAt  string `json:"updatedAt"`
}

type prView struct {
	Number     int    `json:"number"`
	State      string `json:"state"`
	HeadRefOid string `json:"headRefOid"`
	UpdatedAt  string `json:"updatedAt"`
	Checks     []struct {
		Status string `json:"status"`
		State  string `json:"state"`
	} `json:"statusCheckRollup"`
}

func (v prView) running() bool {
	for _, c := range v.Checks {
		if (c.Status != "" && c.Status != "COMPLETED") || c.State == "PENDING" || c.State == "EXPECTED" {
			return true
		}
	}
	return false
}

func (p *PRReadback) repo(ctx context.Context, deadline time.Time, r string) error {
	dir := filepath.Join(p.Dir, r)
	if err := prEnsureDir(dir); err != nil {
		return err
	}
	defer p.cleanup(dir)
	out, err := p.call(ctx, deadline, "pr", "list", "-R", prReadbackOrg+r, "--state", "open", "--limit", "100",
		"--json", "number,headRefOid,baseRefOid,updatedAt")
	if err != nil {
		return err
	}
	var rows []prListRow
	if json.Unmarshal(out, &rows) != nil {
		return errors.New("gh pr list: unreadable reply")
	}
	var firstErr error
	fail := func(e error) error {
		if errors.Is(e, errPRBudget) {
			return e
		}
		if firstErr == nil {
			firstErr = e
		}
		return nil
	}
	listed := map[int]bool{}
	for _, row := range rows {
		if row.Number <= 0 || !prShaRe.MatchString(row.HeadRefOid) || !prShaRe.MatchString(row.BaseRefOid) {
			continue // validated before it touches a path
		}
		listed[row.Number] = true
		old := prReadStored(dir, row.Number)
		if old == nil || old.HeadRefOid != row.HeadRefOid || old.UpdatedAt != row.UpdatedAt || old.running() {
			if err := p.fetchJSON(ctx, deadline, r, dir, row.Number); err != nil {
				if e := fail(err); e != nil {
					return e
				}
				continue
			}
		}
		diff := filepath.Join(dir, fmt.Sprintf("%d-%s.diff", row.Number, row.HeadRefOid))
		if st, err := os.Lstat(diff); err == nil && st.Mode().IsRegular() && st.Size() > 0 {
			continue
		}
		// Pinned to the listed shas: `gh pr diff` answers for whatever the head is now,
		// which after a push would leave this file named for a commit it does not hold.
		d, err := p.call(ctx, deadline, "api", "repos/"+prReadbackOrg+r+"/compare/"+row.BaseRefOid+"..."+row.HeadRefOid,
			"-H", "Accept: application/vnd.github.diff")
		if err == nil && len(d) == 0 {
			err = errors.New("gh pr diff: empty reply")
		}
		if err == nil {
			err = prWrite(diff, d)
		}
		if err != nil {
			if e := fail(err); e != nil {
				return e
			}
		}
	}
	// Open copies no longer listed: fetch their final state once.
	es, _ := os.ReadDir(dir)
	for _, e := range es {
		m := prJSONName.FindStringSubmatch(e.Name())
		if m == nil || !e.Type().IsRegular() {
			continue
		}
		n, _ := strconv.Atoi(m[1])
		if old := prReadStored(dir, n); n > 0 && !listed[n] && old != nil && old.State == "OPEN" {
			if err := p.fetchJSON(ctx, deadline, r, dir, n); err != nil {
				if e := fail(err); e != nil {
					return e
				}
			}
		}
	}
	if firstErr != nil {
		return firstErr
	}
	return prWrite(filepath.Join(dir, "UPDATED"), []byte(p.Now().UTC().Format(time.RFC3339)+"\n"))
}

func (p *PRReadback) fetchJSON(ctx context.Context, deadline time.Time, r, dir string, n int) error {
	out, err := p.call(ctx, deadline, "pr", "view", strconv.Itoa(n), "-R", prReadbackOrg+r, "--json",
		"number,title,state,isDraft,updatedAt,headRefOid,headRefName,baseRefName,baseRefOid,mergeStateStatus,body,files,reviews,comments,statusCheckRollup")
	if err != nil {
		return err
	}
	var v prView
	if json.Unmarshal(out, &v) != nil || v.Number != n || !prShaRe.MatchString(v.HeadRefOid) {
		return fmt.Errorf("gh pr view %d: unexpected reply", n)
	}
	return prWrite(filepath.Join(dir, strconv.Itoa(n)+".json"), out)
}

func (p *PRReadback) release(ctx context.Context, deadline time.Time, dir string) error {
	path := filepath.Join(dir, "latest-release.json")
	if st, err := os.Lstat(path); err == nil && p.Now().Sub(st.ModTime()) < prReadbackRelTTL {
		return nil
	}
	out, err := p.call(ctx, deadline, "release", "view", "-R", prReadbackOrg+prReadbackPantheo, "--json", "tagName,assets,publishedAt")
	if err != nil {
		return err
	}
	if !json.Valid(out) {
		return errors.New("gh release view: unexpected reply")
	}
	return prWrite(path, out)
}

// cleanup deletes only files this duty wrote (exact name pattern, regular
// files, this folder, no recursion) that are older than 14 days once the PR is
// merged or closed, or that are diffs of a superseded head.
func (p *PRReadback) cleanup(dir string) {
	es, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	now := p.Now()
	type meta struct {
		state, head string
		mtime       time.Time
	}
	metas := map[int]meta{}
	for _, e := range es {
		if m := prJSONName.FindStringSubmatch(e.Name()); m != nil && e.Type().IsRegular() {
			n, _ := strconv.Atoi(m[1])
			if v := prReadStored(dir, n); v != nil {
				st, _ := os.Lstat(filepath.Join(dir, e.Name()))
				metas[n] = meta{v.State, v.HeadRefOid, st.ModTime()}
			}
		}
	}
	for _, e := range es {
		if !e.Type().IsRegular() {
			continue
		}
		st, err := os.Lstat(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		expired := false
		if m := prJSONName.FindStringSubmatch(e.Name()); m != nil {
			n, _ := strconv.Atoi(m[1])
			if v, ok := metas[n]; ok {
				expired = (v.state == "MERGED" || v.state == "CLOSED") && now.Sub(v.mtime) > prReadbackKeep
			}
		} else if m := prDiffName.FindStringSubmatch(e.Name()); m != nil {
			n, _ := strconv.Atoi(m[1])
			v, ok := metas[n]
			switch {
			case !ok:
				expired = now.Sub(st.ModTime()) > prReadbackKeep
			case v.state == "MERGED" || v.state == "CLOSED":
				expired = now.Sub(v.mtime) > prReadbackKeep
			default:
				expired = m[2] != v.head && now.Sub(st.ModTime()) > prReadbackKeep
			}
		}
		if expired {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// prReadStored reads a previously written <n>.json, refusing anything that is
// not a plain regular file.
func prReadStored(dir string, n int) *prView {
	path := filepath.Join(dir, strconv.Itoa(n)+".json")
	if st, err := os.Lstat(path); err != nil || !st.Mode().IsRegular() {
		return nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var v prView
	if json.Unmarshal(b, &v) != nil {
		return nil
	}
	return &v
}

// prEnsureDir makes a private folder and refuses a symlink or non-folder.
func prEnsureDir(path string) error {
	st, err := os.Lstat(path)
	if os.IsNotExist(err) {
		if err = os.Mkdir(path, 0o700); err != nil {
			return err
		}
		return nil
	}
	if err != nil {
		return err
	}
	if !st.IsDir() {
		return fmt.Errorf("%s is not a plain folder", filepath.Base(path))
	}
	return nil
}

// prWrite replaces path atomically with mode 0600. The temp file is created
// O_EXCL|O_NOFOLLOW after removing any leftover, and rename replaces (never
// follows) a symlink sitting at the target.
func prWrite(path string, b []byte) error {
	tmp := filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+".tmp")
	_ = os.Remove(tmp)
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	if _, err = f.Write(b); err == nil {
		err = f.Close()
	} else {
		f.Close()
	}
	if err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}
