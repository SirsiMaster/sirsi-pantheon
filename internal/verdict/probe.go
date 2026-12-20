package verdict

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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
		Resolve:     filepath.EvalSymlinks,
		Contains:    containsProtected,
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

// gitTracked reports whether path is, holds, or sits in tracked git material.
// Only a clean "not a git repository" answer and a clean empty listing count as
// untracked; a missing git, timeout, dubious-ownership or corrupt-index error
// all read as tracked. Repositories nested below path (including linked
// worktrees, whose .git is a file) also count.
func gitTracked(path string) bool {
	if _, err := exec.LookPath("git"); err != nil {
		return true
	}
	deadline := time.Now().Add(probeTimeout)
	nested := false
	walkErr := filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if time.Now().After(deadline) {
			return context.DeadlineExceeded
		}
		if d.Name() == ".git" {
			nested = true
			return filepath.SkipAll
		}
		return nil
	})
	if nested || walkErr != nil {
		return true
	}
	dir := path
	if info, err := os.Stat(path); err != nil || !info.IsDir() {
		dir = filepath.Dir(path)
	}
	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "git", "-C", dir, "ls-files", "--cached", "--others", "--exclude-standard", "--", path)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return true
	}
	if err != nil {
		return !strings.Contains(stderr.String(), "not a git repository")
	}
	return len(out) > 0
}

// containsProtected walks path and returns the first protected entry or link
// target inside it. A walk that cannot finish refuses (fail closed).
func containsProtected(path string) error {
	deadline := time.Now().Add(probeTimeout)
	return filepath.WalkDir(path, func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("scan of %s timed out", path)
		}
		return cleaner.ValidatePath(p) // resolves links to their targets too
	})
}

// inUse reports an open handle on path itself or anywhere under it: +D walks
// the whole tree for a directory; a regular file is the lsof operand itself.
func inUse(path string) bool {
	flag := "+D"
	if info, err := os.Stat(path); err != nil || !info.IsDir() {
		flag = "--"
	}
	return matches("lsof", "-t", flag, path)
}

func running(pattern string) bool {
	return matches("pgrep", "-f", pattern)
}

// matches runs a lookup that exits 0 on a match and 1 on none. Only exit 1 with
// empty stdout and stderr is a clean no-match: lsof also exits 1 when it printed
// diagnostics (it could not look everywhere), and that, a missing tool, a
// timeout or any other error counts as a match: fail closed.
func matches(name string, args ...string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	// lsof +D can exit 1 while still listing holders, so any output is a match too.
	return !(errors.As(err, &exit) && exit.ExitCode() == 1 && ctx.Err() == nil && stderr.Len() == 0 && stdout.Len() == 0)
}
