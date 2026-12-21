package verdict

// This is a fixture-only model, not a parser, an authority source, or an
// implementation of an approved contract. See the accompanying proposal.
import "testing"

type proposedDecision struct {
	id, path      string
	action        Action
	generalize    bool
	sequence      int
	authenticated bool // supplied by a hypothetical trusted decision service
}

type proposedState struct {
	used    map[string]proposedDecision
	latest  map[string]proposedDecision
	weights map[string]int
}

func (s *proposedState) apply(d proposedDecision, path string, action Action, generalize bool) bool {
	if !d.authenticated || d.id == "" || d.sequence <= 0 || d.path != path || d.action != action || d.generalize != generalize || (action != Go && action != NoGo) {
		return false
	}
	if old, ok := s.used[d.id]; ok {
		return old == d // exact retry: no new vote or reversal
	}
	if old, ok := s.latest[path]; ok && d.sequence <= old.sequence {
		return false
	}
	s.used[d.id] = d
	s.latest[path] = d
	s.weights[path] += OwnerWeight
	return true
}

func TestProposedOwnerDecisionContract(t *testing.T) {
	newState := func() *proposedState {
		return &proposedState{map[string]proposedDecision{}, map[string]proposedDecision{}, map[string]int{}}
	}
	base := proposedDecision{"owner-1", "~/cache-20261220", Go, false, 1, true}
	for _, tc := range []struct {
		name        string
		d           proposedDecision
		path        string
		action      Action
		generalized bool
		want        bool
	}{
		{"explicit go", base, base.path, Go, false, true},
		{"wrong action", base, base.path, NoGo, false, false},
		{"wrong path", base, "~/other", Go, false, false},
		{"no implicit generalization", base, base.path, Go, true, false},
		{"unauthenticated", proposedDecision{"owner-1", base.path, Go, false, 1, false}, base.path, Go, false, false},
		{"explicit generalized refusal", proposedDecision{"owner-2", base.path, NoGo, true, 2, true}, base.path, NoGo, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := newState().apply(tc.d, tc.path, tc.action, tc.generalized); got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
	s := newState()
	first := s.apply(base, base.path, Go, false)
	retry := s.apply(base, base.path, Go, false)
	if !first || !retry || s.weights[base.path] != OwnerWeight {
		t.Fatal("retry added weight")
	}
	no := proposedDecision{"owner-2", base.path, NoGo, false, 2, true}
	if !s.apply(no, no.path, NoGo, false) {
		t.Fatal("explicit refusal failed")
	}
	if !s.apply(base, base.path, Go, false) || s.latest[base.path] != no {
		t.Fatal("replayed go reversed refusal")
	}
	conflict := no
	conflict.action = Go
	if s.apply(conflict, conflict.path, Go, false) || s.latest[base.path] != no {
		t.Fatal("reused reference reversed refusal")
	}
	stale := proposedDecision{"owner-3", base.path, Go, false, 1, true}
	if s.apply(stale, stale.path, Go, false) {
		t.Fatal("stale distinct decision accepted")
	}
	newGo := proposedDecision{"owner-4", base.path, Go, false, 3, true}
	if !s.apply(newGo, newGo.path, Go, false) || s.latest[base.path] != newGo {
		t.Fatal("new explicit reversal refused")
	}
}

func TestExistingOwnerReferenceIsNotActionBound(t *testing.T) {
	show := func(string) (string, error) { return "---\nfrom: \"owner\"\n---\nDo not clean /h/cache.", nil }
	if err := CheckOwnerRef(show, "fixture-refusal", "/h/cache"); err != nil {
		t.Fatalf("expected existing defect, got %v", err)
	}
	s := &Store{}
	if _, err := s.Record("~/cache", Go, "owner", "", "fixture-refusal", false, now); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Record("~/cache", Go, "owner", "", "fixture-refusal", false, now); err != nil {
		t.Fatal(err)
	}
	if s.Patterns[0].GoWeight != 2*OwnerWeight {
		t.Fatal("expected existing duplicate-weight defect")
	}
	s = &Store{}
	if _, err := s.Record("~/cache", NoGo, "owner", "", "fixture-refusal", false, now); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Record("~/cache", Go, "owner", "", "fixture-refusal", false, now); err != nil {
		t.Fatal(err)
	}
	if s.Patterns[0].OwnerNoGo {
		t.Fatal("expected existing reversal defect")
	}
}
