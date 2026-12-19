package buildrules

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// The sweep is the daily, read-only pass over every repository under the dev folder: it judges
// the commits that newly appeared on each repo's default remote branch since the last sweep,
// one commit at a time (a squash commit is one PR). It never fetches, checks out or writes
// inside a repo (git runs at low priority with optional locks off); it only reads refs already
// there. Findings go to the same local evidence file; nothing is sent anywhere.
const (
	SweepTimeout    = 30 * time.Second // whole sweep
	sweepRepoTimout = 5 * time.Second  // one repo
	sweepFolderTime = 10 * time.Second // the folder rule, once per sweep
	sweepAgent      = "build-rules-sweep"
)

// SweepStart: the sweep judges only commits whose committer date is at or after this instant
// (owner decision 2026-12-19: the build rules start on 2026-12-20; history before the rules is
// never held against anyone, however far behind a clone's remote-tracking ref is). The date is
// checked per commit, not with git's --since/--max-age, which can stop walking at an old-dated
// commit and so hide newer ones above it when dates are out of order.
var SweepStart = time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)

// sweepCap bounds the commits judged per repo per sweep: the newest sweepCap since the start.
// ponytail: raise if a repo ever lands more than 200 commits a day; the skipped count is reported.
var sweepCap = 200

// judgeHook runs after each judged commit (tests use it to expire the context mid-repo).
var judgeHook = func(string) {}

// SweepOptions selects what Sweep reads and records. Dirs empty = DefaultDevDir().
type SweepOptions struct {
	Dirs     []string
	Evidence string // "" = DefaultEvidencePath(); the state file lives beside it
	Now      func() time.Time
}

// DefaultDevDir is the folder whose direct children are swept.
func DefaultDevDir() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "Development")
}

// StatePath is the last-seen-SHA file, beside the evidence file.
func StatePath(evidence string) string {
	return filepath.Join(filepath.Dir(evidence), "sweep-state.json")
}

type niceKey struct{}

func loadState(path string) map[string]string {
	st := map[string]string{}
	if b, err := os.ReadFile(path); err == nil {
		if json.Unmarshal(b, &st) != nil || st == nil {
			st = map[string]string{} // unreadable = first sight everywhere: nothing old is judged
		}
	}
	return st
}

func saveState(path string, st map[string]string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, _ := json.Marshal(st)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// discoverRepos returns one checkout per repository directly under the roots, reusing the
// folder rule's identity() and protected-folder logic. Linked worktrees and clones share the
// repo identity, so they count once; a real .git directory is preferred over a linked worktree.
// The map key is the repo identity (origin URL, else the common git dir).
func discoverRepos(roots []string) (ids []string, dirs map[string]string) {
	dirs = map[string]string{}
	isMain := map[string]bool{}
	for _, root := range roots {
		root, err := filepath.Abs(root)
		if err != nil || protectedRoot(root) {
			continue
		}
		ents, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		if len(ents) > maxChildren {
			ents = ents[:maxChildren]
		}
		for _, e := range ents {
			if !e.IsDir() || protectedNames[e.Name()] {
				continue
			}
			dir := filepath.Join(root, e.Name())
			key, ok := identity(dir)
			if !ok {
				continue
			}
			id, _, _ := strings.Cut(key, "\x00")
			st, _ := os.Lstat(filepath.Join(dir, ".git"))
			main := st != nil && st.IsDir()
			if _, seen := dirs[id]; !seen {
				ids = append(ids, id)
			} else if isMain[id] || !main {
				continue // keep the first main checkout, or the first worktree
			}
			dirs[id], isMain[id] = dir, main
		}
	}
	sort.Strings(ids)
	return ids, dirs
}

func defaultBranchTip(ctx context.Context, dir string) (string, error) {
	for _, ref := range []string{"refs/remotes/origin/HEAD", "refs/remotes/origin/main", "refs/remotes/origin/master"} {
		if out, err := git(ctx, dir, "rev-parse", "--verify", "-q", ref+"^{commit}"); err == nil {
			return strings.TrimSpace(string(out)), nil
		}
	}
	return "", errors.New("no origin/HEAD, origin/main or origin/master ref")
}

type sweepStats struct{ repos, first, judged, warns, resets, errs, preRules, capped int }

// sweepRepo judges the commits new on the default branch since state[id]. It advances
// state[id] only when every new commit was judged.
func sweepRepo(ctx context.Context, dir, id, name string, state map[string]string, st *sweepStats, out io.Writer) ([]Finding, error) {
	tip, err := defaultBranchTip(ctx, dir)
	if err != nil {
		return nil, err
	}
	last := state[id]
	if last == "" { // first sight: nothing older is held against anyone
		state[id] = tip
		st.first++
		return nil, nil
	}
	if last == tip {
		return nil, nil
	}
	if _, err := git(ctx, dir, "merge-base", "--is-ancestor", last, tip); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		fmt.Fprintf(out, "  𓆄 build-rules sweep: %s history was rewritten (last-seen commit is gone); reset to the current tip, nothing judged\n", name)
		state[id] = tip
		st.resets++
		return nil, nil
	}
	revs, err := git(ctx, dir, "log", "--no-merges", "--reverse", "--format=%H %ct", last+".."+tip)
	if err != nil {
		return nil, err
	}
	var shas []string // oldest first
	for _, l := range strings.Split(string(revs), "\n") {
		sha, ct, ok := strings.Cut(strings.TrimSpace(l), " ")
		if !ok {
			continue
		}
		if n, err := strconv.ParseInt(ct, 10, 64); err != nil || time.Unix(n, 0).Before(SweepStart) {
			st.preRules++ // before the rules existed (or an unreadable date): never judged
			continue
		}
		shas = append(shas, sha)
	}
	if n := len(shas) - sweepCap; n > 0 {
		st.capped += n
		shas = shas[n:]
	}
	var all []Finding
	for _, sha := range shas {
		if ctx.Err() != nil {
			return all, ctx.Err() // findings so far are kept; state is already at the last judged commit
		}
		fs, err := CheckRange(ctx, dir, sha+"^!", false) // one commit on its own; merged, so a missing reviewer warns
		if err != nil {
			return all, err
		}
		for _, f := range fs {
			if f.Result != ResultExempt {
				all = append(all, f)
			}
		}
		st.judged++
		// Progress survives a timeout: the next sweep continues after this commit.
		// ponytail: exact for linear (squash-merge) history; if a merge-commit history is cut off
		// mid-sweep, a side branch's commits may be judged once more (same key, --summary counts once).
		state[id] = sha
		judgeHook(sha)
	}
	state[id] = tip
	return all, nil
}

// Sweep runs one sweep. A repo that cannot be read costs one line and the rest still run; the
// first such error is returned after the others have run. It never blocks or writes in a repo.
func Sweep(ctx context.Context, o SweepOptions, out io.Writer) error {
	now := time.Now
	if o.Now != nil {
		now = o.Now
	}
	if len(o.Dirs) == 0 {
		o.Dirs = []string{DefaultDevDir()}
	}
	if o.Evidence == "" {
		o.Evidence = DefaultEvidencePath()
	}
	ctx, cancel := context.WithTimeout(ctx, SweepTimeout)
	defer cancel()
	ctx = context.WithValue(ctx, niceKey{}, true)

	statePath := StatePath(o.Evidence)
	state := loadState(statePath)
	before, _ := json.Marshal(state)
	var all []Finding
	var firstErr error
	var st sweepStats
	fail := func(what string, err error) {
		st.errs++
		fmt.Fprintf(out, "  𓆄 build-rules sweep: %s skipped (%v)\n", what, err)
		if firstErr == nil {
			firstErr = fmt.Errorf("%s: %w", what, err)
		}
	}

	// The folder rule runs once per sweep for the dev folder, not once per repo.
	fctx, fcancel := context.WithTimeout(ctx, sweepFolderTime)
	all = append(all, CheckFolders(fctx, filepath.Base(o.Dirs[0]), o.Dirs)...)
	fcancel()

	ids, dirs := discoverRepos(o.Dirs)
	for _, id := range ids {
		if ctx.Err() != nil {
			fail("remaining repos", ctx.Err())
			break
		}
		dir := dirs[id]
		rctx, rcancel := context.WithTimeout(ctx, sweepRepoTimout)
		name := repoName(rctx, dir)
		// The state key is a hash: an origin URL can carry a credential and is never written.
		fs, err := sweepRepo(rctx, dir, shortKey(id), name, state, &st, out)
		rcancel()
		st.repos++
		for i := range fs {
			fs[i].Repo = name
		}
		all = append(all, fs...)
		if err != nil {
			fail(name, err)
		}
	}

	for i := range all {
		all[i].TS, all[i].Agent = now().UTC().Format(time.RFC3339), sweepAgent
		if all[i].Result == ResultWarn {
			st.warns++
			fmt.Fprintf(out, "  𓆄 build-rules sweep (warning only, nothing blocked) %s %s: %s\n", all[i].Repo, all[i].Rule, all[i].Found)
		}
	}
	if after, _ := json.Marshal(state); string(after) != string(before) {
		if err := saveState(statePath, state); err != nil {
			fail("state write", err)
		}
	}
	if err := Append(o.Evidence, all, MaxEvidenceBytes); err != nil {
		fail("evidence write", err)
	}
	fmt.Fprintf(out, "𓆄 build-rules sweep: %d repos, %d first-sight, %d new commits judged, %d warnings, %d history resets, %d errors; skipped %d from before %s, %d over the cap of %d\n",
		st.repos, st.first, st.judged, st.warns, st.resets, st.errs, st.preRules, SweepStart.Format("2006-01-02"), st.capped, sweepCap)
	return firstErr
}

// RunDuty is the supervisor's daily duty: the default dev folder and evidence file, output
// discarded (the evidence file is the only record), the first error returned as one line.
func RunDuty() error {
	return Sweep(context.Background(), SweepOptions{}, io.Discard)
}
