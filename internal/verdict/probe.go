package verdict

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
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

type scanDir interface {
	ReadDir(int) ([]os.DirEntry, error)
	Close() error
}

// newestWrite scans all descendants, refusing if the scan is incomplete.
// Limits bound queued paths, descriptors and cooperative processing time.
func newestWrite(path string) (time.Time, error) {
	return newestWriteWith(path, os.Lstat, func(p string) (scanDir, error) { return os.Open(p) }, time.Now, 100000, probeTimeout)
}

func newestWriteWith(path string, stat func(string) (os.FileInfo, error), open func(string) (scanDir, error), now func() time.Time, maxEntries int, timeout time.Duration) (time.Time, error) {
	deadline := now().Add(timeout)
	queue := []string{path}
	var newest time.Time
	count := 0
	for len(queue) > 0 {
		if !now().Before(deadline) || count >= maxEntries {
			return time.Time{}, fmt.Errorf("recent-write scan exceeded time or entry limit")
		}
		p := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		count++
		info, err := stat(p)
		if err != nil {
			return time.Time{}, fmt.Errorf("stat %s: %w", p, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return time.Time{}, fmt.Errorf("symlink in recent-write scan: %s", p)
		}
		if info.ModTime().After(newest) {
			newest = info.ModTime()
		}
		if !info.IsDir() {
			continue
		}
		d, err := open(p)
		if err != nil {
			return time.Time{}, fmt.Errorf("open %s: %w", p, err)
		}
		var scanErr error
		for {
			if !now().Before(deadline) {
				scanErr = fmt.Errorf("recent-write scan timed out")
				break
			}
			entries, err := d.ReadDir(128)
			if count+len(queue)+len(entries) > maxEntries {
				scanErr = fmt.Errorf("recent-write scan exceeded entry limit")
				break
			}
			for _, entry := range entries {
				queue = append(queue, filepath.Join(p, entry.Name()))
			}
			if err == io.EOF {
				break
			}
			if err != nil {
				scanErr = fmt.Errorf("read %s: %w", p, err)
				break
			}
			if len(entries) == 0 {
				scanErr = fmt.Errorf("read %s: no progress", p)
				break
			}
		}
		if err := d.Close(); err != nil && scanErr == nil {
			scanErr = fmt.Errorf("close %s: %w", p, err)
		}
		if scanErr != nil {
			return time.Time{}, scanErr
		}
	}
	if !now().Before(deadline) {
		return time.Time{}, fmt.Errorf("recent-write scan timed out")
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
