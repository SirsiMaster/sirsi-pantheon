package buildrules

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// devRepo makes a repo under dev with a fake origin (a remote url and a refs/remotes/origin/main
// ref, never a real fetch). land() commits on main and moves the fake origin ref to it.
type devRepo struct {
	t              *testing.T
	dir, name, url string
	date           string // committer date of the next commits; defaults to after SweepStart
}

const (
	afterStart  = "2027-01-02T12:00:00Z"
	beforeStart = "2026-12-01T12:00:00Z"
	fakeSecret  = "s3cr3tTOKEN"
)

func originURL(name string) string { return "https://user:" + fakeSecret + "@x.test/" + name + ".git" }

func newDevRepo(t *testing.T, dev, name string) *devRepo {
	t.Helper()
	dir := filepath.Join(dev, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	gitc(t, dir, "init", "-q", "-b", "main")
	gitc(t, dir, "remote", "add", "origin", originURL(name)) // a fake credential rides in the origin URL
	r := &devRepo{t, dir, name, originURL(name), afterStart}
	r.land(spec{subject: "seed", files: map[string]string{"seed.txt": "x"}})
	return r
}

// commit makes one commit with the repo's current committer/author date.
func (r *devRepo) commit(c spec) string {
	for p, body := range c.files {
		_ = os.MkdirAll(filepath.Dir(filepath.Join(r.dir, p)), 0o755)
		_ = os.WriteFile(filepath.Join(r.dir, p), []byte(body), 0o644)
		gitc(r.t, r.dir, "add", p)
	}
	cmd := exec.Command("git", "-c", "user.name=Writer", "-c", "user.email=writer@x.test", "-c", "commit.gpgsign=false",
		"commit", "-q", "-m", c.subject+"\n\n"+c.trailers)
	cmd.Dir = r.dir
	cmd.Env = append(gitEnv(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_COMMITTER_DATE="+r.date, "GIT_AUTHOR_DATE="+r.date)
	if out, err := cmd.CombinedOutput(); err != nil {
		r.t.Fatalf("commit: %v\n%s", err, out)
	}
	return strings.TrimSpace(gitc(r.t, r.dir, "rev-parse", "HEAD"))
}

func (r *devRepo) land(cs ...spec) string {
	var sha string
	for _, c := range cs {
		sha = r.commit(c)
	}
	gitc(r.t, r.dir, "update-ref", "refs/remotes/origin/main", "HEAD")
	return sha
}

func sweepOnce(t *testing.T, dev, ev string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := Sweep(context.Background(), SweepOptions{Dirs: []string{dev}, Evidence: ev}, &out)
	return out.String(), err
}

func readEvidence(t *testing.T, ev string) []Finding {
	t.Helper()
	b, err := os.ReadFile(ev)
	if err != nil {
		return nil
	}
	var out []Finding
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var f Finding
		if json.Unmarshal([]byte(l), &f) == nil && f.Rule != "" {
			out = append(out, f)
		}
	}
	return out
}

// commitResults maps a commit sha to rule -> result for the sweep's per-commit lines.
func commitResults(fs []Finding, repo string) map[string]map[string]string {
	m := map[string]map[string]string{}
	for _, f := range fs {
		if f.Repo != repo || f.Rule == RuleFolders {
			continue
		}
		sha := strings.TrimSuffix(f.Range, "^!")
		if m[sha] == nil {
			m[sha] = map[string]string{}
		}
		m[sha][f.Rule] = f.Result
	}
	return m
}

var (
	goNew   = func(n string) map[string]string { return map[string]string{n: "package a"} }
	goodTrl = "Reuses: internal/x\nBuilder-Model: claude-sonnet\nReviewed-by: Ra"
)

func TestSweepFirstSightJudgesNothing(t *testing.T) {
	dev, ev := t.TempDir(), filepath.Join(t.TempDir(), "build-rules.jsonl")
	r := newDevRepo(t, dev, "alpha")
	r.land(spec{subject: "feat: old and bad", files: goNew("old.go")}) // before the rules existed
	out, err := sweepOnce(t, dev, ev)
	if err != nil {
		t.Fatal(err, out)
	}
	if got := commitResults(readEvidence(t, ev), "alpha"); len(got) != 0 {
		t.Fatalf("first sight judged old commits: %v", got)
	}
	if !strings.Contains(out, "1 first-sight") || strings.Contains(out, "warning only") {
		t.Fatalf("unexpected output: %s", out)
	}
	if st := loadState(StatePath(ev)); len(st) != 1 {
		t.Fatalf("state = %v, want the one repo's tip recorded", st)
	}
}

func TestSweepJudgesEachNewCommitOnItsOwn(t *testing.T) {
	dev, ev := t.TempDir(), filepath.Join(t.TempDir(), "build-rules.jsonl")
	r := newDevRepo(t, dev, "alpha")
	if _, err := sweepOnce(t, dev, ev); err != nil {
		t.Fatal(err)
	}
	good := r.commit(spec{subject: "feat: good", trailers: goodTrl, files: goNew("good.go")})
	bad := r.commit(spec{subject: "feat: bad", files: goNew("bad.go")}) // good's trailers must not cover it
	gitc(t, r.dir, "update-ref", "refs/remotes/origin/main", "HEAD")
	out, err := sweepOnce(t, dev, ev)
	if err != nil {
		t.Fatal(err, out)
	}
	got := commitResults(readEvidence(t, ev), "alpha")
	for rule, want := range map[string]string{RuleReuse: ResultOK, RuleBuilder: ResultOK, RuleReviewer: ResultOK} {
		if got[good][rule] != want {
			t.Errorf("good commit %s = %q, want %q (all: %v)", rule, got[good][rule], want, got)
		}
	}
	for _, rule := range []string{RuleReuse, RuleBuilder, RuleReviewer} { // merged: a missing reviewer warns
		if got[bad][rule] != ResultWarn {
			t.Errorf("bad commit %s = %q, want warn (all: %v)", rule, got[bad][rule], got)
		}
	}
	if !strings.Contains(out, "2 new commits judged") || !strings.Contains(out, "3 warnings") {
		t.Fatalf("summary line wrong: %s", out)
	}
}

func TestSweepNothingNewWritesNoLines(t *testing.T) {
	dev, ev := t.TempDir(), filepath.Join(t.TempDir(), "build-rules.jsonl")
	r := newDevRepo(t, dev, "alpha")
	_, _ = sweepOnce(t, dev, ev)
	r.land(spec{subject: "feat: x", files: goNew("x.go")})
	_, _ = sweepOnce(t, dev, ev)
	n := len(readEvidence(t, ev))
	if _, err := sweepOnce(t, dev, ev); err != nil {
		t.Fatal(err)
	}
	lines := readEvidence(t, ev)
	if len(lines) != n+1 { // only the once-per-sweep folder line
		t.Fatalf("evidence grew by %d lines with nothing new, want just the folder line", len(lines)-n)
	}
	if last := lines[len(lines)-1]; last.Rule != RuleFolders {
		t.Fatalf("last line = %+v, want the folder rule", last)
	}
}

func TestSweepRewrittenHistoryResets(t *testing.T) {
	dev, ev := t.TempDir(), filepath.Join(t.TempDir(), "build-rules.jsonl")
	r := newDevRepo(t, dev, "alpha")
	_, _ = sweepOnce(t, dev, ev)
	seed := strings.TrimSpace(gitc(t, r.dir, "rev-parse", "HEAD"))
	r.land(spec{subject: "feat: before rewrite", files: goNew("a.go")})
	_, _ = sweepOnce(t, dev, ev)
	// force-push equivalent: origin/main now points at a sibling of the last-seen commit
	gitc(t, r.dir, "reset", "-q", "--hard", seed)
	tip := r.land(spec{subject: "feat: rewritten and bad", files: goNew("b.go")})
	out, err := sweepOnce(t, dev, ev)
	if err != nil {
		t.Fatal(err, out)
	}
	if !strings.Contains(out, "history was rewritten") || strings.Count(out, "rewritten") != 1 {
		t.Fatalf("want one rewritten line: %s", out)
	}
	if got := commitResults(readEvidence(t, ev), "alpha"); got[tip] != nil {
		t.Fatalf("rewritten range was judged: %v", got)
	}
	if st := loadState(StatePath(ev)); st[shortKey(originURL("alpha"))] != tip {
		t.Fatalf("state = %v, want reset to %s", st, tip)
	}
}

func TestSweepOneBrokenRepoDoesNotStopTheRest(t *testing.T) {
	dev, ev := t.TempDir(), filepath.Join(t.TempDir(), "build-rules.jsonl")
	broken := newDevRepo(t, dev, "aaa-broken")
	good := newDevRepo(t, dev, "zzz-good")
	_, _ = sweepOnce(t, dev, ev)
	gitc(t, broken.dir, "update-ref", "-d", "refs/remotes/origin/main") // origin ref vanishes
	bad := good.land(spec{subject: "feat: bad", files: goNew("bad.go")})
	out, err := sweepOnce(t, dev, ev)
	if err == nil || !strings.Contains(out, "aaa-broken skipped") {
		t.Fatalf("want the broken repo reported once, got err=%v out=%s", err, out)
	}
	if got := commitResults(readEvidence(t, ev), "zzz-good"); got[bad][RuleReuse] != ResultWarn {
		t.Fatalf("the repo after the broken one was not judged: %v", got)
	}
}

func TestSweepCountsWorktreesAndFolderRuleOnce(t *testing.T) {
	dev, ev := t.TempDir(), filepath.Join(t.TempDir(), "build-rules.jsonl")
	r := newDevRepo(t, dev, "alpha")
	newDevRepo(t, dev, "beta")
	gitc(t, r.dir, "worktree", "add", "-q", "-b", "other", filepath.Join(dev, "wt-alpha"))
	// a second worktree whose name sorts before the main checkout's
	gitc(t, r.dir, "worktree", "add", "-q", "-b", "other2", filepath.Join(dev, "0-wt-alpha"))
	ids, dirs := discoverRepos([]string{dev})
	if len(ids) != 2 || dirs[originURL("alpha")] != r.dir {
		t.Fatalf("discovered %v %v, want 2 repos with alpha's main checkout", ids, dirs)
	}
	out, err := sweepOnce(t, dev, ev)
	if err != nil || !strings.Contains(out, "2 repos,") {
		t.Fatalf("err=%v out=%s", err, out)
	}
	perRepo := map[string]int{}
	for _, f := range readEvidence(t, ev) {
		if f.Rule == RuleFolders {
			perRepo[f.Repo]++
		}
	}
	if len(perRepo) != 1 { // one dev-folder label, not one per repo
		t.Fatalf("folder rule recorded under %v, want once for the dev folder", perRepo)
	}
}

// snapshot records every path under dir (the repo and its .git) with size and mtime.
func snapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	m := map[string]string{}
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil {
			if info, e := d.Info(); e == nil {
				m[p] = fmt.Sprintf("%s|%d", info.ModTime(), info.Size())
			}
		}
		return nil
	})
	return m
}

func TestSweepChangesNothingInsideRepos(t *testing.T) {
	dev, ev := t.TempDir(), filepath.Join(t.TempDir(), "build-rules.jsonl")
	r := newDevRepo(t, dev, "alpha")
	_, _ = sweepOnce(t, dev, ev)
	r.land(spec{subject: "feat: a", files: goNew("a.go")}, spec{subject: "feat: b", trailers: goodTrl, files: goNew("b.go")})
	refs0 := gitc(t, r.dir, "for-each-ref")
	status0 := gitc(t, r.dir, "status", "--porcelain")
	snap0 := snapshot(t, dev)
	if _, err := sweepOnce(t, dev, ev); err != nil {
		t.Fatal(err)
	}
	snap1 := snapshot(t, dev)
	if len(snap0) != len(snap1) {
		t.Fatalf("paths under the dev folder changed: %d -> %d", len(snap0), len(snap1))
	}
	for p, v := range snap0 {
		if snap1[p] != v {
			t.Errorf("%s changed during the sweep", p)
		}
	}
	if refs1 := gitc(t, r.dir, "for-each-ref"); refs1 != refs0 {
		t.Fatalf("refs changed:\n%s\n%s", refs0, refs1)
	}
	if status1 := gitc(t, r.dir, "status", "--porcelain"); status1 != status0 {
		t.Fatalf("status changed: %q -> %q", status0, status1)
	}
}
