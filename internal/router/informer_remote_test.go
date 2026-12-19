//go:build unix

package router

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

// ADR-065 rs-37 part B PR 4: a lane served over a RemoteStore dispatches only on a FRESH service attestation of
// enforced + match. Every other state holds new dispatch, on every path that reaches it.

var (
	attMatch       = &routerstore.LanePinAttestation{Enforced: true, Verdict: "match"}
	errUnreachable = errors.New("service unreachable")
)

func remoteLane(t *testing.T) (*informerLane, string, string) {
	t.Helper()
	root := informerEnv(t)
	home := scratchHome(t)
	rc, logPath := loggingConsumer(t)
	writeItem(t, root, "20261219-000001-r", "owner", "remote-agent", "open", "open", time.Now().UTC(), time.Time{})
	l := newInformerLane(root, "remote-agent", rc)
	l.auth = newLaneAuth("remote-agent")
	return l, logPath, home
}

func TestInformerRemoteDispatchNeedsEnforcedMatch(t *testing.T) {
	cases := []struct {
		name    string
		observe bool
		att     *routerstore.LanePinAttestation
		err     error
		want    int
	}{
		{"enforced + match dispatches", true, attMatch, nil, 1},
		{"never attested", false, nil, nil, 0},
		{"old service: no attestation on the response", true, nil, nil, 0},
		{"enforcement off", true, &routerstore.LanePinAttestation{Enforced: false, Verdict: "match"}, nil, 0},
		{"unpinned", true, &routerstore.LanePinAttestation{Enforced: true, Verdict: "unpinned"}, nil, 0},
		{"no machine id", true, &routerstore.LanePinAttestation{Enforced: true, Verdict: "no-machine-id"}, nil, 0},
		{"mismatch verdict", true, &routerstore.LanePinAttestation{Enforced: true, Verdict: "mismatch"}, nil, 0},
		{"empty verdict", true, &routerstore.LanePinAttestation{Enforced: true}, nil, 0},
		{"403 mismatch refusal", true, nil, fmt.Errorf("wrapped: %w", routerstore.ErrLanePinMismatch), 0},
		{"Wait error", true, nil, errUnreachable, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			l, logPath, home := remoteLane(t)
			if c.observe {
				l.auth.observe(c.att, c.err)
			}
			l.pass(time.Now())
			if got := spawnCount(logPath, c.want); got != c.want {
				t.Fatalf("spawns = %d, want %d", got, c.want)
			}
			held := readInformerStatus(home)["remote-agent"].DispatchHeld
			if (c.want == 0) != (held != "") {
				t.Fatalf("status DispatchHeld = %q with %d spawns: the hold must be visible to doctor exactly when dispatch is held", held, c.want)
			}
		})
	}
}

func TestInformerRemoteStaleAttestationHolds(t *testing.T) {
	l, logPath, _ := remoteLane(t)
	l.auth.observe(attMatch, nil)
	l.auth.mu.Lock()
	l.auth.okAt = time.Now().Add(-informerAttestFresh - time.Second)
	l.auth.mu.Unlock()
	l.pass(time.Now())
	if got := spawnCount(logPath, 0); got != 0 {
		t.Fatalf("a stale attestation dispatched %d consumers", got)
	}
}

// serveWithBackstop runs the lane's real serve loop (no store events) with the given backstop; the returned stop
// ends it and restores the backstop only after the loop has exited (the var is read by that goroutine).
func serveWithBackstop(l *informerLane, backstop time.Duration) (stop func()) {
	old := informerBackstop
	informerBackstop = backstop
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { l.serve(ctx, make(chan struct{})); close(done) }()
	return func() { cancel(); <-done; informerBackstop = old }
}

// The start-up pass and the backstop timer reach pass() with no store event; they must be held too.
func TestInformerRemoteBackstopPassesAreHeld(t *testing.T) {
	l, logPath, _ := remoteLane(t)
	l.auth.observe(&routerstore.LanePinAttestation{Enforced: false, Verdict: "match"}, nil)
	defer serveWithBackstop(l, 40*time.Millisecond)()
	time.Sleep(400 * time.Millisecond) // the start-up pass plus ~10 backstop ticks
	if n := len(spawnPIDs(logPath)); n != 0 {
		t.Fatalf("%d spawns on the start-up/backstop path while held", n)
	}
}

// The moment authority is gained the waiting backlog is served, without waiting for the next backstop.
func TestInformerRemoteGainingAuthorityServesTheBacklogAtOnce(t *testing.T) {
	l, logPath, _ := remoteLane(t)
	l.auth.observe(&routerstore.LanePinAttestation{Enforced: false, Verdict: "match"}, nil)
	defer serveWithBackstop(l, time.Hour)() // the only thing that can wake it is the authority kick
	time.Sleep(200 * time.Millisecond)      // start-up pass: held
	l.auth.observe(attMatch, nil)
	if got := spawnCount(logPath, 1); got != 1 {
		t.Fatalf("spawns after authority was gained = %d, want 1", got)
	}
}

// Losing attestation stops NEW dispatch and never touches the running consumer.
func TestInformerRemoteLossLeavesRunningConsumerAlone(t *testing.T) {
	l, logPath, home := remoteLane(t)
	l.auth.observe(attMatch, nil)
	l.pass(time.Now())
	if got := spawnCount(logPath, 1); got != 1 {
		t.Fatalf("authorized dispatch spawned %d, want 1", got)
	}
	pid := spawnPIDs(logPath)[0]

	l.auth.observe(nil, routerstore.ErrLanePinMismatch) // the pin moved to another Mac
	writeItem(t, l.routerRoot, "20261219-000002-r", "owner", "remote-agent", "more", "open", time.Now().UTC(), time.Time{})
	l.pass(time.Now().Add(time.Minute))
	if got := spawnCount(logPath, 1); got != 1 {
		t.Fatalf("spawns after losing attestation = %d, want still 1", got)
	}
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatalf("running consumer %d was disturbed by losing attestation: %v", pid, err)
	}
	if readInformerStatus(home)["remote-agent"].DispatchHeld == "" {
		t.Fatal("the loss is not visible in the informer status file")
	}
	// and authority regained clears the record
	l.auth.observe(attMatch, nil)
	if got := readInformerStatus(home)["remote-agent"].DispatchHeld; got != "" {
		t.Fatalf("hold not cleared on regain: %q", got)
	}
}

// The doctor shows a held lane.
func TestInformerFindingsReportsDispatchHeld(t *testing.T) {
	scratchHome(t)
	setInformerDispatchHeld("remote-agent", "lane-pin enforcement is off on the service")
	reg := registryOf(informerCfg("remote-agent", &DeliveryConfig{Informer: true}))
	found := false
	for _, f := range InformerFindings(reg) {
		found = found || strings.Contains(f, "lane remote-agent HELD")
	}
	if !found {
		t.Fatalf("no HELD finding: %v", InformerFindings(reg))
	}
}

// End to end against a real service: attested over the wire, the informer dispatches and marks the delivery on
// the SERVICE ledger (markDeliveryAttempted resolves the same remote store, never a local fallback). Any other pin
// state on the same service dispatches nothing.
func TestInformerOverRealServiceDispatchesOnlyWhenPinned(t *testing.T) {
	for _, c := range []struct {
		name string
		pin  string // lane pinned machine; "" = unpinned
		want int
	}{
		{"pinned to this machine", "mach-a", 1},
		{"pinned to another machine", "mach-b", 0},
		{"unpinned", "", 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := informerEnv(t)
			scratchHome(t)
			host, _ := os.Hostname()
			backend, err := routerstore.OpenPath(filepath.Join(t.TempDir(), "svc.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer backend.Close()
			if c.pin != "" {
				if _, err := backend.SetLanePin("remote-agent", c.pin, "ra", ""); err != nil {
					t.Fatal(err)
				}
			}
			token, _, err := backend.MintHostToken(host, "")
			if err != nil {
				t.Fatal(err)
			}
			if err := backend.AdoptTokenMachineID(host, "mach-a"); err != nil {
				t.Fatal(err)
			}
			id, err := backend.Send("owner", "remote-agent", "t", "review", "do it")
			if err != nil {
				t.Fatal(err)
			}
			h, err := routerstore.Handler(backend, routerstore.ServerOptions{Token: "boot", MaxWait: 2 * time.Second, LanePinEnforce: true})
			if err != nil {
				t.Fatal(err)
			}
			srv := httptest.NewServer(h)
			defer srv.Close()
			t.Setenv("SIRSI_ROUTER_URL", srv.URL)
			t.Setenv("SIRSI_ROUTER_TOKEN", token)
			t.Setenv("SIRSI_ROUTER_STORE_WAKE", "1")
			t.Setenv("SIRSI_ROUTER_DB", "")
			t.Setenv("SIRSI_AGENT_ID", "informer-test")
			t.Setenv("SIRSI_THREAD_ID", "")

			rs, err := routerstore.Resolve()
			if err != nil {
				t.Fatal(err)
			}
			defer rs.Close()
			rrs, ok := rs.(*routerstore.RemoteStore)
			if !ok {
				t.Fatalf("resolved %T, want the remote store", rs)
			}
			rc, logPath := loggingConsumer(t)
			cfg := AgentConfig{ID: "remote-agent", Type: "codex", Repo: "fixture", Workstream: "fixture", Wake: WakeConfig{Mechanism: "cli-spawn"}, Delivery: &DeliveryConfig{Informer: true},
				Consumer: ConsumerConfig{Command: []string{rc.Argv[0], "remote-agent"}}}
			if err := SaveRegistry(root, registryOf(cfg)); err != nil { // the facade validates the agent against it
				t.Fatal(err)
			}
			subscribe, authFor := remoteInformerWiring(rrs)
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan error, 1)
			go func() { done <- serveInformer(ctx, root, registryOf(cfg), subscribe, authFor) }()
			defer func() { cancel(); <-done }()

			if c.want == 1 {
				deadline := time.Now().Add(10 * time.Second)
				for len(spawnPIDs(logPath)) < 1 && time.Now().Before(deadline) {
					time.Sleep(50 * time.Millisecond)
				}
			} else {
				time.Sleep(2500 * time.Millisecond) // two-plus Wait round trips: attested, and held
			}
			if got := spawnCount(logPath, c.want); got != c.want {
				oi, oerr := OpenItems(root, "remote-agent")
				tl, terr := informerTaskLoadFn(root, "remote-agent")
				t.Fatalf("spawns = %d, want %d (OpenItems %d %v; task load %+v %v; held %q)", got, c.want, len(oi), oerr, tl, terr, readInformerStatus(scratchHome(t))["remote-agent"].DispatchHeld)
			}
			items, err := backend.Inbox("remote-agent")
			if err != nil || len(items) != 1 || items[0].ID != id {
				t.Fatalf("service inbox: %v %v", items, err)
			}
			marked := items[0].WakeStatus == WakeStatusAttempted && items[0].WakeAdapter == "informer"
			if marked != (c.want == 1) {
				t.Fatalf("delivery marker on the service ledger = %v (status %q adapter %q), want %v", marked, items[0].WakeStatus, items[0].WakeAdapter, c.want == 1)
			}
		})
	}
}
