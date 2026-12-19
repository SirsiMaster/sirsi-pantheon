package buildrules

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSweepSkipsCommitsBeforeTheRules(t *testing.T) {
	dev, ev := t.TempDir(), filepath.Join(t.TempDir(), "build-rules.jsonl")
	r := newDevRepo(t, dev, "alpha")
	_, _ = sweepOnce(t, dev, ev)
	a := r.commit(spec{subject: "feat: a", files: goNew("a.go")})
	r.date = beforeStart // an old-dated commit between two new ones: the walk must not stop at it
	p := r.commit(spec{subject: "feat: pre-rules", files: goNew("p.go")})
	r.date = afterStart
	b := r.commit(spec{subject: "feat: b", files: goNew("b.go")})
	gitc(t, r.dir, "update-ref", "refs/remotes/origin/main", "HEAD")
	out, err := sweepOnce(t, dev, ev)
	if err != nil {
		t.Fatal(err, out)
	}
	got := commitResults(readEvidence(t, ev), "alpha")
	if got[p] != nil || got[a][RuleReuse] != ResultWarn || got[b][RuleReuse] != ResultWarn {
		t.Fatalf("want a and b judged, the pre-rules commit not: %v", got)
	}
	if !strings.Contains(out, "skipped 1 from before 2026-12-20") {
		t.Fatalf("summary should say what it skipped: %s", out)
	}
	// only pre-rules commits arrive: nothing judged, the state still moves to the tip
	r.date = beforeStart
	tip := r.land(spec{subject: "feat: old again", files: goNew("q.go")})
	if out, err = sweepOnce(t, dev, ev); err != nil || !strings.Contains(out, "0 new commits judged") {
		t.Fatalf("err=%v out=%s", err, out)
	}
	if st := loadState(StatePath(ev)); st[shortKey(originURL("alpha"))] != tip {
		t.Fatalf("state did not advance past pre-rules commits: %v", st)
	}
}

func TestSweepCredentialNeverWritten(t *testing.T) {
	dev, ev := t.TempDir(), filepath.Join(t.TempDir(), "build-rules.jsonl")
	r := newDevRepo(t, dev, "alpha")
	broken := newDevRepo(t, dev, "broken")
	gitc(t, dev, "clone", "-q", r.dir, filepath.Join(dev, "alpha2")) // a second checkout: the folder rule warns
	gitc(t, filepath.Join(dev, "alpha2"), "remote", "set-url", "origin", r.url)
	var all strings.Builder
	o, _ := sweepOnce(t, dev, ev)
	all.WriteString(o)
	r.land(spec{subject: "feat: bad", files: goNew("bad.go")})          // a warning line
	gitc(t, broken.dir, "update-ref", "-d", "refs/remotes/origin/main") // an error line
	o, err := sweepOnce(t, dev, ev)
	all.WriteString(o)
	if err == nil || !strings.Contains(o, "warning only") || !strings.Contains(o, "skipped (") {
		t.Fatalf("fixture must produce a warning and an error line; err=%v out=%s", err, o)
	}
	all.WriteString(err.Error())
	files := 0
	_ = filepath.WalkDir(filepath.Dir(ev), func(p string, d fs.DirEntry, _ error) error {
		if d.Type().IsRegular() {
			files++
			if b, _ := os.ReadFile(p); strings.Contains(string(b), fakeSecret) {
				t.Errorf("credential written to %s", p)
			}
		}
		return nil
	})
	if files < 2 { // evidence + state
		t.Fatalf("only %d files written; the check proves nothing", files)
	}
	if strings.Contains(all.String(), fakeSecret) {
		t.Fatalf("credential reached the output or an error: %s", all.String())
	}
}

func TestSweepProgressSurvivesATimeout(t *testing.T) {
	dev, ev := t.TempDir(), filepath.Join(t.TempDir(), "build-rules.jsonl")
	r := newDevRepo(t, dev, "alpha")
	_, _ = sweepOnce(t, dev, ev)
	var shas []string
	for _, n := range []string{"a", "b", "c", "d"} {
		shas = append(shas, r.commit(spec{subject: "feat: " + n, files: goNew(n + ".go")}))
	}
	gitc(t, r.dir, "update-ref", "refs/remotes/origin/main", "HEAD")

	ctx, cancel := context.WithCancel(context.Background())
	judged := 0
	judgeHook = func(string) {
		if judged++; judged == 2 {
			cancel() // the time bound expires after two commits
		}
	}
	t.Cleanup(func() { judgeHook = func(string) {} })
	var out bytes.Buffer
	if err := Sweep(ctx, SweepOptions{Dirs: []string{dev}, Evidence: ev}, &out); err == nil {
		t.Fatal("an expired sweep should report its error")
	}
	if got := commitResults(readEvidence(t, ev), "alpha"); len(got) != 2 || got[shas[0]] == nil || got[shas[1]] == nil {
		t.Fatalf("findings made before the timeout were lost: %v", got)
	}
	judgeHook = func(string) {}
	if out, err := sweepOnce(t, dev, ev); err != nil || !strings.Contains(out, "2 new commits judged") {
		t.Fatalf("second sweep should finish the other two: err=%v out=%s", err, out)
	}
	n := map[string]int{}
	for _, f := range readEvidence(t, ev) {
		if f.Repo == "alpha" && f.Rule == RuleReuse {
			n[f.Range]++
		}
	}
	if len(n) != 4 {
		t.Fatalf("want all four commits judged, got %v", n)
	}
	for rng, c := range n {
		if c != 1 {
			t.Errorf("%s judged %d times, want once", rng, c)
		}
	}
}

func TestSweepCapJudgesNewestAndSaysWhatItSkipped(t *testing.T) {
	old := sweepCap
	sweepCap = 2
	t.Cleanup(func() { sweepCap = old })
	dev, ev := t.TempDir(), filepath.Join(t.TempDir(), "build-rules.jsonl")
	r := newDevRepo(t, dev, "alpha")
	_, _ = sweepOnce(t, dev, ev)
	var shas []string
	for _, n := range []string{"a", "b", "c", "d"} {
		shas = append(shas, r.commit(spec{subject: "feat: " + n, files: goNew(n + ".go")}))
	}
	gitc(t, r.dir, "update-ref", "refs/remotes/origin/main", "HEAD")
	out, _ := sweepOnce(t, dev, ev)
	got := commitResults(readEvidence(t, ev), "alpha")
	if len(got) != 2 || got[shas[2]] == nil || got[shas[3]] == nil || !strings.Contains(out, "2 over the cap of 2") {
		t.Fatalf("want the newest two judged and the skip reported: %v\n%s", got, out)
	}
	if out, _ = sweepOnce(t, dev, ev); !strings.Contains(out, "0 new commits judged") {
		t.Fatalf("the cap must move forward, not retry the skipped commits: %s", out)
	}
}
