package buildrules

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// run executes git in dir with every repository-local hook variable cleared (a past
// fixture polluted the real repo's config through an inherited GIT_DIR) and a throwaway
// identity, so nothing here can touch the checkout the tests run from.
func run(t *testing.T, dir string, name string, args ...string) string {
	t.Helper()
	c := exec.Command(name, args...)
	c.Dir = dir
	c.Env = append(gitEnv(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v: %v\n%s", name, args, err, out)
	}
	return string(out)
}

func gitc(t *testing.T, dir string, args ...string) string {
	return run(t, dir, "git", append([]string{"-c", "user.name=Writer", "-c", "user.email=writer@x.test", "-c", "commit.gpgsign=false"}, args...)...)
}

type spec struct {
	subject, trailers, author string
	files                     map[string]string
}

// repoWith builds a repo whose "main" has one commit and whose HEAD adds the given commits.
func repoWith(t *testing.T, commits ...spec) string {
	t.Helper()
	dir := t.TempDir()
	gitc(t, dir, "init", "-q", "-b", "main")
	os.WriteFile(filepath.Join(dir, "seed.txt"), []byte("x"), 0o644)
	gitc(t, dir, "add", "seed.txt")
	gitc(t, dir, "commit", "-q", "-m", "seed")
	gitc(t, dir, "checkout", "-q", "-b", "work")
	for _, c := range commits {
		for p, body := range c.files {
			os.MkdirAll(filepath.Dir(filepath.Join(dir, p)), 0o755)
			os.WriteFile(filepath.Join(dir, p), []byte(body), 0o644)
			gitc(t, dir, "add", p)
		}
		args := []string{"commit", "-q", "-m", c.subject + "\n\n" + c.trailers}
		if c.author != "" {
			args = append(args, "--author", c.author)
		}
		gitc(t, dir, args...)
	}
	return dir
}

func results(t *testing.T, dir string) map[string]string { return resultsMode(t, dir, false) }

func resultsMode(t *testing.T, dir string, pushing bool) map[string]string {
	t.Helper()
	fs, err := CheckRange(context.Background(), dir, "main..HEAD", pushing)
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]string{}
	for _, f := range fs {
		m[f.Rule] = f.Result
		if f.WouldBlock != (f.Result == ResultWarn) {
			t.Errorf("%s: would_block=%v with result %s", f.Rule, f.WouldBlock, f.Result)
		}
	}
	return m
}

func TestCommitRules(t *testing.T) {
	goFile := map[string]string{"pkg/a.go": "package a"}
	full := "Reuses: internal/x\nBuilder-Model: claude-sonnet\nReviewed-by: Ra"
	cases := []struct {
		name string
		c    spec
		want map[string]string
	}{
		{"all present", spec{"feat: a", full, "", goFile}, map[string]string{RuleReuse: "ok", RuleBuilder: "ok", RuleReviewer: "ok"}},
		{"evaluated-not-reused counts", spec{"feat: a", "Evaluated-not-reused: x (wrong job)\nBuilder-Model: m\nReviewed-by: Ra", "", goFile}, map[string]string{RuleReuse: "ok", RuleBuilder: "ok", RuleReviewer: "ok"}},
		{"no reuse trailer", spec{"feat: a", "Builder-Model: m\nReviewed-by: Ra", "", goFile}, map[string]string{RuleReuse: "warn", RuleBuilder: "ok", RuleReviewer: "ok"}},
		{"no builder model", spec{"feat: a", "Reuses: x\nReviewed-by: Ra", "", goFile}, map[string]string{RuleReuse: "ok", RuleBuilder: "warn", RuleReviewer: "ok"}},
		{"no reviewer", spec{"feat: a", "Reuses: x\nBuilder-Model: m", "", goFile}, map[string]string{RuleReuse: "ok", RuleBuilder: "ok", RuleReviewer: "warn"}},
		{"reviewer is the builder model", spec{"feat: a", "Reuses: x\nBuilder-Model: claude-sonnet\nReviewed-by: Claude-Sonnet", "", goFile}, map[string]string{RuleReuse: "ok", RuleBuilder: "ok", RuleReviewer: "warn"}},
		{"reviewer is the commit author", spec{"feat: a", "Reuses: x\nBuilder-Model: m\nReviewed-by: Ra <ra@x.test>", "Ra <ra@x.test>", goFile}, map[string]string{RuleReuse: "ok", RuleBuilder: "ok", RuleReviewer: "warn"}},
		{"co-authored-by is not the writer", spec{"feat: a", "Reuses: x\nBuilder-Model: claude-sonnet\nReviewed-by: Claude Opus\nCo-Authored-By: Claude Opus <n@x.test>", "", goFile}, map[string]string{RuleReuse: "ok", RuleBuilder: "ok", RuleReviewer: "ok"}},
		{"docs and changelog only is exempt", spec{"docs: a", "", "", map[string]string{"docs/a.md": "x", "changelog.d/1.md": "x"}}, map[string]string{RuleReuse: "exempt", RuleBuilder: "exempt", RuleReviewer: "exempt"}},
		{"release-prep is exempt", spec{"chore(release): v1", "", "", map[string]string{"VERSION": "1", "pkg/a.go": "package a"}}, map[string]string{RuleReuse: "exempt", RuleBuilder: "exempt", RuleReviewer: "exempt"}},
		{"generated and test files only is exempt", spec{"test: a", "", "", map[string]string{"pkg/a_test.go": "package a", "pkg/x.pb.go": "package a"}}, map[string]string{RuleReuse: "exempt", RuleBuilder: "exempt", RuleReviewer: "exempt"}},
		{"new script needs reuse too", spec{"feat: s", "Builder-Model: m\nReviewed-by: Ra", "", map[string]string{"scripts/run.sh": "#!/bin/sh"}}, map[string]string{RuleReuse: "warn", RuleBuilder: "ok", RuleReviewer: "ok"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := results(t, repoWith(t, tc.c))
			for rule, want := range tc.want {
				if got[rule] != want {
					t.Errorf("%s = %q, want %q (all: %v)", rule, got[rule], want, got)
				}
			}
		})
	}
}

func TestFolders(t *testing.T) {
	root := t.TempDir()
	mk := func(name, url string, size int, age time.Duration) {
		d := filepath.Join(root, name)
		gitc(t, root, "init", "-q", "-b", "main", name)
		gitc(t, d, "remote", "add", "origin", url)
		os.WriteFile(filepath.Join(d, "blob"), bytes.Repeat([]byte("x"), size), 0o644)
		os.Chtimes(d, time.Now().Add(-age), time.Now().Add(-age))
	}
	mk("app", "https://example.test/app.git", 10, 0)
	mk("app-probe", "https://example.test/app.git", 1000, time.Hour)
	mk("other", "https://example.test/other.git", 10, 0)
	os.MkdirAll(filepath.Join(root, "Library", "app-in-library"), 0o755)

	fs := CheckFolders(context.Background(), "r", []string{root})
	var warn []Finding
	for _, f := range fs {
		if f.Result == ResultWarn {
			warn = append(warn, f)
		}
	}
	if len(warn) != 1 || warn[0].Count != 2 || warn[0].Bytes < 1000 || !warn[0].WouldBlock {
		t.Fatalf("want one warning for 2 checkouts holding >=1000 bytes, got %+v", fs)
	}
	if _, err := os.Stat(filepath.Join(root, "app-probe")); err != nil {
		t.Fatal("the check must never delete or move a folder")
	}

	home := t.TempDir()
	t.Setenv("HOME", home)
	os.MkdirAll(filepath.Join(home, "Documents", "x"), 0o755)
	fs = CheckFolders(context.Background(), "r", []string{filepath.Join(home, "Documents"), home})
	for _, f := range fs {
		if f.Result == ResultWarn || f.Result == ResultOK && strings.Contains(f.Found, "no duplicate") && len(fs) == 1 {
			t.Fatalf("protected folders must be skipped, got %+v", fs)
		}
	}
}

func TestEvidenceLineAndBound(t *testing.T) {
	dir := repoWith(t, spec{"feat: SECRET-SUBJECT", "Builder-Model: m\nReviewed-by: Ra\nSECRET-BODY: x", "", map[string]string{"pkg/a.go": "SECRET-CONTENT"}})
	ev := filepath.Join(t.TempDir(), "sub", "b.jsonl")
	var out bytes.Buffer
	err := Run(context.Background(), Options{Root: dir, Range: "main..HEAD", Agent: "tester", Evidence: ev, Commits: true,
		Now: func() time.Time { return time.Date(2026, 12, 19, 1, 2, 3, 0, time.UTC) }}, &out)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "warning only, nothing blocked) reuse-first") {
		t.Errorf("missing warning line: %q", out.String())
	}
	raw, _ := os.ReadFile(ev)
	for _, leak := range []string{"SECRET-SUBJECT", "SECRET-BODY", "SECRET-CONTENT"} {
		if strings.Contains(string(raw), leak) {
			t.Errorf("evidence leaked %s", leak)
		}
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 3 {
		t.Fatalf("want 3 lines (one per rule), got %d: %s", len(lines), raw)
	}
	var f Finding
	if err := json.Unmarshal([]byte(lines[0]), &f); err != nil {
		t.Fatal(err)
	}
	if f.Rule != RuleReuse || f.Result != "warn" || !f.WouldBlock || f.Agent != "tester" || f.Range != "main..HEAD" || f.TS != "2026-12-19T01:02:03Z" || f.Repo == "" {
		t.Errorf("unexpected evidence line %+v", f)
	}
	if st, _ := os.Stat(ev); st.Mode().Perm() != 0o600 {
		t.Errorf("evidence mode %v", st.Mode().Perm())
	}

	// bound: many appends never grow the file past max, and every kept line stays whole JSON
	small := filepath.Join(t.TempDir(), "s.jsonl")
	for i := 0; i < 200; i++ {
		if err := Append(small, []Finding{{TS: "2026-12-19T00:00:00Z", Repo: "r", Rule: RuleReuse, Result: "ok", Found: strings.Repeat("y", 50)}}, 2048); err != nil {
			t.Fatal(err)
		}
	}
	st, _ := os.Stat(small)
	if st.Size() > 2048 {
		t.Errorf("evidence grew to %d past the 2048 bound", st.Size())
	}
	b, _ := os.ReadFile(small)
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if json.Unmarshal([]byte(l), &Finding{}) != nil {
			t.Fatalf("trimmed file holds a broken line %q", l)
		}
	}
}

func TestSummary(t *testing.T) {
	ev := filepath.Join(t.TempDir(), "e.jsonl")
	old := Finding{TS: "2026-01-01T00:00:00Z", Repo: "r", Rule: RuleReuse, Result: "warn", WouldBlock: true}
	now := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	mk := func(rule, res string) Finding {
		return Finding{TS: now.Format(time.RFC3339), Repo: "r", Rule: rule, Result: res, WouldBlock: res == "warn"}
	}
	Append(ev, []Finding{old, mk(RuleReuse, "warn"), mk(RuleReuse, "ok"), mk(RuleBuilder, "warn")}, MaxEvidenceBytes)
	var out bytes.Buffer
	if err := Summary(&out, ev, now.Add(-24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	s := out.String()
	if !strings.Contains(s, "3 distinct findings, 2 would have been blocked") || !strings.Contains(s, "reuse-first") {
		t.Errorf("summary wrong: %s", s)
	}
	if !regexpRow(s, "reuse-first", "2", "1", "1", "2") {
		t.Errorf("reuse row wrong: %s", s)
	}
}

// Review happens after the push: pushing makes a MISSING reviewer "pending" (no warning, not
// would_block); a reviewer who is the writer still warns; without the flag a missing one warns.
func TestPushingMakesMissingReviewerPending(t *testing.T) {
	goFile := map[string]string{"pkg/a.go": "package a"}
	cases := []struct {
		name, trailers string
		pushing        bool
		want           string
		wantBlock      bool
	}{
		{"missing, pushing", "Reuses: x\nBuilder-Model: claude-sonnet", true, ResultPending, false},
		{"missing, on main", "Reuses: x\nBuilder-Model: claude-sonnet", false, ResultWarn, true},
		{"same agent, pushing", "Reuses: x\nBuilder-Model: claude-sonnet\nReviewed-by: claude-sonnet", true, ResultWarn, true},
		{"different reviewer, pushing", "Reuses: x\nBuilder-Model: claude-sonnet\nReviewed-by: Ra", true, ResultOK, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := repoWith(t, spec{"feat: a", tc.trailers, "", goFile})
			fs, err := CheckRange(context.Background(), dir, "main..HEAD", tc.pushing)
			if err != nil {
				t.Fatal(err)
			}
			for _, f := range fs {
				if f.Rule == RuleReviewer && (f.Result != tc.want || f.WouldBlock != tc.wantBlock) {
					t.Errorf("reviewer = %s/would_block=%v, want %s/%v", f.Result, f.WouldBlock, tc.want, tc.wantBlock)
				}
			}
		})
	}
	// and no warning line is printed for a pending reviewer
	dir := repoWith(t, spec{"feat: a", "Reuses: x\nBuilder-Model: m", "", goFile})
	var out bytes.Buffer
	if err := Run(context.Background(), Options{Root: dir, Range: "main..HEAD", Commits: true, Pushing: true}, &out); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "independent-review") {
		t.Errorf("pending reviewer printed a warning: %q", out.String())
	}
}

// Re-pushing, or seeing the same duplicate-folder group on every push, counts once.
func TestSummaryCountsDistinctFindings(t *testing.T) {
	dir := repoWith(t, spec{"feat: a", "Builder-Model: m", "", map[string]string{"pkg/a.go": "package a"}})
	ev := filepath.Join(t.TempDir(), "e.jsonl")
	base := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	for i := 0; i < 3; i++ { // the same branch pushed three times
		now := base.Add(time.Duration(i) * time.Minute)
		if err := Run(context.Background(), Options{Root: dir, Range: "main..HEAD", Commits: true, Pushing: true, Evidence: ev,
			Now: func() time.Time { return now }}, &bytes.Buffer{}); err != nil {
			t.Fatal(err)
		}
	}
	// the same folder group seen with different sizes, plus a second, different group
	grp := func(key string, bytes int64) Finding {
		return Finding{TS: base.Format(time.RFC3339), Repo: "r", Rule: RuleFolders, Result: ResultWarn, WouldBlock: true, Key: key, Count: 2, Bytes: bytes}
	}
	if err := Append(ev, []Finding{grp("g1", 100), grp("g1", 999999), grp("g2", 5)}, MaxEvidenceBytes); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := Summary(&out, ev, base.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	s := out.String()
	// per repo: reuse 1 warn (3 raw), builder 1 ok (3 raw), reviewer 1 pending (3 raw), folders 2 distinct (3 raw)
	if !strings.Contains(s, "5 distinct findings, 3 would have been blocked") || !strings.Contains(s, "12 evidence lines") {
		t.Errorf("headline wrong:\n%s", s)
	}
	if !regexpRow(s, "reuse-first", "1", "1", "1", "3") {
		t.Errorf("re-push counted more than once:\n%s", s)
	}
	if !regexpRow(s, "one-build-folder", "2", "2", "2", "3") {
		t.Errorf("folder group not deduped by group:\n%s", s)
	}
	if lines, _ := os.ReadFile(ev); strings.Count(string(lines), "\n") != 12 {
		t.Errorf("raw evidence lines must stay as written")
	}
}

func regexpRow(s, rule string, cols ...string) bool {
	for _, l := range strings.Split(s, "\n") {
		if f := strings.Fields(l); len(f) == 2+len(cols) && f[0] == rule && strings.Join(f[2:], " ") == strings.Join(cols, " ") {
			return true
		}
	}
	return false
}

// The hook function must leave the push verdict alone however the checker fails.
func TestHookFailureNeverChangesVerdict(t *testing.T) {
	hook, _ := filepath.Abs("../../../.githooks/gate-advise.sh")
	tmp := t.TempDir()
	script := func(name, body string) string {
		p := filepath.Join(tmp, name)
		os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755)
		return p
	}
	cases := []struct {
		name, bin, wantOut string
	}{
		{"checker exits non-zero", script("fail", "echo boom; exit 3"), "did not finish (status 3)"},
		{"checker missing", filepath.Join(tmp, "nope"), "did not finish"},
		{"checker too slow", script("slow", "exec sleep 30"), "did not finish"},
		{"checker warns and exits 0", script("ok", "echo '  warn line'"), "warn line"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := exec.Command("bash", "-c", `set -e; . "$1"; build_rules_warn a..b || true; build_rules_warn a..b; echo VERDICT-UNCHANGED`, "_", hook)
			c.Dir = t.TempDir()
			c.Env = append(gitEnv(), "MAAT_BUILD_RULES_BIN="+tc.bin, "MAAT_BUILD_RULES_TIMEOUT=1", "GATE_OUT="+tmp)
			start := time.Now()
			out, err := c.CombinedOutput()
			if err != nil {
				t.Fatalf("hook function changed the verdict: %v\n%s", err, out)
			}
			if !strings.Contains(string(out), "VERDICT-UNCHANGED") || !strings.Contains(string(out), tc.wantOut) {
				t.Errorf("output %q missing %q", out, tc.wantOut)
			}
			if time.Since(start) > 10*time.Second {
				t.Errorf("time limit not honored: %v", time.Since(start))
			}
		})
	}
}
