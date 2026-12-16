package routerstore

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// RelayLogCap is the size at which a relay log is rotated: the file is copied
// to <path>.1 (one previous generation) and truncated in place.
const RelayLogCap int64 = 50 << 20

const (
	relaySlowForward  = 5 * time.Second // a forward at least this slow is always logged individually
	relaySummaryEvery = time.Minute     // cadence of the one-line success summary
)

// CappedLog bounds a log file that something else (launchd's StandardErrorPath)
// holds open in append mode. A rename would leave that holder writing to the
// renamed file, so rotation copies the file to <path>.1 and truncates the SAME
// inode in place; the newest line is written after the truncate, never lost.
// Write never returns an error: a logging failure must not fail request
// forwarding. Rotation copies at most the newest max bytes to .1 (never the whole
// file) while holding the write lock, so the stall is bounded by the cap size
// (tens of ms for 50 MB) even if the file was already many times over the cap.
// ponytail: one previous generation.
type CappedLog struct {
	mu    sync.Mutex
	f     *os.File
	path  string // readable name of the same file f writes (used only to copy)
	max   int64
	size  int64
	retry int64 // after a failed rotation, do not retry until size passes this
}

// NewCappedLog wraps f. path must name the same file as f (the caller verifies).
func NewCappedLog(f *os.File, path string, max int64) *CappedLog {
	c := &CappedLog{f: f, path: path, max: max}
	if st, err := f.Stat(); err == nil {
		c.size = st.Size()
	}
	return c
}

func (c *CappedLog) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.max > 0 && c.size+int64(len(p)) > c.max && c.size >= c.retry {
		if err := c.rotate(); err != nil {
			c.retry = c.size + 1<<20
		}
	}
	n, _ := c.f.Write(p) // errors swallowed on purpose
	c.size += int64(n)
	return len(p), nil
}

func (c *CappedLog) rotate() error {
	src, err := os.Open(c.path)
	if err != nil {
		return err
	}
	defer func() { _ = src.Close() }()
	st, err := src.Stat()
	if err != nil {
		return err
	}
	// Copy only the newest max bytes, from a whole line: an already oversized
	// log (the M5's was 5.3 GB) must not be copied whole under the write lock.
	var from io.Reader = src
	if start := st.Size() - c.max; start > 0 {
		if _, err := src.Seek(start, io.SeekStart); err != nil {
			return err
		}
		br := bufio.NewReader(src)
		_, _ = br.ReadBytes('\n') // drop the partial line at the cut
		from = br
	}
	tmp := c.path + ".1.tmp"
	dst, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(dst, from)
	if cerr := dst.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, c.path+".1")
	}
	if err != nil {
		_ = os.Remove(tmp)
		return err // never truncate unless the copy is safe
	}
	if err := c.f.Truncate(0); err != nil {
		return err
	}
	_, _ = c.f.Seek(0, io.SeekStart) // for a holder that is not O_APPEND
	c.size, c.retry = 0, 0
	return nil
}

// relayLogMax is RelayLogCap; a variable only so tests can use a small cap.
var relayLogMax = RelayLogCap

// RelayLogCandidates lists where a relay's stderr file may live: the per-user
// LaunchAgent path, then beside the spool directory (the M5 system daemon keeps
// router-relay.log next to its spool).
func RelayLogCandidates(home, spool string) []string {
	return []string{
		filepath.Join(home, ".sirsi", "logs", "router-relay.log"),
		filepath.Join(filepath.Dir(spool), "router-relay.log"),
	}
}

// OpenRelayLog returns a capped writer when stderr is a regular file that is
// the same file (os.SameFile) as the first matching candidate. note is a startup
// line for the log: the active cap, or a warning that the log is uncapped when
// stderr is a regular file matching no candidate. A terminal or pipe gets
// stderr back unchanged and an empty note.
func OpenRelayLog(stderr *os.File, candidates ...string) (w io.Writer, note string) {
	a, err := stderr.Stat()
	if err != nil || !a.Mode().IsRegular() {
		return stderr, ""
	}
	for _, c := range candidates {
		if b, err := os.Stat(c); err == nil && os.SameFile(a, b) {
			return NewCappedLog(stderr, c, relayLogMax), fmt.Sprintf("log capped at %d MB, one previous generation in %s.1 (%s)", relayLogMax>>20, c, c)
		}
	}
	return stderr, fmt.Sprintf("WARNING: log is uncapped: stderr is a regular file that matches none of %s", strings.Join(candidates, ", "))
}

// forwardTally counts routine successful forwards so the log carries one
// summary line per minute instead of one line per request.
type forwardTally struct {
	mu       sync.Mutex
	since    time.Time
	n        int
	byMethod map[string]int
}

func (t *forwardTally) add(method string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.n == 0 {
		t.since = time.Now()
		t.byMethod = map[string]int{}
	}
	t.n++
	t.byMethod[method]++
}

// flushForwardSummary logs and resets the tally; it is a no-op when empty.
func (rl *Relay) flushForwardSummary() {
	t := &rl.tally
	t.mu.Lock()
	n, since, by := t.n, t.since, t.byMethod
	t.n, t.byMethod = 0, nil
	t.mu.Unlock()
	if n == 0 {
		return
	}
	parts := make([]string, 0, len(by))
	for m, c := range by {
		parts = append(parts, fmt.Sprintf("%s=%d", m, c))
	}
	sort.Strings(parts)
	rl.Log.Info("relay: forwarded summary", "count", n, "window", time.Since(since).Round(time.Second).String(), "methods", strings.Join(parts, " "))
}

// logForward logs a completed forward: errors, refusals (status >= 400) and slow
// requests individually; routine successes only into the periodic summary.
func (rl *Relay) logForward(agent, method, id string, status int, took time.Duration) {
	if status >= 400 || took >= relaySlowForward {
		rl.Log.Info("relay: forwarded", "agent", agent, "method", method, "id", id, "status", status, "ms", took.Milliseconds())
		return
	}
	rl.tally.add(method)
}
