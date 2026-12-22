package router

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"
)

// expectedGateNames is THIS TEST'S copy of the gate order. Adding a gate means
// editing dispatchGatesOpen + dispatchGateOrder (admission.go) and then this
// list — never RunWakeLoop. A gate added inline in RunWakeLoop trips
// TestRunWakeLoopHasNoInlineGates; one added to dispatchGatesOpen but not
// registered trips the other checks here.
var expectedGateNames = []string{
	"fruitless-quarantine", "provider-quota", "no-dispatchable-consumer", "inbox-unreadable",
	"inbox-empty", "consumer-running", "exit-unscored", "backoff",
	"fabric-quarantine", "cpu-overload", "measurement-window", "attended-session",
	"answer-grant", "host-consumer-slots", "spawn-ceiling",
}

// expectedGateCalls are the gate helper functions dispatchGatesOpen must call,
// in order.
var expectedGateCalls = []string{
	"fabricDispatchQuarantined", "fabricDispatchOverloaded", "measurementWindowOpen",
	"attendedSessionOwnsInboxWith", "workerLacksAnswerGrant", "hostConsumerSlotsFull",
	"spawnCeilingReached",
}

// openGateEnv makes every environmental gate read "open" on a scratch host.
func openGateEnv(t *testing.T) (root string) {
	t.Helper()
	root = t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("MAAT_RAILS_LOCK", filepath.Join(t.TempDir(), "absent.lock"))
	t.Setenv("SIRSI_MAX_CONSUMERS", "50")
	// Restore what TestMain/other tests installed, not the package defaults.
	oldLoad, oldAttended, oldGrant := getLoadAvgFn(), getAttendedLiveFn(), getLaneGrantFn()
	t.Cleanup(func() { SetLoadAvgFn(oldLoad); setAttendedLiveFn(oldAttended); setLaneGrantFn(oldGrant) })
	SetLoadAvgFn(func() (float64, bool) { return 0, true })
	setAttendedLiveFn(func(string, string) bool { return false })
	setLaneGrantFn(func(string, string) bool { return true })
	return root
}

func baseGateInput(root string) dispatchGateInput {
	return dispatchGateInput{
		RouterRoot: root, AgentID: "gate-agent", ThreadID: "thr-x", Depth: 3,
		Consumer: &ResolvedConsumer{Argv: []string{"/bin/true"}}, Scored: true,
	}
}

func TestDispatchGatesOpen_AllOpenEvaluatesEveryGateInOrder(t *testing.T) {
	root := openGateEnv(t)
	d := dispatchGatesOpen(baseGateInput(root), &dispatchGateLatch{})
	if !d.Open {
		t.Fatalf("expected open, got gate=%q reason=%q", d.Gate, d.Reason)
	}
	if !reflect.DeepEqual(d.Evaluated, expectedGateNames) {
		t.Fatalf("evaluated gates drifted from the maintained list:\n got  %v\n want %v", d.Evaluated, expectedGateNames)
	}
	if !reflect.DeepEqual(dispatchGateOrder, expectedGateNames) {
		t.Fatalf("dispatchGateOrder drifted from the maintained list:\n got  %v\n want %v", dispatchGateOrder, expectedGateNames)
	}
}

func TestDispatchGatesOpen_EachGateClosesAndShortCircuits(t *testing.T) {
	past := time.Now().Add(-time.Hour)
	tests := []struct {
		name string
		gate string
		mod  func(t *testing.T, in *dispatchGateInput)
	}{
		{"fruitless", "fruitless-quarantine", func(_ *testing.T, in *dispatchGateInput) { in.Fruitless = wakeLoopFruitlessQuarantine }},
		{"quota", "provider-quota", func(_ *testing.T, in *dispatchGateInput) { in.QuotaBlocked = true }},
		{"nil consumer", "no-dispatchable-consumer", func(_ *testing.T, in *dispatchGateInput) { in.Consumer = nil }},
		{"resident", "no-dispatchable-consumer", func(_ *testing.T, in *dispatchGateInput) { in.Consumer = &ResolvedConsumer{Resident: true} }},
		{"inbox error", "inbox-unreadable", func(_ *testing.T, in *dispatchGateInput) { in.InboxErr = errors.New("boom") }},
		{"empty", "inbox-empty", func(_ *testing.T, in *dispatchGateInput) { in.Depth = 0 }},
		{"running", "consumer-running", func(_ *testing.T, in *dispatchGateInput) {
			in.Run = &consumerRun{done: make(chan struct{})}
		}},
		{"unscored", "exit-unscored", func(_ *testing.T, in *dispatchGateInput) {
			in.Run = &consumerRun{done: closedChan()}
			in.Scored = false
		}},
		{"backoff", "backoff", func(_ *testing.T, in *dispatchGateInput) { in.NextDispatchAllowed = time.Now().Add(time.Hour) }},
		{"attended", "attended-session", func(_ *testing.T, _ *dispatchGateInput) {
			setAttendedLiveFn(func(string, string) bool { return true })
		}},
		{"answer grant", "answer-grant", func(_ *testing.T, _ *dispatchGateInput) {
			setLaneGrantFn(func(string, string) bool { return false })
		}},
		{"overload", "cpu-overload", func(_ *testing.T, _ *dispatchGateInput) {
			SetLoadAvgFn(func() (float64, bool) { return 1e6, true })
		}},
		{"measurement window", "measurement-window", func(t *testing.T, _ *dispatchGateInput) {
			p := filepath.Join(t.TempDir(), "rails.lock")
			if err := os.WriteFile(p, []byte("bench"), 0o644); err != nil {
				t.Fatal(err)
			}
			t.Setenv("MAAT_RAILS_LOCK", p)
		}},
		{"ceiling", "spawn-ceiling", func(t *testing.T, in *dispatchGateInput) {
			for i := 0; i < wakeLoopMaxSpawnsPerHour; i++ {
				if err := recordDispatch(in.AgentID, time.Now()); err != nil {
					t.Fatal(err)
				}
			}
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			root := openGateEnv(t)
			in := baseGateInput(root)
			in.NextDispatchAllowed = past
			tc.mod(t, &in)
			d := dispatchGatesOpen(in, &dispatchGateLatch{})
			if d.Open || d.Gate != tc.gate || d.Reason == "" {
				t.Fatalf("want closed at %q with a reason, got open=%v gate=%q reason=%q", tc.gate, d.Open, d.Gate, d.Reason)
			}
			if last := d.Evaluated[len(d.Evaluated)-1]; last != tc.gate {
				t.Fatalf("gates after the closing one were evaluated: %v", d.Evaluated)
			}
		})
	}
}

func TestDispatchGatesOpen_CeilingLatchLogsOncePerEpisode(t *testing.T) {
	root := openGateEnv(t)
	in := baseGateInput(root)
	for i := 0; i < wakeLoopMaxSpawnsPerHour; i++ {
		_ = recordDispatch(in.AgentID, time.Now())
	}
	var latch dispatchGateLatch
	dispatchGatesOpen(in, &latch)
	if !latch.ceilingLogged {
		t.Fatal("latch not set on first ceiling hit")
	}
	if d := dispatchGatesOpen(in, &latch); d.Open || !latch.ceilingLogged {
		t.Fatal("latch must stay set while over the ceiling")
	}
	// Ceiling clears: open again and the latch re-arms.
	p := dispatchLedgerPath(in.AgentID)
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if d := dispatchGatesOpen(in, &latch); !d.Open || latch.ceilingLogged {
		t.Fatalf("want open with latch cleared, got open=%v latch=%v", d.Open, latch.ceilingLogged)
	}
}

func parseRouterFile(t *testing.T, name string) *ast.File {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func funcDecl(f *ast.File, name string) *ast.FuncDecl {
	for _, d := range f.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv == nil && fd.Name.Name == name {
			return fd
		}
	}
	return nil
}

// callNames returns the identifiers of plain function calls in n, source order.
func callNames(n ast.Node) []string {
	var out []string
	ast.Inspect(n, func(x ast.Node) bool {
		if c, ok := x.(*ast.CallExpr); ok {
			if id, ok := c.Fun.(*ast.Ident); ok {
				out = append(out, id.Name)
			}
		}
		return true
	})
	return out
}

// TestRunWakeLoopHasNoInlineGates fails if RunWakeLoop evaluates a gate itself
// instead of through dispatchGatesOpen.
func TestRunWakeLoopHasNoInlineGates(t *testing.T) {
	fd := funcDecl(parseRouterFile(t, "wake.go"), "runWakeController")
	if fd == nil {
		t.Fatal("RunWakeLoop not found")
	}
	calls := callNames(fd)
	found := false
	for _, c := range calls {
		if c == "dispatchGatesOpen" {
			found = true
		}
		for _, g := range expectedGateCalls {
			if c == g {
				t.Errorf("RunWakeLoop calls gate helper %s directly; add gates to dispatchGatesOpen only", c)
			}
		}
		if c == "recordDispatch" {
			t.Errorf("RunWakeLoop calls recordDispatch directly; use noteConsumerDispatched")
		}
	}
	if !found {
		t.Error("RunWakeLoop no longer calls dispatchGatesOpen")
	}
}

// TestDispatchGatesOpenCallsExactlyTheGateHelpers checks dispatchGatesOpen
// against the maintained call list, and that every function in the package
// that announces a held dispatch is one of them (catches a new gate helper
// that was written but never wired in).
func TestDispatchGatesOpenCallsExactlyTheGateHelpers(t *testing.T) {
	fd := funcDecl(parseRouterFile(t, "admission.go"), "dispatchGatesOpen")
	if fd == nil {
		t.Fatal("dispatchGatesOpen not found")
	}
	want := map[string]bool{}
	for _, g := range expectedGateCalls {
		want[g] = true
	}
	var got []string
	for _, c := range callNames(fd) {
		if want[c] {
			got = append(got, c)
		}
	}
	if !reflect.DeepEqual(got, expectedGateCalls) {
		t.Fatalf("dispatchGatesOpen gate-helper calls:\n got  %v\n want %v", got, expectedGateCalls)
	}

	files, _ := filepath.Glob("*.go")
	var announcers []string
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		f := parseRouterFile(t, name)
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil || fn.Name.Name == "RunWakeLoop" || fn.Name.Name == "dispatchGatesOpen" {
				continue
			}
			body := string(src[fn.Body.Pos()-1 : fn.Body.End()-1])
			if strings.Contains(body, "dispatch held —") || strings.Contains(body, "dispatch deferred —") {
				announcers = append(announcers, fn.Name.Name)
			}
		}
	}
	sort.Strings(announcers)
	for _, a := range announcers {
		if !want[a] {
			t.Errorf("%s logs a held dispatch but is not a gate helper in dispatchGatesOpen/expectedGateCalls", a)
		}
	}
}
