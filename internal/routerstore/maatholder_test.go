package routerstore

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/maat/schedule"
)

// holderHarness serves a store whose registry gives only "ra" the close:any
// capability; client(agent, thread) is a fresh session of that agent.
func holderHarness(t *testing.T) (*SQLiteStore, func(agent, thread string) *RemoteStore) {
	t.Helper()
	backend := openBackendStore(t, filepath.Join(t.TempDir(), "router.db"))
	t.Cleanup(func() { _ = backend.Close() })
	registry := filepath.Join(t.TempDir(), "agents.json")
	if err := os.WriteFile(registry, []byte(`{"agents":{"ra":{"capabilities":["close:any"]},"mercury":{"capabilities":[]}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	h, err := Handler(backend, ServerOptions{Token: "t0k", MaxWait: time.Second, RuleOfRa: "log", RecipientRegistry: registry, Log: func(string, ...any) {}})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return backend, func(agent, thread string) *RemoteStore {
		t.Setenv("SIRSI_AGENT_ID", agent)
		t.Setenv("SIRSI_THREAD_ID", thread)
		rs := NewRemoteStore(srv.URL, "t0k")
		rs.sessionDir = ""
		return rs
	}
}

func rowStatus(t *testing.T, s *SQLiteStore, id string) schedule.Status {
	t.Helper()
	rows, err := s.MaatRead("reservation", id)
	if err != nil || len(rows) != 1 {
		t.Fatalf("read %s: %v %v", id, rows, err)
	}
	return rows[0].Status
}

// The field report: mercury released claude-inference's live reservation.
func TestMaatMutationIsHolderOnly(t *testing.T) {
	backend, client := holderHarness(t)
	for _, action := range []string{"heartbeat", "extend", "release", "claim"} {
		id := "res-" + action
		if _, err := backend.MaatReserve(maatRequest(backend, id, "m5-"+action, "claude-inference"), false); err != nil {
			t.Fatal(err)
		}
		value := ""
		if action == "extend" {
			value = backend.clock().Add(time.Hour).Format(time.RFC3339)
		}
		if _, err := client("mercury", "").MaatMutate(action, id, value); !errors.Is(err, ErrNotOwner) {
			t.Fatalf("%s by a foreign agent must be refused with ErrNotOwner, got %v", action, err)
		}
		if got := rowStatus(t, backend, id); got != schedule.StatusActive {
			t.Fatalf("%s by a foreign agent changed the row to %s", action, got)
		}
	}
	// Negative controls: the holder still succeeds, on every action, and from another host.
	own := client("claude-inference", "")
	if _, err := own.MaatMutate("heartbeat", "res-heartbeat", ""); err != nil {
		t.Fatalf("holder heartbeat: %v", err)
	}
	if _, err := own.MaatMutate("extend", "res-extend", backend.clock().Add(time.Hour).Format(time.RFC3339)); err != nil {
		t.Fatalf("holder extend: %v", err)
	}
	if _, err := own.MaatMutate("release", "res-release", "exit=0"); err != nil {
		t.Fatalf("holder release: %v", err)
	}
	otherHost := client("claude-inference", "")
	otherHost.host = "m1-other-host"
	if _, err := otherHost.MaatMutate("release", "res-claim", ""); err != nil {
		t.Fatalf("same agent on another host is the same lane and must succeed: %v", err)
	}
}

func TestMaatHolderOnlyUnknownAndExpiredRows(t *testing.T) {
	backend, client := holderHarness(t)
	t0 := time.Date(2026, 12, 19, 22, 0, 0, 0, time.UTC)
	backend.now = func() time.Time { return t0 }
	if _, err := backend.MaatReserve(maatRequest(backend, "res-exp", "m5", "claude-inference"), false); err != nil {
		t.Fatal(err)
	}
	backend.now = func() time.Time { return t0.Add(time.Hour) } // lease (120s) lapsed
	if _, err := client("mercury", "").MaatMutate("release", "res-exp", ""); !errors.Is(err, ErrNotOwner) {
		t.Fatalf("a foreign agent is refused on an expired row too, got %v", err)
	}
	if _, err := client("claude-inference", "").MaatMutate("release", "res-exp", ""); err == nil || errors.Is(err, ErrNotOwner) {
		t.Fatalf("the holder gets the ledger's own answer for an expired row, got %v", err)
	}
	if _, err := client("mercury", "").MaatMutate("release", "no-such-id", ""); err == nil || errors.Is(err, ErrNotOwner) {
		t.Fatalf("an unknown id gets the ledger's own not-found, got %v", err)
	}
}

// A holder name that differs from the caller's agent (--holder) stays releasable
// by the lane that reserved it, and only by it.
func TestMaatReserverMayActOnItsOwnReservation(t *testing.T) {
	backend, client := holderHarness(t)
	lane := client("lane-x", "")
	if r, err := lane.MaatReserve(maatRequest(backend, "res-me", "m2", "me"), false); err != nil || !r.Granted || r.Reservation.ReservedBy != "lane-x" {
		t.Fatalf("service must stamp the reserver: %+v %v", r, err)
	}
	if _, err := client("mercury", "").MaatMutate("release", "res-me", ""); !errors.Is(err, ErrNotOwner) {
		t.Fatalf("foreign agent: %v", err)
	}
	if _, err := lane.MaatMutate("release", "res-me", ""); err != nil {
		t.Fatalf("reserver release: %v", err)
	}
}

func TestMaatOverrideNeedsReasonAndAuthority(t *testing.T) {
	backend, client := holderHarness(t)
	host, _ := os.Hostname()
	register(t, backend, "thr-ra", "ra", host, "active", time.Now())
	register(t, backend, "thr-mercury", "mercury", host, "active", time.Now())
	if _, err := backend.MaatReserve(maatRequest(backend, "res-ov", "m5", "claude-inference"), false); err != nil {
		t.Fatal(err)
	}
	sessionOf := func(agent, thread string) *schedule.Ledger { return schedule.NewLedger(client(agent, thread)) }

	if _, err := sessionOf("ra", "thr-ra").Override("", "release", "res-ov", ""); err == nil {
		t.Fatal("override without a reason must be refused")
	}
	// The service refuses it too: a client that skips the CLI check (empty reason).
	if _, err := client("ra", "thr-ra").MaatMutate("override:release", "res-ov", `{"reason":"  ","value":""}`); err == nil || !strings.Contains(err.Error(), "override requires a reason") {
		t.Fatalf("service must refuse a blank reason, got %v", err)
	}
	if _, err := sessionOf("mercury", "thr-mercury").Override("tidy up", "release", "res-ov", ""); !errors.Is(err, ErrNotOwner) {
		t.Fatalf("a registered agent without close:any must be refused, got %v", err)
	}
	if _, err := sessionOf("ra", "").Override("tidy up", "release", "res-ov", ""); !errors.Is(err, ErrNotOwner) {
		t.Fatalf("close:any without a registered thread must be refused, got %v", err)
	}
	if got := rowStatus(t, backend, "res-ov"); got != schedule.StatusActive {
		t.Fatalf("a refused override changed the row to %s", got)
	}
	if _, err := sessionOf("ra", "thr-ra").Override("owner asked: run is finished", "release", "res-ov", "exit=0"); err != nil {
		t.Fatalf("authorized override: %v", err)
	}
	if got := rowStatus(t, backend, "res-ov"); got != schedule.StatusReleased {
		t.Fatalf("override did not release: %s", got)
	}
	if backend.dialect().name == "sqlite" {
		var reason string
		if err := backend.db.QueryRow(`SELECT reason FROM audience_log WHERE method='MaatMutateOverride'`).Scan(&reason); err != nil || !strings.Contains(reason, "res-ov") || !strings.Contains(reason, "run is finished") {
			t.Fatalf("override must be audited with its reason: %q %v", reason, err)
		}
	}
}

// The whole-document write path older clients use is judged by the same rule.
func TestMaatLegacyDocumentWriteIsHolderOnly(t *testing.T) {
	backend, client := holderHarness(t)
	if _, err := backend.MaatReserve(maatRequest(backend, "res-cas", "m5", "claude-inference"), false); err != nil {
		t.Fatal(err)
	}
	raw, _, err := backend.GetState(maatReservationsKey)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatal(err)
	}
	doc["reservations"].([]any)[0].(map[string]any)["status"] = "released"
	next, _ := json.Marshal(doc)
	if _, err := client("mercury", "").CompareAndSwapState(maatReservationsKey, raw, true, string(next)); !errors.Is(err, ErrNotOwner) {
		t.Fatalf("a foreign whole-document release must be refused, got %v", err)
	}
	if got := rowStatus(t, backend, "res-cas"); got != schedule.StatusActive {
		t.Fatalf("row changed to %s", got)
	}
	if ok, err := client("claude-inference", "").CompareAndSwapState(maatReservationsKey, raw, true, string(next)); err != nil || !ok {
		t.Fatalf("the holder's own whole-document release must work: %v %v", ok, err)
	}
}
