package verdict

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

var now = time.Date(2026, 12, 19, 18, 0, 0, 0, time.UTC)

func mkdir(p string) error { return os.MkdirAll(p, 0o700) }

// fakeProbe is a host where nothing is protected, recent, tracked, open or busy.
func fakeProbe() Probe {
	return Probe{
		Home:        "/h",
		Now:         func() time.Time { return now },
		Validate:    func(string) error { return nil },
		Resolve:     func(p string) (string, error) { return p, nil },
		Contains:    func(string) error { return nil },
		NewestWrite: func(string, int) (time.Time, error) { return now.Add(-72 * time.Hour), nil },
		GitTracked:  func(string) bool { return false },
		InUse:       func(string) bool { return false },
		Running:     func(string) bool { return false },
	}
}

func authorized(glob string) *Store {
	s := &Store{}
	if _, err := s.Record(glob, Go, "owner", "gradle", "ref-1", false, now); err != nil {
		panic(err)
	}
	return s
}

func TestWeigh(t *testing.T) {
	cases := []struct {
		name      string
		path      string
		store     *Store
		probe     func(*Probe)
		sensitive bool
		want      Action
	}{
		{"unknown pattern asks", "/h/.gradle/caches", &Store{}, nil, false, Ask},
		{"owner go authorizes", "/h/.gradle/caches", authorized("~/.gradle/caches"), nil, false, Go},
		{"child of authorized path", "/h/.gradle/caches/x", authorized("~/.gradle/caches"), nil, false, Go},
		{"one owner go is not enough when sensitive", "/h/.gradle/caches", authorized("~/.gradle/caches"), nil, true, Ask},
		{"protected path refused", "/h/.gradle/caches", authorized("~/.gradle/caches"),
			func(p *Probe) { p.Validate = func(string) error { return errors.New("BLOCKED") } }, false, NoGo},
		{"personal folder refused", "/h/Music/x", authorized("~/Music/x"), nil, false, NoGo},
		{"recent write refused", "/h/.gradle/caches", authorized("~/.gradle/caches"),
			func(p *Probe) {
				p.NewestWrite = func(string, int) (time.Time, error) { return now.Add(-time.Hour), nil }
			}, false, NoGo},
		{"unreadable mtime refused", "/h/.gradle/caches", authorized("~/.gradle/caches"),
			func(p *Probe) {
				p.NewestWrite = func(string, int) (time.Time, error) { return time.Time{}, errors.New("denied") }
			}, false, NoGo},
		{"git-tracked refused", "/h/.gradle/caches", authorized("~/.gradle/caches"),
			func(p *Probe) { p.GitTracked = func(string) bool { return true } }, false, NoGo},
		{"open file refused", "/h/.gradle/caches", authorized("~/.gradle/caches"),
			func(p *Probe) { p.InUse = func(string) bool { return true } }, false, NoGo},
		{"native cache still refused on recent writes", "/h/.npm", authorized("~/.npm"),
			func(p *Probe) {
				p.NewestWrite = func(string, int) (time.Time, error) { return now, nil }
			}, false, NoGo},
		{"native cache authorized", "/h/.npm", authorized("~/.npm"), nil, false, Go},
		{"parent of protected material refused", "/h/.gradle/caches", authorized("~/.gradle/caches"),
			func(p *Probe) { p.Contains = func(string) error { return errors.New("holds ~/.ssh") } }, false, NoGo},
		{"link to protected target refused", "/h/.gradle/caches", authorized("~/.gradle/caches"),
			func(p *Probe) {
				p.Resolve = func(string) (string, error) { return "/h/.ssh", nil }
				p.Validate = func(s string) error {
					if s == "/h/.ssh" {
						return errors.New("BLOCKED")
					}
					return nil
				}
			}, false, NoGo},
		{"link to personal folder refused", "/h/.gradle/caches", authorized("~/.gradle/caches"),
			func(p *Probe) { p.Resolve = func(string) (string, error) { return "/h/Documents/x", nil } }, false, NoGo},
		{"unresolvable path refused", "/h/.gradle/caches", authorized("~/.gradle/caches"),
			func(p *Probe) { p.Resolve = func(string) (string, error) { return "", errors.New("gone") } }, false, NoGo},
		{"native cache defers while its tool runs", "/h/.npm", authorized("~/.npm"),
			func(p *Probe) { p.Running = func(string) bool { return true } }, false, Defer},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := fakeProbe()
			if tc.probe != nil {
				tc.probe(&p)
			}
			if got := Weigh(tc.path, tc.store, p, tc.sensitive); got.Action != tc.want {
				t.Fatalf("got %s (%s), want %s", got.Action, got.Reason, tc.want)
			}
		})
	}
}

func TestNeverListBeatsAuthority(t *testing.T) {
	s := authorized("~/.gradle/caches")
	s.AddNever("~/.gradle")
	s.AddNever("~/.gradle") // idempotent
	if len(s.Never) != 1 {
		t.Fatalf("never list duplicated: %v", s.Never)
	}
	if v := Weigh("/h/.gradle/caches", s, fakeProbe(), false); v.Action != NoGo {
		t.Fatalf("never-listed path judged %s", v.Action)
	}
}

func TestNoGoIsStickyUntilReversed(t *testing.T) {
	s := authorized("~/.gradle/caches")
	for i := 0; i < 5; i++ { // lane answers cannot outvote a later no-go
		_, _ = s.Record("~/.gradle/caches", Go, "lane", "", "", false, now)
	}
	_, _ = s.Record("~/.gradle/caches", NoGo, "gradle-lane", "", "", false, now)
	if v := Weigh("/h/.gradle/caches", s, fakeProbe(), false); v.Action != NoGo {
		t.Fatalf("after a no-go got %s", v.Action)
	}
	_, _ = s.Record("~/.gradle/caches", Go, "owner", "", "ref-2", false, now)
	if v := Weigh("/h/.gradle/caches", s, fakeProbe(), false); v.Action != Go {
		t.Fatalf("owner reversal not honored: %s (%.2f)", v.Action, v.Confidence)
	}
}

func TestOwnerRefusalSurvivesLaneGo(t *testing.T) {
	s := &Store{}
	if _, err := s.Record("~/x", NoGo, "owner", "", "", false, now); err == nil {
		t.Fatal("owner verdict accepted without a decision reference")
	}
	_, _ = s.Record("~/x", NoGo, "owner", "", "ref-1", false, now)
	if _, err := s.Record("~/x", Go, "lane", "", "", false, now); err == nil {
		t.Fatal("lane go overwrote an owner no-go")
	}
	if v := Weigh("/h/x", s, fakeProbe(), false); v.Action != NoGo {
		t.Fatalf("owner refusal lost: %s", v.Action)
	}
	if _, err := s.Record("~/x", Go, "owner", "", "ref-2", false, now); err != nil {
		t.Fatal(err)
	}
	if v := Weigh("/h/x", s, fakeProbe(), false); v.Action != Go {
		t.Fatalf("owner reversal not honored: %s (%.2f)", v.Action, v.Confidence)
	}
}

// An exact refusal wins over a generalized grant in either insertion order.
func TestRefusalBeatsGeneralizedGoEitherOrder(t *testing.T) {
	for _, refuseFirst := range []bool{true, false} {
		s := &Store{}
		grant := func() { _, _ = s.Record("~/wt/run-20261208", Go, "owner", "", "r", true, now) }
		refusal := func() { _, _ = s.Record("~/wt/run-20261209", NoGo, "lane", "", "", false, now) }
		if refuseFirst {
			refusal()
			grant()
		} else {
			grant()
			refusal()
		}
		if v := Weigh("/h/wt/run-20261209", s, fakeProbe(), false); v.Action != NoGo {
			t.Fatalf("refuseFirst=%v: got %s via %s", refuseFirst, v.Action, v.Pattern)
		}
		if v := Weigh("/h/wt/run-20261210", s, fakeProbe(), false); v.Action != Go {
			t.Fatalf("refuseFirst=%v: sibling got %s", refuseFirst, v.Action)
		}
	}
}

func TestMutateKeepsConcurrentDecisions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a", "authority.json")
	done := make(chan error, 8)
	for i := 0; i < 8; i++ {
		go func(i int) {
			done <- Mutate(path, func(s *Store) error {
				_, err := s.Record("~/p"+string(rune('a'+i)), Go, "lane", "", "", false, now)
				return err
			})
		}(i)
	}
	for i := 0; i < 8; i++ {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if s, _ := Load(path); len(s.Patterns) != 8 {
		t.Fatalf("lost decisions: %d of 8", len(s.Patterns))
	}
}

func TestLaneLearnsSlowly(t *testing.T) {
	s := &Store{}
	for i := 1; i <= 8; i++ {
		_, _ = s.Record("~/build/out", Go, "fw-lane", "finalwishes", "", false, now)
		want := Ask
		if i == 8 { // (8+1)/(8+2) = 0.90
			want = Go
		}
		if v := Weigh("/h/build/out", s, fakeProbe(), false); v.Action != want {
			t.Fatalf("after %d lane answers got %s (%.3f), want %s", i, v.Action, v.Confidence, want)
		}
	}
}

func TestRecordRejects(t *testing.T) {
	s := &Store{}
	if _, err := s.Record("~/x", Ask, "owner", "", "r", false, now); err == nil {
		t.Fatal("recorded an ask")
	}
	if _, err := s.Record("~/x", Go, "", "", "", false, now); err == nil {
		t.Fatal("recorded a verdict with no author")
	}
}

func TestGeneralize(t *testing.T) {
	cases := map[string]string{
		"~/Development/.worktrees/fw-loadtest-20261208": "~/Development/.worktrees/fw-loadtest-*",
		"~/e3run/run-a1b2c3d4e5f6a7b8":                  "~/e3run/run-*",
		"~/.gradle/caches":                              "~/.gradle/caches",
		"~/odd[name]":                                   `~/odd\[name\]`,
		"~/wt/20261208":                                 "~/wt/20261208", // bare number stays exact
	}
	for in, want := range cases {
		if got := Generalize(in); got != want {
			t.Errorf("Generalize(%q) = %q, want %q", in, got, want)
		}
	}
	s := &Store{}
	_, _ = s.Record("~/wt/fw-loadtest-20261208", Go, "owner", "", "r", true, now)
	if len(s.Patterns) != 1 {
		t.Fatal("no pattern recorded")
	}
	e := &Store{}
	_, _ = e.Record("~/wt/fw-loadtest-20261208", Go, "owner", "", "r", false, now)
	if e.Match("~/wt/fw-loadtest-20261209") != nil {
		t.Fatal("default record generalized")
	}
	if s.Match("~/wt/fw-loadtest-20261209") == nil {
		t.Fatal("generalized pattern did not cover a sibling")
	}
	if s.Match("~/wt/fw-perf-20261209") != nil {
		t.Fatal("generalized pattern over-matched")
	}
}

func TestStoreRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a", "authority.json")
	s, err := Load(path)
	if err != nil || len(s.Patterns) != 0 {
		t.Fatalf("missing store: %v %v", s, err)
	}
	_, _ = s.Record("~/.npm", Go, "owner", "npm", "r", false, now)
	s.AddNever("~/.sirsi/hardware-admin")
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if err != nil || len(got.Patterns) != 1 || got.Patterns[0].Owner != "npm" || len(got.Never) != 1 {
		t.Fatalf("round trip lost data: %+v %v", got, err)
	}
}

func TestSnapshotGrowth(t *testing.T) {
	home := t.TempDir()
	for _, d := range []string{"e3run", "Music", "go"} {
		if err := mkdir(filepath.Join(home, d)); err != nil {
			t.Fatal(err)
		}
	}
	sizes := map[string]int64{"e3run": 30, "go": 5, "Music": 999}
	size := func(p string) int64 { return sizes[filepath.Base(p)] }
	cur, err := TakeSnapshot(home, size, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := cur.Sizes["~/Music"]; ok {
		t.Fatal("snapshot measured a personal folder")
	}
	prev := Snapshot{Sizes: map[string]int64{"~/e3run": 10, "~/go": 7}}
	g := Growth(prev, cur)
	if g[0].Path != "~/e3run" || g[0].Delta != 20 || g[1].Delta != -2 {
		t.Fatalf("growth order wrong: %+v", g)
	}
	dir := filepath.Join(home, "snaps")
	if s, err := LatestSnapshot(dir); err != nil || s != nil {
		t.Fatalf("empty dir: %v %v", s, err)
	}
	if err := SaveSnapshot(dir, cur); err != nil {
		t.Fatal(err)
	}
	if s, err := LatestSnapshot(dir); err != nil || s.Sizes["~/e3run"] != 30 {
		t.Fatalf("latest snapshot: %+v %v", s, err)
	}
}

func TestProbesFailClosed(t *testing.T) {
	if !matches("sirsi-no-such-tool-xyz") {
		t.Fatal("a missing tool must count as a match")
	}
	if matches("false") { // exit 1 = no match
		t.Fatal("exit 1 must count as no match")
	}
	if !matches("true") {
		t.Fatal("exit 0 must count as a match")
	}
	if !matches("sh", "-c", "echo diagnostics >&2; exit 1") { // lsof: exit 1 + stderr = could not look everywhere
		t.Fatal("exit 1 with diagnostics must count as a match")
	}
}

func TestInUseSeesNestedHandleAndFile(t *testing.T) {
	if _, err := exec.LookPath("lsof"); err != nil {
		t.Skip("no lsof")
	}
	root, err := filepath.EvalSymlinks(t.TempDir()) // Weigh hands probes the real path
	if err != nil {
		t.Fatal(err)
	}
	deep := filepath.Join(root, "a", "b")
	if err := mkdir(deep); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(filepath.Join(deep, "open.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if !inUse(root) {
		t.Fatal("nested open handle not seen")
	}
	if !inUse(f.Name()) {
		t.Fatal("open regular file not seen")
	}
	f.Close()
	if inUse(root) {
		t.Fatal("closed tree reported in use")
	}
}

func TestGitTrackedFailsClosed(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	root := t.TempDir()
	if err := mkdir(filepath.Join(root, "x", "repo")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "x", "repo", ".git"), []byte("gitdir: /nope"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !gitTracked(filepath.Join(root, "x")) {
		t.Fatal("repository nested below the candidate not seen")
	}
}

func TestFloorIgnoresCaseAndRefusesParents(t *testing.T) {
	s := authorized("~/documents/secret")
	s.AddNever("~/.sirsi/hardware-admin")
	for _, path := range []string{"/h/documents/secret", "/h/DOCUMENTS/secret", "/h/Library", "/h/.sirsi", "/h/.SIRSI/Hardware-Admin"} {
		if v := Weigh(path, s, fakeProbe(), false); v.Action != NoGo {
			t.Errorf("%s judged %s (%s), want nogo", path, v.Action, v.Reason)
		}
	}
}

// The home prefix folds case too: /H/Documents/x is ~/Documents/x on a
// case-insensitive volume, so lane answers on that spelling cannot reach go.
func TestFloorIgnoresCaseOfHomePrefix(t *testing.T) {
	s := &Store{}
	for _, dir := range []string{"/H/Documents/x", "/H/.sirsi/x"} {
		for i := 0; i < 10; i++ {
			_, _ = s.Record(dir, Go, "lane", "", "", false, now)
		}
		v := Weigh(dir, s, fakeProbe(), false)
		if v.Action != NoGo {
			t.Errorf("%s judged %s (%s), want nogo", dir, v.Action, v.Reason)
		}
	}
	if v := Weigh("/H/Documents/x", s, fakeProbe(), false); v.Reason != "personal folder ~/Documents is out of scope" {
		t.Errorf("reason %q, want the personal-folder refusal", v.Reason)
	}
	if got := Normalize("/H", "/h"); got != "~" {
		t.Errorf("Normalize(/H) = %q, want ~", got)
	}
	if got := Normalize("/hx/y", "/h"); got != "/hx/y" {
		t.Errorf("Normalize(/hx/y) = %q, want it left absolute", got)
	}
}

func TestRecentWriteReadsTheTarget(t *testing.T) {
	p := fakeProbe()
	p.Resolve = func(string) (string, error) { return "/h/real", nil }
	p.NewestWrite = func(path string, _ int) (time.Time, error) {
		if path != "/h/real" {
			return now.Add(-72 * time.Hour), nil // the link's own mtime: old
		}
		return now, nil
	}
	if v := Weigh("/h/.gradle/link", authorized("~/.gradle/link"), p, false); v.Action != NoGo {
		t.Fatalf("recent write under a link target missed: %s", v.Action)
	}
}

func TestOwnerRefMustBeOwnersAndNameThePath(t *testing.T) {
	item := func(from, body string) func(string) (string, error) {
		return func(ref string) (string, error) {
			if ref == "missing" {
				return "", errors.New("not found")
			}
			return "---\nfrom: \"" + from + "\"\n---\n" + body, nil
		}
	}
	if err := CheckOwnerRef(item("owner", "clean /h/.gradle/caches"), "r1", "/h/.gradle/caches"); err != nil {
		t.Fatalf("valid owner item refused: %v", err)
	}
	for name, show := range map[string]func(string) (string, error){
		"not from owner": item("claude-home", "clean /h/.gradle/caches"),
		"wrong path":     item("owner", "clean /h/other"),
	} {
		if err := CheckOwnerRef(show, "r1", "/h/.gradle/caches"); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if err := CheckOwnerRef(item("owner", ""), "missing", "/x"); err == nil {
		t.Error("missing item accepted")
	}
}

func TestOwnerRefNamesTheWholePath(t *testing.T) {
	show := func(body string) func(string) (string, error) {
		return func(string) (string, error) { return "from: \"owner\"\n" + body, nil }
	}
	for body, path := range map[string]string{
		"clean ~/x/old":               "~/x",
		"clean /h/.gradle/caches-2":   "/h/.gradle/caches",
		"clean /h/.gradle/caches.bak": "/h/.gradle/caches",
		"clean /h/.gradle/caches/sub": "/h/.gradle/caches",
		"clean /a/h/.gradle/caches":   "/h/.gradle/caches",
		"clean /h/.gradle/caches2":    "/h/.gradle/caches",
	} {
		if err := CheckOwnerRef(show(body), "r", path); err == nil {
			t.Errorf("%q wrongly authorizes %s", body, path)
		}
	}
	for _, body := range []string{"clean /h/.gradle/caches.", "(/h/.gradle/caches)", "/h/.gradle/caches\n"} {
		if err := CheckOwnerRef(show(body), "r", "/h/.gradle/caches"); err != nil {
			t.Errorf("%q refused: %v", body, err)
		}
	}
}

func TestRefusalBelowBeatsGrantAbove(t *testing.T) {
	s := authorized("~/foo")
	_, _ = s.Record("~/Foo/Keep", NoGo, "lane", "", "", false, now)
	if v := Weigh("/h/foo", s, fakeProbe(), false); v.Action != NoGo {
		t.Fatalf("kept folder inside a granted one: %s", v.Action)
	}
	// seen through a link, the resolved spelling is the one refused
	p := fakeProbe()
	p.Resolve = func(string) (string, error) { return "/h/foo", nil }
	if v := Weigh("/h/link", authorized("~/link"), p, false); v.Action != Go {
		t.Fatalf("control: no refusal here, got %s", v.Action)
	}
	s2 := authorized("~/link")
	_, _ = s2.Record("~/foo/keep", NoGo, "lane", "", "", false, now)
	if v := Weigh("/h/link", s2, p, false); v.Action != NoGo {
		t.Fatalf("refusal under the resolved path missed: %s", v.Action)
	}
}

func TestRecordedGoCannotReachGoCacheOrSirsi(t *testing.T) {
	for _, path := range []string{"/h/go/pkg/mod", "/h/go/pkg/mod/x", "/h/.sirsi/y"} {
		s := authorized(Normalize(path, "/h"))
		if v := Weigh(path, s, fakeProbe(), false); v.Action != NoGo {
			t.Errorf("%s judged %s", path, v.Action)
		}
	}
}

func TestOwnerRefCannotBeReusedAcrossPatterns(t *testing.T) {
	s := &Store{}
	if _, err := s.Record("~/a", Go, "owner", "", "ref-1", false, now); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Record("~/b", Go, "owner", "", "ref-1", false, now); err == nil {
		t.Fatal("one owner decision authorized two patterns")
	}
	if _, err := s.Record("~/a", Go, "owner", "", "ref-1", false, now); err != nil {
		t.Fatalf("same pattern, same ref refused: %v", err)
	}
}

func TestGitTrackedSeesUntrackedWork(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	root := t.TempDir()
	if err := exec.Command("git", "-C", root, "init", "-q").Run(); err != nil {
		t.Skip("git init failed")
	}
	f := filepath.Join(root, "wip.txt")
	if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !gitTracked(f) {
		t.Fatal("untracked, non-ignored file in a repository passed the git probe")
	}
}

func TestNativeFor(t *testing.T) {
	if n, ok := NativeFor("~/.npm/_cacache"); !ok || n.Command != "npm cache clean --force" {
		t.Fatalf("npm cache not recognized: %+v", n)
	}
	if _, ok := NativeFor("~/go/pkg/mod"); ok {
		t.Fatal("go module cache must have no cleaner")
	}
	if len(Natives()) == 0 {
		t.Fatal("no natives listed")
	}
}

func TestNormalize(t *testing.T) {
	if got := Normalize("/h/a/b", "/h"); got != "~/a/b" {
		t.Fatal(got)
	}
	if got := Normalize("/h", "/h"); got != "~" {
		t.Fatal(got)
	}
	if got := Normalize("/hx/a", "/h"); got != "/hx/a" {
		t.Fatal(got)
	}
}
