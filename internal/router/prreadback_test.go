package router

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	shaA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	shaB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	shaC = "cccccccccccccccccccccccccccccccccccccccc"

	shaBase = "dddddddddddddddddddddddddddddddddddddddd"
)

type fakePR struct {
	head, updated, state, checkStatus string
}

// fakeGH stands in for gh: no network, counts every call, advances a fake clock.
type fakeGH struct {
	now      time.Time
	step     time.Duration
	prs      map[int]*fakePR // open PRs are listed; all are viewable
	listRaw  string          // overrides the list reply when set
	failList bool
	calls    []string

	afterList func() // runs after a list reply, to simulate a push in between
}

func (f *fakeGH) run(_ context.Context, args ...string) ([]byte, error) {
	f.calls = append(f.calls, strings.Join(args, " "))
	f.now = f.now.Add(f.step)
	switch {
	case args[0] == "release":
		return []byte(`{"tagName":"v1"}`), nil
	case args[1] == "list":
		if f.failList {
			return nil, fmt.Errorf("forbidden")
		}
		if f.listRaw != "" {
			return []byte(f.listRaw), nil
		}
		rows := []map[string]any{}
		for n := 1; n < 100; n++ {
			if p, ok := f.prs[n]; ok && p.state == "OPEN" {
				rows = append(rows, map[string]any{"number": n, "headRefOid": p.head, "baseRefOid": shaBase, "updatedAt": p.updated})
			}
		}
		if f.afterList != nil {
			defer f.afterList()
		}
		return json.Marshal(rows)
	case args[1] == "view":
		var n int
		fmt.Sscan(args[2], &n)
		p := f.prs[n]
		return json.Marshal(map[string]any{"number": n, "state": p.state, "headRefOid": p.head, "updatedAt": p.updated,
			"title": "t", "statusCheckRollup": []map[string]string{{"status": p.checkStatus}}})
	case args[1] == "diff": // gh pr diff answers for whatever the head is NOW
		var n int
		fmt.Sscan(args[2], &n)
		return []byte("diff --git a b\nfor " + f.prs[n].head + "\n"), nil
	case args[0] == "api":
		return []byte("diff --git a b\nfor " + strings.TrimPrefix(args[1], "repos/SirsiMaster/r1/compare/") + "\n"), nil
	}
	return nil, fmt.Errorf("unexpected %v", args)
}

func (f *fakeGH) count(sub string) int {
	c := 0
	for _, s := range f.calls {
		if strings.Contains(s, sub) {
			c++
		}
	}
	return c
}

func newRB(t *testing.T, f *fakeGH) (*PRReadback, string, *[]string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "pr-readback")
	var logs []string
	p := &PRReadback{Dir: dir, Repos: []string{"r1"}, Now: func() time.Time { return f.now }, Budget: 45 * time.Second,
		Run: f.run, Log: func(s string) { logs = append(logs, s) }}
	return p, filepath.Join(dir, "r1"), &logs
}

func newFake() *fakeGH {
	return &fakeGH{now: time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC),
		prs: map[int]*fakePR{1: {shaA, "u1", "OPEN", "COMPLETED"}}}
}

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

func TestPRReadbackIdlePassCostsOneListCall(t *testing.T) {
	f := newFake()
	p, rd, _ := newRB(t, f)
	p.Pass()
	if !exists(filepath.Join(rd, "1.json")) || !exists(filepath.Join(rd, "1-"+shaA+".diff")) || !exists(filepath.Join(rd, "UPDATED")) {
		t.Fatal("first pass must write json, diff, UPDATED")
	}
	if st, _ := os.Stat(rd); st.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode %v", st.Mode().Perm())
	}
	if st, _ := os.Stat(filepath.Join(rd, "1.json")); st.Mode().Perm() != 0o600 {
		t.Fatalf("file mode %v", st.Mode().Perm())
	}
	f.calls = nil
	p.Pass()
	if len(f.calls) != 1 || f.count("pr list") != 1 {
		t.Fatalf("idle pass should be one list call, got %v", f.calls)
	}
}

func TestPRReadbackNewHeadFetchesOneNewDiff(t *testing.T) {
	f := newFake()
	p, rd, _ := newRB(t, f)
	p.Pass()
	f.prs[1].head, f.prs[1].updated = shaB, "u2"
	f.calls = nil
	p.Pass()
	if f.count("pr view") != 1 || f.count("compare/") != 1 {
		t.Fatalf("want 1 view + 1 diff, got %v", f.calls)
	}
	if !exists(filepath.Join(rd, "1-"+shaB+".diff")) || !exists(filepath.Join(rd, "1-"+shaA+".diff")) {
		t.Fatal("new diff written, old kept")
	}
}

// A push between the list call and the diff call must not leave a diff named
// after the old head holding the new head's content.
func TestPRReadbackDiffIsPinnedToTheListedShas(t *testing.T) {
	f := newFake()
	f.afterList = func() { f.prs[1].head = shaB }
	p, rd, _ := newRB(t, f)
	p.Pass()
	if f.count("pr diff") != 0 || f.count("compare/"+shaBase+"..."+shaA) != 1 {
		t.Fatalf("want one pinned compare call, got %v", f.calls)
	}
	b, err := os.ReadFile(filepath.Join(rd, "1-"+shaA+".diff"))
	if err != nil || !strings.Contains(string(b), shaBase+"..."+shaA) || strings.Contains(string(b), shaB) {
		t.Fatalf("diff named for %s must hold exactly that commit's range: %q %v", shaA, b, err)
	}
	if f.count("Accept: application/vnd.github.diff") != 1 {
		t.Fatalf("missing diff Accept header: %v", f.calls)
	}
}

func TestPRReadbackRunningChecksRefetchJSONOnly(t *testing.T) {
	f := newFake()
	f.prs[1].checkStatus = "IN_PROGRESS"
	p, _, _ := newRB(t, f)
	p.Pass()
	f.calls = nil
	p.Pass()
	if f.count("pr view") != 1 || f.count("compare/") != 0 {
		t.Fatalf("running checks: one view, no diff; got %v", f.calls)
	}
	f.prs[1].checkStatus = "COMPLETED"
	p.Pass()
	f.calls = nil
	p.Pass()
	if len(f.calls) != 1 {
		t.Fatalf("settled again: list only, got %v", f.calls)
	}
}

func TestPRReadbackFailureKeepsOldFilesAndLogsOnce(t *testing.T) {
	f := newFake()
	p, rd, logs := newRB(t, f)
	p.Pass()
	before, _ := os.ReadFile(filepath.Join(rd, "UPDATED"))
	f.failList = true
	f.now = f.now.Add(time.Hour)
	p.Pass()
	p.Pass()
	after, _ := os.ReadFile(filepath.Join(rd, "UPDATED"))
	if string(before) != string(after) || !exists(filepath.Join(rd, "1.json")) {
		t.Fatal("old files and UPDATED must stay")
	}
	if len(*logs) != 1 {
		t.Fatalf("want exactly one log line, got %v", *logs)
	}
	for _, l := range *logs {
		if strings.Contains(l, "diff --git") {
			t.Fatal("log leaked content")
		}
	}
}

func TestPRReadbackRefusesBadNumberAndSha(t *testing.T) {
	f := newFake()
	f.listRaw = fmt.Sprintf(`[{"number":0,"headRefOid":"%s","updatedAt":"u"},{"number":-3,"headRefOid":"%s","updatedAt":"u"},{"number":7,"headRefOid":"../../etc/passwd","updatedAt":"u"},{"number":8,"headRefOid":"%s","updatedAt":"u"}]`, shaA, shaA, "ABC")
	p, rd, _ := newRB(t, f)
	p.Pass()
	if f.count("pr view") != 0 || f.count("compare/") != 0 {
		t.Fatalf("bad rows must cost no fetch: %v", f.calls)
	}
	es, _ := os.ReadDir(rd)
	for _, e := range es {
		if e.Name() != "UPDATED" && e.Name() != "latest-release.json" {
			t.Fatalf("unexpected file %s", e.Name())
		}
	}
}

func TestPRReadbackDoesNotFollowSymlinks(t *testing.T) {
	f := newFake()
	p, rd, _ := newRB(t, f)
	outside := filepath.Join(t.TempDir(), "victim")
	os.WriteFile(outside, []byte("keep"), 0o600)
	os.MkdirAll(rd, 0o700)
	os.Symlink(outside, filepath.Join(rd, "1.json"))
	os.Symlink(outside, filepath.Join(rd, "1-"+shaA+".diff"))
	os.Symlink(outside, filepath.Join(rd, ".1.json.tmp"))
	p.Pass()
	if b, _ := os.ReadFile(outside); string(b) != "keep" {
		t.Fatal("wrote through a symlink")
	}
	if st, _ := os.Lstat(filepath.Join(rd, "1.json")); st.Mode()&os.ModeSymlink != 0 {
		t.Fatal("symlink should have been replaced by a regular file")
	}
	// A symlinked repo folder is refused outright.
	p2, rd2, _ := newRB(t, newFake())
	target := t.TempDir()
	os.MkdirAll(filepath.Dir(rd2), 0o700)
	os.Symlink(target, rd2)
	p2.Pass()
	if es, _ := os.ReadDir(target); len(es) != 0 {
		t.Fatalf("wrote into symlinked folder: %v", es)
	}
}

func TestPRReadbackCleanupRemovesOnlyOwnExpiredFiles(t *testing.T) {
	f := newFake()
	f.prs[1].state = "MERGED" // not listed any more
	f.prs[4] = &fakePR{shaC, "u", "OPEN", "COMPLETED"}
	p, rd, _ := newRB(t, f)
	os.MkdirAll(rd, 0o700)
	old := f.now.Add(-15 * 24 * time.Hour)
	recent := f.now.Add(-2 * 24 * time.Hour)
	put := func(name, body string, at time.Time) string {
		path := filepath.Join(rd, name)
		os.WriteFile(path, []byte(body), 0o600)
		os.Chtimes(path, at, at)
		return path
	}
	put("2.json", `{"number":2,"state":"MERGED","headRefOid":"`+shaA+`"}`, old)
	put("2-"+shaA+".diff", "d", old)
	put("3.json", `{"number":3,"state":"CLOSED","headRefOid":"`+shaB+`"}`, recent)
	put("3-"+shaB+".diff", "d", recent)
	put("4.json", `{"number":4,"state":"OPEN","headRefOid":"`+shaC+`"}`, old)
	put("4-"+shaC+".diff", "d", old)
	put("4-"+shaA+".diff", "d", old) // superseded head of an open PR
	put("notes.txt", "mine", old)
	put("latest-release.json", "{}", old)
	put("UPDATED", "x", old)
	put("12.json.bak", "x", old)
	outside := filepath.Join(t.TempDir(), "victim")
	os.WriteFile(outside, []byte("keep"), 0o600)
	os.Symlink(outside, filepath.Join(rd, "9.json"))
	os.Mkdir(filepath.Join(rd, "5.json.d"), 0o700)
	p.Pass()
	for _, gone := range []string{"2.json", "2-" + shaA + ".diff", "4-" + shaA + ".diff"} {
		if exists(filepath.Join(rd, gone)) {
			t.Errorf("%s should be deleted", gone)
		}
	}
	for _, kept := range []string{"3.json", "3-" + shaB + ".diff", "4.json", "4-" + shaC + ".diff", "notes.txt", "latest-release.json", "12.json.bak", "9.json", "5.json.d"} {
		if !exists(filepath.Join(rd, kept)) {
			t.Errorf("%s must be kept", kept)
		}
	}
	if b, _ := os.ReadFile(outside); string(b) != "keep" {
		t.Fatal("victim touched")
	}
}

func TestPRReadbackFinalStateWrittenOnce(t *testing.T) {
	f := newFake()
	p, rd, _ := newRB(t, f)
	p.Pass()
	f.prs[1].state = "MERGED"
	f.calls = nil
	p.Pass()
	if f.count("pr view") != 1 {
		t.Fatalf("one final view, got %v", f.calls)
	}
	if b, _ := os.ReadFile(filepath.Join(rd, "1.json")); !strings.Contains(string(b), "MERGED") {
		t.Fatal("final state not written")
	}
	f.calls = nil
	p.Pass()
	if len(f.calls) != 1 {
		t.Fatalf("then list only, got %v", f.calls)
	}
}

func TestPRReadbackBudgetStopResumes(t *testing.T) {
	f := newFake()
	f.step = 20 * time.Second
	f.prs[2] = &fakePR{shaB, "u", "OPEN", "COMPLETED"}
	f.prs[3] = &fakePR{shaC, "u", "OPEN", "COMPLETED"}
	p, rd, _ := newRB(t, f)
	p.Pass()
	if exists(filepath.Join(rd, "UPDATED")) {
		t.Fatal("budget stop must not stamp UPDATED")
	}
	if f.count("pr list") != 1 || len(f.calls) > 4 {
		t.Fatalf("pass overran its budget: %v", f.calls)
	}
	for i := 0; i < 5 && !exists(filepath.Join(rd, "UPDATED")); i++ {
		p.Pass()
	}
	for n, sha := range map[int]string{1: shaA, 2: shaB, 3: shaC} {
		if !exists(filepath.Join(rd, fmt.Sprintf("%d-%s.diff", n, sha))) {
			t.Fatalf("PR %d not resumed", n)
		}
	}
	if !exists(filepath.Join(rd, "UPDATED")) {
		t.Fatal("UPDATED never written")
	}
}

func TestPRReadbackDutyDoesNothingWithoutGH(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := RunPRReadbackDuty("", ""); err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Join(home, ".sirsi", "pr-readback")) {
		t.Fatal("must do nothing when fleet-bin/gh is missing")
	}
}

func TestPRReadbackEnvStripsTokens(t *testing.T) {
	out := ghEnv([]string{"A=1", "GH_TOKEN=x", "GITHUB_TOKEN=y", "GH_TOKENX=z"})
	if strings.Join(out, ",") != "A=1,GH_TOKENX=z" {
		t.Fatalf("got %v", out)
	}
}
