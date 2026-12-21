package router

import (
	"bytes"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeMarker(t *testing.T, root, agent string, pid int) {
	t.Helper()
	if err := os.WriteFile(consumerPIDFilePath(root, agent), []byte(fmt.Sprintf("%d\n", pid)), 0o644); err != nil {
		t.Fatal(err)
	}
}

// With the cap reached by OTHER lanes' live consumers, a lane is held; below the
// cap, or when the only live consumer is its own, it is not (both directions).
func TestConsumerSlotsCapHostConcurrency(t *testing.T) {
	root := t.TempDir()
	t.Setenv("SIRSI_MAX_CONSUMERS", "2")
	self := os.Getpid() // a live pid with a valid marker
	writeMarker(t, root, "lane-a", self)
	if consumerSlotsFull(root, "lane-z") {
		t.Fatal("1 running < cap 2: must not be full")
	}
	writeMarker(t, root, "lane-b", self)
	if !consumerSlotsFull(root, "lane-z") {
		t.Fatal("2 running = cap 2: must be full for a third lane")
	}
	if consumerSlotsFull(root, "lane-a") {
		t.Fatal("lane-a's own marker must not count against itself (1 other < 2)")
	}
	// a stale marker (dead pid) is not a running consumer
	writeMarker(t, root, "lane-b", 2147480000)
	if consumerSlotsFull(root, "lane-z") {
		t.Fatal("a dead pid must not hold a slot")
	}
	if h, _ := currentHold(root, "lane-z", 0, time.Time{}); h == HoldSlots {
		t.Fatal("slots not full: hold must not be slots")
	}
	_ = filepath.Join
}

func TestMaxConcurrentConsumersDefaultsFromCores(t *testing.T) {
	t.Setenv("SIRSI_MAX_CONSUMERS", "")
	if maxConcurrentConsumers() < 1 {
		t.Fatal("cap must be at least 1")
	}
	t.Setenv("SIRSI_MAX_CONSUMERS", "7")
	if maxConcurrentConsumers() != 7 {
		t.Fatal("env override ignored")
	}
}

// A lane flagged reserved_slot may start one consumer beyond the cap; an
// unflagged lane may not; and two flagged lanes still cannot exceed cap + 1.
func TestReservedSlotLetsAReviewerStartBeyondTheCapByOne(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".agents", "idea-router"), 0o755); err != nil {
		t.Fatal(err)
	}
	routerRoot := filepath.Join(root, ".agents", "idea-router")
	reg := `{"agents":{
	  "rev-a":{"id":"rev-a","type":"codex","command":["codex"],"consumer":{"command":["codex","exec"],"prompt":"You are {{agent}}","reserved_slot":true}},
	  "rev-b":{"id":"rev-b","type":"codex","command":["codex"],"consumer":{"command":["codex","exec"],"prompt":"You are {{agent}}","reserved_slot":true}},
	  "plain":{"id":"plain","type":"claude","command":["claude"],"consumer":{"command":["claude","--print"],"prompt":"You are {{agent}}"}}}}`
	if err := os.WriteFile(filepath.Join(routerRoot, "agents.json"), []byte(reg), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SIRSI_MAX_CONSUMERS", "2")
	self := os.Getpid()
	writeMarker(t, routerRoot, "x1", self)
	writeMarker(t, routerRoot, "x2", self) // cap (2) reached by other lanes
	if !consumerSlotsFull(routerRoot, "plain") {
		t.Fatal("an unflagged lane must be held at the cap")
	}
	if consumerSlotsFull(routerRoot, "rev-a") {
		t.Fatal("a reserved_slot lane must be allowed one beyond the cap")
	}
	writeMarker(t, routerRoot, "rev-a", self) // the reserved slot is now used
	if !consumerSlotsFull(routerRoot, "rev-b") {
		t.Fatal("a second reserved lane must NOT exceed cap + 1")
	}
	if !consumerSlotsFull(routerRoot, "plain") {
		t.Fatal("the reserved consumer still counts against everyone else")
	}
}

// The host-slot hold is logged under the CALLER's prefix: the informer's hold must
// not read as a wake-loop dispatch path (it did, on another Mac).
func TestHostSlotHoldLogsCallerPrefix(t *testing.T) {
	for _, tc := range []struct{ name, prefix, want string }{
		{"wake-loop", "", "wake-loop gate-agent: dispatch held"},
		{"informer", "informer gate-agent", "informer gate-agent: dispatch held"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := openGateEnv(t)
			t.Setenv("SIRSI_MAX_CONSUMERS", "1")
			writeMarker(t, root, "other-lane", os.Getpid())
			var buf bytes.Buffer
			oldOut, oldFlags := log.Writer(), log.Flags()
			log.SetOutput(&buf)
			defer func() { log.SetOutput(oldOut); log.SetFlags(oldFlags) }()
			in := baseGateInput(root)
			in.LogPrefix = tc.prefix
			if d := dispatchGatesOpen(in, &dispatchGateLatch{}); d.Open || d.Gate != gateHostSlots {
				t.Fatalf("want closed at host slots, got %+v", d)
			}
			if !strings.Contains(buf.String(), tc.want) {
				t.Fatalf("log missing %q:\n%s", tc.want, buf.String())
			}
			if tc.prefix != "" && strings.Contains(buf.String(), "wake-loop") {
				t.Fatalf("informer hold must not mention wake-loop:\n%s", buf.String())
			}
		})
	}
}

// Every log line the gate chain can emit carries the CALLER's prefix: on the informer
// path none may say wake-loop, and wake-loop output is unchanged when LogPrefix is empty.
func TestGateLogsCallerPrefix(t *testing.T) {
	past := time.Now().Add(-time.Hour)
	for _, g := range []struct {
		name string
		mod  func(t *testing.T, in *dispatchGateInput)
		want string // tail of the log line, after "<prefix>: "
	}{
		{"quarantine", func(_ *testing.T, in *dispatchGateInput) { in.Fruitless = wakeLoopFruitlessQuarantine }, "QUARANTINED after"},
		{"measurement window", func(t *testing.T, _ *dispatchGateInput) {
			p := filepath.Join(t.TempDir(), "rails.lock")
			if err := os.WriteFile(p, []byte("bench"), 0o644); err != nil {
				t.Fatal(err)
			}
			t.Setenv("MAAT_RAILS_LOCK", p)
		}, "dispatch held — measurement window open"},
		{"answer grant", func(_ *testing.T, _ *dispatchGateInput) {
			setLaneGrantFn(func(string, string) bool { return false })
		}, "dispatch held — the lead lane has not granted"},
		{"attended", func(_ *testing.T, _ *dispatchGateInput) {
			setAttendedLiveFn(func(string, string) bool { return true })
		}, "dispatch held — an attended session is live"},
		{"spawn ceiling", func(t *testing.T, in *dispatchGateInput) {
			for i := 0; i < wakeLoopMaxSpawnsPerHour; i++ {
				if err := recordDispatch(in.AgentID, time.Now()); err != nil {
					t.Fatal(err)
				}
			}
		}, "SPAWN CEILING reached"},
	} {
		for _, p := range []struct{ name, prefix, full string }{
			{"wake-loop", "", "wake-loop gate-agent"},
			{"informer", "informer gate-agent", "informer gate-agent"},
		} {
			t.Run(g.name+"/"+p.name, func(t *testing.T) {
				root := openGateEnv(t)
				var buf bytes.Buffer
				oldOut, oldFlags := log.Writer(), log.Flags()
				log.SetOutput(&buf)
				defer func() { log.SetOutput(oldOut); log.SetFlags(oldFlags) }()
				in := baseGateInput(root)
				in.NextDispatchAllowed = past
				in.LogPrefix = p.prefix
				g.mod(t, &in)
				if d := dispatchGatesOpen(in, &dispatchGateLatch{}); d.Open {
					t.Fatalf("gate did not close: %+v", d)
				}
				if want := p.full + ": " + g.want; !strings.Contains(buf.String(), want) {
					t.Fatalf("log missing %q:\n%s", want, buf.String())
				}
				if p.prefix != "" && strings.Contains(buf.String(), "wake-loop") {
					t.Fatalf("informer path must not mention wake-loop:\n%s", buf.String())
				}
			})
		}
	}
}
