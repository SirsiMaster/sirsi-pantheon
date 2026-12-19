package buildrules

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"
)

// Options selects what Run checks. Evidence "" means do not record.
type Options struct {
	Root, Range, Agent, Evidence string
	Dirs                         []string // folder roots; empty = the repo's parent dev folder
	Commits, Folders, Pushing    bool     // Pushing: review has not happened yet (see evaluate)
	Now                          func() time.Time
}

// repoName is the main checkout's folder name, so every worktree reports as one repo.
func repoName(ctx context.Context, root string) string {
	if out, err := git(ctx, root, "rev-parse", "--path-format=absolute", "--git-common-dir"); err == nil {
		if d := strings.TrimSpace(string(out)); filepath.Base(d) == ".git" {
			return filepath.Base(filepath.Dir(d))
		}
	}
	return filepath.Base(root)
}

// Run executes the selected checks, prints one warning line per warn result, and records
// every result in the evidence file. A part that cannot run is reported on out and skipped;
// the first such error is returned after the others have run. It never blocks anything.
func Run(ctx context.Context, o Options, out io.Writer) error {
	now := time.Now
	if o.Now != nil {
		now = o.Now
	}
	repo := repoName(ctx, o.Root)
	var all []Finding
	var firstErr error
	skip := func(part string, err error) {
		fmt.Fprintf(out, "  𓆄 build-rules: %s skipped (%v)\n", part, err)
		if firstErr == nil {
			firstErr = err
		}
	}
	if o.Commits {
		fs, err := CheckRange(ctx, o.Root, o.Range, o.Pushing)
		if err != nil {
			skip("commit rules", err)
		}
		all = append(all, fs...)
	}
	if o.Folders {
		dirs := o.Dirs
		if len(dirs) == 0 {
			dirs = []string{filepath.Dir(o.Root)}
		}
		all = append(all, CheckFolders(ctx, repo, dirs)...)
	}
	for i := range all {
		all[i].TS, all[i].Repo, all[i].Agent = now().UTC().Format(time.RFC3339), repo, o.Agent
		if all[i].Result == ResultWarn {
			fmt.Fprintf(out, "  𓆄 build-rules (warning only, nothing blocked) %s: %s\n", all[i].Rule, all[i].Found)
		}
	}
	if o.Evidence != "" {
		if err := Append(o.Evidence, all, MaxEvidenceBytes); err != nil {
			skip("evidence write", err)
		}
	}
	return firstErr
}
