package verdict

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/cleaner"
)

const probeTimeout = 20 * time.Second

// DefaultProbe reads the real host. Every read fails closed: a probe that
// cannot answer reports "tracked", "in use" or "busy", never "safe".
func DefaultProbe() (Probe, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return Probe{}, err
	}
	return Probe{
		Home:        home,
		Now:         time.Now,
		Validate:    cleaner.ValidatePath,
		NewestWrite: newestWrite,
		GitTracked:  gitTracked,
		InUse:       inUse,
		Running:     running,
	}, nil
}

// newestWrite returns the newest mtime at path and up to depth levels below.
func newestWrite(path string, depth int) (time.Time, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return time.Time{}, err
	}
	newest := info.ModTime()
	if !info.IsDir() || depth == 0 {
		return newest, nil
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return time.Time{}, err
	}
	for _, e := range entries {
		t, err := newestWrite(filepath.Join(path, e.Name()), depth-1)
		if err != nil {
			continue // vanished between ReadDir and Lstat
		}
		if t.After(newest) {
			newest = t
		}
	}
	return newest, nil
}

func gitTracked(path string) bool {
	dir := path
	if info, err := os.Stat(path); err != nil || !info.IsDir() {
		dir = filepath.Dir(path)
	}
	if _, err := exec.LookPath("git"); err != nil {
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()
	// Outside any repository git exits non-zero: nothing there is tracked.
	out, err := exec.CommandContext(ctx, "git", "-C", dir, "ls-files", "--", path).Output()
	if ctx.Err() != nil {
		return true
	}
	return err == nil && len(out) > 0
}

// inUse reports an open file directly inside path (lsof +d, one level). It
// does not see handles deeper in the tree; the recent-write floor covers
// active trees.
func inUse(path string) bool {
	return matches("lsof", "-t", "+d", path)
}

func running(pattern string) bool {
	return matches("pgrep", "-f", pattern)
}

// matches runs a lookup that exits 0 on a match and 1 on none. Anything else
// (missing tool, timeout, error) counts as a match: fail closed.
func matches(name string, args ...string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()
	err := exec.CommandContext(ctx, name, args...).Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 && ctx.Err() == nil {
		return false
	}
	return true
}
