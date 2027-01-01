package router

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/dispatch"
	"github.com/SirsiMaster/sirsi-pantheon/internal/liveness"
)

// Fixtures never read the host's Apollo.app install; the stand-down test opts in.
func init() { apolloProvidesFn = func(string) (bool, error) { return false, nil } }

// TestGemmaLiveness_ApolloProvidedStandsDown: with Apollo.app installed the
// duty neither probes nor serves, even for a down broker with strikes pending.
func TestGemmaLiveness_ApolloProvidedStandsDown(t *testing.T) {
	calls := installGemmaFakes(t, liveness.GemmaDown)
	probes := 0
	setGemmaProbeFn(func(string) (liveness.GemmaStatus, string) { probes++; return liveness.GemmaDown, "fixture" })
	setApolloProvidesFn(func(string) (bool, error) { return true, nil })
	t.Cleanup(func() { setApolloProvidesFn(func(string) (bool, error) { return false, nil }) })
	gemmaWedgeStrikes = 1
	if err := RunGemmaLivenessDuty("", ""); err != nil || probes != 0 || len(*calls) != 0 || gemmaWedgeStrikes != 0 {
		t.Fatalf("probes=%d serve=%v strikes=%d err=%v", probes, *calls, gemmaWedgeStrikes, err)
	}
}

func TestGemmaLiveness_ApolloCheckFailureDoesNotRestore(t *testing.T) {
	calls := installGemmaFakes(t, liveness.GemmaDown)
	probes := 0
	setGemmaProbeFn(func(string) (liveness.GemmaStatus, string) { probes++; return liveness.GemmaDown, "fixture" })
	want := errors.New("invalid installed marker")
	setApolloProvidesFn(func(string) (bool, error) { return false, want })
	t.Cleanup(func() { setApolloProvidesFn(func(string) (bool, error) { return false, nil }) })
	gemmaWedgeStrikes = 1
	if err := RunGemmaLivenessDuty("", ""); !errors.Is(err, want) || probes != 0 || len(*calls) != 0 || gemmaWedgeStrikes != 0 {
		t.Fatalf("probes=%d serve=%v strikes=%d err=%v", probes, *calls, gemmaWedgeStrikes, err)
	}
}

func writeGemmaRouteRegistry(t *testing.T, root string) {
	t.Helper()
	body := `{"agents":{"horus":{"id":"horus","type":"service","repo":"/tmp","workstream":"pantheon","wake":{"mechanism":"none"}},"owner":{"id":"owner","type":"human","repo":"/tmp","workstream":"portfolio","wake":{"mechanism":"owner-surface"}}}}`
	if err := os.WriteFile(filepath.Join(root, "agents.json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// zeroRestoreWait stubs the post-restore sleep to nothing so tests don't block.
func zeroRestoreWait(t *testing.T) {
	t.Helper()
	isolateGemmaDisabledProbe(t)
	old := getRestoreWait()
	setRestoreWaitFn(func() {})
	t.Cleanup(func() { setRestoreWaitFn(old) })
}

// Never read the host's launchd overrides from a liveness fixture.
func isolateGemmaDisabledProbe(t *testing.T) {
	t.Helper()
	old := getGemmaDisabledLabelsFn()
	setGemmaDisabledLabelsFn(emptyDisabledLabels)
	t.Cleanup(func() { setGemmaDisabledLabelsFn(old) })
}

func TestGemmaLiveness_DisabledOrUnknownIntentSkipsProbeAndServe(t *testing.T) {
	probeErr := errors.New("disabled state unavailable")
	for _, tc := range []struct {
		name    string
		probe   func() (map[string]bool, error)
		wantErr bool
	}{
		{"disabled", func() (map[string]bool, error) { return map[string]bool{"ai.sirsi.gemma-broker": true}, nil }, false},
		{"probe error", func() (map[string]bool, error) { return nil, probeErr }, true},
		{"unknown map", func() (map[string]bool, error) { return nil, nil }, true},
		{"missing probe", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := installGemmaFakes(t, liveness.GemmaDown)
			setGemmaDisabledLabelsFn(tc.probe)
			probes := 0
			setGemmaProbeFn(func(string) (liveness.GemmaStatus, string) { probes++; return liveness.GemmaDown, "fixture" })
			gemmaWedgeStrikes = gemmaWedgeThreshold
			err := RunGemmaLivenessDuty("", "")
			if (err != nil) != tc.wantErr || probes != 0 || len(*calls) != 0 || gemmaWedgeStrikes != 0 {
				t.Fatalf("probes=%d serve=%v strikes=%d err=%v", probes, *calls, gemmaWedgeStrikes, err)
			}
			if tc.name == "probe error" && !errors.Is(err, probeErr) {
				t.Fatalf("lost probe error: %v", err)
			}
		})
	}
}

// installGemmaFakes swaps the probe + serve seams and returns a pointer to the
// recorded serve calls ("start" or "restart"). The probe always returns status
// for every invocation (initial + post-restore); use routerRoot="" so the route
// path is a no-op for tests that don't need an on-disk items dir.
func installGemmaFakes(t *testing.T, status liveness.GemmaStatus) *[]string {
	t.Helper()
	zeroRestoreWait(t)
	oldProbe := getGemmaProbeFn()
	oldServe := getGemmaServeFn()
	oldQuarantined := getIsQuarantinedFn()
	var calls []string
	setGemmaProbeFn(func(string) (liveness.GemmaStatus, string) { return status, "test" })
	setGemmaServeFn(func(restart bool) error {
		if restart {
			calls = append(calls, "restart")
		} else {
			calls = append(calls, "start")
		}
		return nil
	})
	// Force NOT-quarantined regardless of the real filesystem. Without this,
	// a genuinely quarantined dev machine (the marker is a real file at
	// ~/.sirsi/gemma-quarantine, checked via os.UserHomeDir()) makes every
	// caller of this helper fail, because home is never injected here.
	setIsQuarantinedFn(func(string) bool { return false })
	gemmaWedgeStrikes = 0
	t.Cleanup(func() {
		setGemmaProbeFn(oldProbe)
		setGemmaServeFn(oldServe)
		setIsQuarantinedFn(oldQuarantined)
		gemmaWedgeStrikes = 0
	})
	return &calls
}

// TestGemmaLiveness_HealthyDoesNothing: a healthy broker is never touched.
func TestGemmaLiveness_HealthyDoesNothing(t *testing.T) {
	calls := installGemmaFakes(t, liveness.GemmaHealthy)
	if err := RunGemmaLivenessDuty("", ""); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 0 {
		t.Errorf("healthy broker triggered serve calls %v, want none", *calls)
	}
}

// TestGemmaLiveness_DownStartsImmediately: a down broker is started at once (no
// process to protect — the common post-crash gap).
func TestGemmaLiveness_DownStartsImmediately(t *testing.T) {
	calls := installGemmaFakes(t, liveness.GemmaDown)
	if err := RunGemmaLivenessDuty("", ""); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 1 || (*calls)[0] != "start" {
		t.Errorf("down broker → calls %v, want [start]", *calls)
	}
}

// TestGemmaLiveness_WedgedRestartsOnlyAfterConfirmation is the anti-thrash
// guard: a wedged broker is NOT restarted on the first observation (could be a
// transient), only after the strike threshold — and the restart is graceful.
func TestGemmaLiveness_WedgedRestartsOnlyAfterConfirmation(t *testing.T) {
	calls := installGemmaFakes(t, liveness.GemmaWedged)

	// First tick: one strike, no action.
	if err := RunGemmaLivenessDuty("", ""); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 0 {
		t.Fatalf("first wedged tick restarted the broker (%v) — must wait for confirmation", *calls)
	}
	// Second tick: threshold reached → graceful restart.
	// routerRoot="" so the post-restore route path is a no-op.
	if err := RunGemmaLivenessDuty("", ""); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 1 || (*calls)[0] != "restart" {
		t.Errorf("confirmed wedge → calls %v, want [restart] (graceful stop+start, never SIGKILL)", *calls)
	}
}

// TestGemmaLiveness_TransientWedgeResets: a wedge that recovers before the
// threshold never triggers a restart (the strike counter resets on healthy).
func TestGemmaLiveness_TransientWedgeResets(t *testing.T) {
	zeroRestoreWait(t)
	oldProbe := getGemmaProbeFn()
	oldServe := getGemmaServeFn()
	var calls []string
	state := liveness.GemmaWedged
	setGemmaProbeFn(func(string) (liveness.GemmaStatus, string) { return state, "test" })
	setGemmaServeFn(func(restart bool) error { calls = append(calls, "call"); return nil })
	gemmaWedgeStrikes = 0
	t.Cleanup(func() { setGemmaProbeFn(oldProbe); setGemmaServeFn(oldServe); gemmaWedgeStrikes = 0 })

	_ = RunGemmaLivenessDuty("", "") // strike 1
	state = liveness.GemmaHealthy
	_ = RunGemmaLivenessDuty("", "") // recovered → reset
	state = liveness.GemmaWedged
	_ = RunGemmaLivenessDuty("", "") // strike 1 again, not 2

	if len(calls) != 0 {
		t.Errorf("a transient wedge that recovered triggered %v, want no restart", calls)
	}
}

// TestGemmaLiveness_RestoreFailRoutesToUser: when serve itself errors (e.g. RAM
// won't fit), the duty routes ONE non-duplicate item to `user` via the dispatch
// facade (store + file, not file-only).
func TestGemmaLiveness_RestoreFailRoutesToUser(t *testing.T) {
	zeroRestoreWait(t)
	root := t.TempDir()
	writeGemmaRouteRegistry(t, root)
	// Isolate from the live store so test sends never reach the user's DB.
	t.Setenv("SIRSI_ROUTER_DB", filepath.Join(t.TempDir(), "router.db"))

	oldProbe := getGemmaProbeFn()
	oldServe := getGemmaServeFn()
	oldQuarantined := getIsQuarantinedFn()
	t.Cleanup(func() {
		setGemmaProbeFn(oldProbe)
		setGemmaServeFn(oldServe)
		setIsQuarantinedFn(oldQuarantined)
		gemmaWedgeStrikes = 0
	})
	setIsQuarantinedFn(func(string) bool { return false })
	setGemmaProbeFn(func(string) (liveness.GemmaStatus, string) { return liveness.GemmaDown, "no port" })
	setGemmaServeFn(func(bool) error { return errors.New("RAM won't fit — 14 GB model > 8 GB free") })
	gemmaWedgeStrikes = 0

	err := RunGemmaLivenessDuty(root, "")
	if err == nil {
		t.Fatal("expected error from failed serve, got nil")
	}

	// Verify a restore-fail item landed in the store (dispatch facade reads store).
	f, openErr := dispatch.OpenRoot(root)
	if openErr != nil {
		t.Fatalf("open dispatch: %v", openErr)
	}
	defer func() { _ = f.Close() }()

	items, listErr := f.Inbox("owner")
	if listErr != nil {
		t.Fatalf("read user inbox: %v", listErr)
	}
	if len(items) == 0 {
		t.Error("no router item written after restore failure; expected one item in user inbox")
	}
	found := false
	for _, it := range items {
		if it.Title == restoreFailTitle {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("restore-fail item not found in user inbox; got %d items", len(items))
	}

	// Second call: item already exists — must not duplicate.
	_ = RunGemmaLivenessDuty(root, "")
	items2, _ := f.Inbox("owner")
	if len(items2) != len(items) {
		t.Errorf("second call wrote a duplicate item (got %d items, want %d)", len(items2), len(items))
	}
}

// TestGemmaLiveness_WeightsAbsentSkipsRestartRoutesToOwner: when the probe detail
// contains WeightsAbsentSentinel, the duty must NOT restart the broker (a restart
// cannot fix a missing HF cache) and must route ONE non-duplicate item to owner.
func TestGemmaLiveness_WeightsAbsentSkipsRestartRoutesToOwner(t *testing.T) {
	zeroRestoreWait(t)
	root := t.TempDir()
	writeGemmaRouteRegistry(t, root)
	t.Setenv("SIRSI_ROUTER_DB", filepath.Join(t.TempDir(), "router.db"))

	oldProbe := getGemmaProbeFn()
	oldServe := getGemmaServeFn()
	var serveCalls []string
	// Detail contains the exact sentinel that comes out of ProbeGemmaState.
	weightsDetail := "broker RSS 90 MB is below the 1024 MB weight floor — " + liveness.WeightsAbsentSentinel + "; a restart will not fix this"
	setGemmaProbeFn(func(string) (liveness.GemmaStatus, string) {
		return liveness.GemmaWedged, weightsDetail
	})
	setGemmaServeFn(func(bool) error { serveCalls = append(serveCalls, "serve"); return nil })
	oldQuarantined := getIsQuarantinedFn()
	setIsQuarantinedFn(func(string) bool { return false })
	gemmaWedgeStrikes = 0
	t.Cleanup(func() {
		setGemmaProbeFn(oldProbe)
		setGemmaServeFn(oldServe)
		setIsQuarantinedFn(oldQuarantined)
		gemmaWedgeStrikes = 0
	})

	// First call: must NOT start/restart (skip futile restart), must route.
	if err := RunGemmaLivenessDuty(root, ""); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(serveCalls) != 0 {
		t.Errorf("weights-absent wedge triggered serve calls %v, want none (restart cannot fix missing HF cache)", serveCalls)
	}
	if gemmaWedgeStrikes != 0 {
		t.Errorf("gemmaWedgeStrikes=%d after weights-absent; want 0 (reset, not accumulated)", gemmaWedgeStrikes)
	}

	f, err := dispatch.OpenRoot(root)
	if err != nil {
		t.Fatalf("open dispatch: %v", err)
	}
	defer func() { _ = f.Close() }()

	items, err := f.Inbox("owner")
	if err != nil {
		t.Fatalf("read owner inbox: %v", err)
	}
	var found bool
	for _, it := range items {
		if it.Title == weightsAbsentTitle {
			found = true
		}
	}
	if !found {
		t.Errorf("weights-absent item not in owner inbox; got %d items", len(items))
	}

	// Second call: dedup — must not create a second item.
	_ = RunGemmaLivenessDuty(root, "")
	items2, _ := f.Inbox("owner")
	if len(items2) != len(items) {
		t.Errorf("second call duplicated the weights-absent item (got %d, want %d)", len(items2), len(items))
	}
}

// TestGemmaLiveness_PostRestoreStillWedgedRoutesToUser: serve succeeds but the
// broker is still wedged after the restart — route to user via dispatch, no error.
func TestGemmaLiveness_PostRestoreStillWedgedRoutesToUser(t *testing.T) {
	zeroRestoreWait(t)
	root := t.TempDir()
	writeGemmaRouteRegistry(t, root)
	// Isolate from the live store so test sends never reach the user's DB.
	t.Setenv("SIRSI_ROUTER_DB", filepath.Join(t.TempDir(), "router.db"))

	oldProbe := getGemmaProbeFn()
	oldServe := getGemmaServeFn()
	oldQuarantined := getIsQuarantinedFn()
	t.Cleanup(func() {
		setGemmaProbeFn(oldProbe)
		setGemmaServeFn(oldServe)
		setIsQuarantinedFn(oldQuarantined)
		gemmaWedgeStrikes = 0
	})
	setIsQuarantinedFn(func(string) bool { return false })

	var calls []string
	// Probe always returns wedged (so post-restore re-probe also returns wedged).
	setGemmaProbeFn(func(string) (liveness.GemmaStatus, string) { return liveness.GemmaWedged, "still wedged" })
	setGemmaServeFn(func(restart bool) error {
		if restart {
			calls = append(calls, "restart")
		} else {
			calls = append(calls, "start")
		}
		return nil
	})
	gemmaWedgeStrikes = 0

	// Strike 1 (no restart yet).
	_ = RunGemmaLivenessDuty(root, "")
	// Strike 2 → restart → post-probe still wedged → route to user.
	err := RunGemmaLivenessDuty(root, "")
	if err != nil {
		t.Fatalf("post-restore still-wedged path should not error, got %v", err)
	}
	if len(calls) != 1 || calls[0] != "restart" {
		t.Errorf("serve calls %v, want [restart]", calls)
	}

	// A restore-fail item must exist in the store (dispatch facade reads store).
	f, openErr := dispatch.OpenRoot(root)
	if openErr != nil {
		t.Fatalf("open dispatch: %v", openErr)
	}
	defer func() { _ = f.Close() }()

	items, _ := f.Inbox("owner")
	found := false
	for _, it := range items {
		if it.Title == restoreFailTitle {
			found = true
			break
		}
	}
	if !found {
		t.Error("post-restore wedge did not route an item to the owner via dispatch")
	}
}

// A healthy broker retires Horus's own notices about this machine only; another
// machine's notice and anything someone else wrote stay open.
func TestGemmaLiveness_HealthyRetiresOwnNotices(t *testing.T) {
	root := t.TempDir()
	writeGemmaRouteRegistry(t, root)
	t.Setenv("SIRSI_ROUTER_DB", filepath.Join(t.TempDir(), "router.db"))
	f, err := dispatch.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	send := func(from, title, body string) {
		t.Helper()
		if _, err := f.Store().Send(from, "owner", title, "decision", body); err != nil {
			t.Fatal(err)
		}
	}
	send("horus", restoreFailTitle, "cleared"+gemmaHostLine())
	send("horus", weightsAbsentTitle, "other machine\n\nHost: elsewhere")
	send("claude-pantheon", restoreFailTitle, "a person wrote this"+gemmaHostLine())
	send("horus", "Decide something", "not a gemma notice"+gemmaHostLine())

	open := func() int {
		t.Helper()
		items, err := f.Inbox("owner")
		if err != nil {
			t.Fatal(err)
		}
		return len(items)
	}
	installGemmaFakes(t, liveness.GemmaBusy)
	if err := RunGemmaLivenessDuty(root, ""); err != nil || open() != 4 {
		t.Fatalf("busy must retire nothing: err=%v open=%d", err, open())
	}
	installGemmaFakes(t, liveness.GemmaHealthy)
	if err := RunGemmaLivenessDuty(root, ""); err != nil || open() != 3 {
		t.Fatalf("healthy must retire exactly its own notice: err=%v open=%d", err, open())
	}
}
