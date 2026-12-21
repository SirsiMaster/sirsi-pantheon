package verdict

import (
	"os"
	"path/filepath"
	"testing"
)

// These controls exercise the public recording and weighing paths, not an
// assumed decision authority. They fail against the pre-guard implementation.
func TestInterimUnverifiedGrantsRemainAdvisory(t *testing.T) {
	for _, actor := range []string{"owner", "OWNER", " Owner ", "lane"} {
		t.Run(actor, func(t *testing.T) {
			s := &Store{}
			for i := 0; i < 12; i++ {
				_, _ = s.Record("~/cache", Go, actor, "", "ref", false, now)
			}
			if got := Weigh("/h/cache", s, fakeProbe(), false); got.Action != Ask {
				t.Fatalf("unverified %q yielded %s: %s", actor, got.Action, got.Reason)
			}
			if actor == "owner" || actor == "OWNER" || actor == " Owner " {
				if len(s.Patterns) != 0 {
					t.Fatalf("purported owner grant recorded: %+v", s.Patterns)
				}
			}
		})
	}
}

func TestInterimLegacyMixedAndRefusals(t *testing.T) {
	path := filepath.Join(t.TempDir(), "authority.json")
	original := []byte(`{"patterns":[{"glob":"~/Cache","go_weight":30,"nogo_weight":1,"last_action":"go","last_by":"lane"},{"glob":"~/other","go_weight":10,"last_action":"go","last_by":"owner","owner_ref":"ref"}],"never":["~/never"]}`)
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	s, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		path string
		want Action
	}{{"/h/cache", NoGo}, {"/h/cache/child", NoGo}, {"/h/other", Ask}, {"/h/never", NoGo}} {
		if got := Weigh(tc.path, s, fakeProbe(), false); got.Action != tc.want {
			t.Errorf("%s: %s (%s), want %s", tc.path, got.Action, got.Reason, tc.want)
		}
	}
	after, err := os.ReadFile(path)
	if err != nil || string(after) != string(original) {
		t.Fatalf("read changed store: %v", err)
	}
}

func TestInterimNoGoCannotBeReversed(t *testing.T) {
	s := &Store{}
	if _, err := s.Record("~/x", NoGo, "lane", "", "", false, now); err != nil {
		t.Fatal(err)
	}
	for _, actor := range []string{"lane", "owner", "OWNER"} {
		_, _ = s.Record("~/x", Go, actor, "", "ref", false, now)
	}
	if got := Weigh("/h/x", s, fakeProbe(), false); got.Action != NoGo {
		t.Fatalf("refusal reversed: %+v", got)
	}
}

func TestInterimRefusalOverlapAndResolvedSpelling(t *testing.T) {
	for _, tc := range []struct {
		name, glob, candidate, real string
	}{
		{"case and ancestor", "~/Caches/Keep", "/h/caches/keep/child", "/h/caches/keep/child"},
		{"descendant", "~/caches/keep", "/h/caches", "/h/caches"},
		{"generalized", "~/runs/build-*", "/h/runs/build-20261220", "/h/runs/build-20261220"},
		{"resolved", "~/real/keep", "/h/link", "/h/real"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &Store{Patterns: []Pattern{{Glob: tc.glob, NoGoWeight: 1, LastAction: Go, GoWeight: 99}}}
			p := fakeProbe()
			p.Resolve = func(string) (string, error) { return tc.real, nil }
			if got := Weigh(tc.candidate, s, p, false); got.Action != NoGo {
				t.Fatalf("missed overlap: %+v", got)
			}
		})
	}
}

func TestInterimRejectedGrantDoesNotRewriteStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "authority.json")
	original := []byte(`{"patterns":[{"glob":"~/x","nogo_weight":1,"last_action":"nogo"}],"never":[]}`)
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	err := Mutate(path, func(s *Store) error { _, err := s.Record("~/x", Go, "owner", "", "ref", false, now); return err })
	if err == nil {
		t.Fatal("grant unexpectedly accepted")
	}
	after, err := os.ReadFile(path)
	if err != nil || string(after) != string(original) {
		t.Fatalf("rejected grant changed store: %v", err)
	}
}

func TestInterimNoGoMessageCannotAuthorizeOrReverse(t *testing.T) {
	show := func(string) (string, error) { return "from: owner\nno-go: keep /h/cache", nil }
	if err := CheckOwnerRef(show, "same-ref", "/h/cache"); err == nil {
		t.Fatal("a no-go message was accepted as owner authority")
	}
	s := &Store{}
	if _, err := s.Record("~/cache", NoGo, "owner", "", "same-ref", false, now); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, err := s.Record("~/cache", Go, "owner", "", "same-ref", false, now); err == nil {
			t.Fatal("no-go reference reused as go")
		}
	}
	if got := Weigh("/h/cache", s, fakeProbe(), false); got.Action != NoGo {
		t.Fatalf("refusal not preserved: %+v", got)
	}
	if s.Patterns[0].GoWeight != 0 || s.Patterns[0].NoGoWeight != OwnerWeight {
		t.Fatalf("reused reference changed weights: %+v", s.Patterns[0])
	}
}
