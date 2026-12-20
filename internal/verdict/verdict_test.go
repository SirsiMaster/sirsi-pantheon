package verdict

import (
	"errors"
	"os"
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
		NewestWrite: func(string, int) (time.Time, error) { return now.Add(-72 * time.Hour), nil },
		GitTracked:  func(string) bool { return false },
		InUse:       func(string) bool { return false },
		Running:     func(string) bool { return false },
	}
}

func authorized(glob string) *Store {
	s := &Store{}
	if _, err := s.Record(glob, Go, "owner", "gradle", true, now); err != nil {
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
		{"native cache ignores recent writes", "/h/.npm", authorized("~/.npm"),
			func(p *Probe) {
				p.NewestWrite = func(string, int) (time.Time, error) { return now, nil }
			}, false, Go},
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
		_, _ = s.Record("~/.gradle/caches", Go, "lane", "", true, now)
	}
	_, _ = s.Record("~/.gradle/caches", NoGo, "gradle-lane", "", true, now)
	if v := Weigh("/h/.gradle/caches", s, fakeProbe(), false); v.Action != NoGo {
		t.Fatalf("after a no-go got %s", v.Action)
	}
	_, _ = s.Record("~/.gradle/caches", Go, "owner", "", true, now)
	if v := Weigh("/h/.gradle/caches", s, fakeProbe(), false); v.Action != Go {
		t.Fatalf("owner reversal not honored: %s (%.2f)", v.Action, v.Confidence)
	}
}

func TestLaneLearnsSlowly(t *testing.T) {
	s := &Store{}
	for i := 1; i <= 8; i++ {
		_, _ = s.Record("~/build/out", Go, "fw-lane", "finalwishes", true, now)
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
	if _, err := s.Record("~/x", Ask, "owner", "", true, now); err == nil {
		t.Fatal("recorded an ask")
	}
	if _, err := s.Record("~/x", Go, "", "", true, now); err == nil {
		t.Fatal("recorded a verdict with no author")
	}
}

func TestGeneralize(t *testing.T) {
	cases := map[string]string{
		"~/Development/.worktrees/fw-loadtest-20261208": "~/Development/.worktrees/fw-loadtest-*",
		"~/e3run/run-a1b2c3d4e5f6a7b8":                  "~/e3run/run-*",
		"~/.gradle/caches":                              "~/.gradle/caches",
		"~/odd[name]":                                   `~/odd\[name\]`,
	}
	for in, want := range cases {
		if got := Generalize(in); got != want {
			t.Errorf("Generalize(%q) = %q, want %q", in, got, want)
		}
	}
	s := &Store{}
	_, _ = s.Record("~/wt/fw-loadtest-20261208", Go, "owner", "", false, now)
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
	_, _ = s.Record("~/.npm", Go, "owner", "npm", true, now)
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
}

func TestNativeFor(t *testing.T) {
	if n, ok := NativeFor("~/go/pkg/mod/cache"); !ok || n.Command != "go clean -modcache" {
		t.Fatalf("go modcache not recognized: %+v", n)
	}
	if _, ok := NativeFor("~/go/src"); ok {
		t.Fatal("source tree treated as a cache")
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
