package routerstore

// ADR-065 rs-37 part B PR 4: the service's lane-pin attestation on a served Wait. The fields are computed from the
// authenticated bearer, travel on the success response only, and survive the relay spool unchanged.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestLanePinAttestationIsStampedFromTheBearer(t *testing.T) {
	cases := []struct {
		name    string
		enforce bool
		pin     string // lane-x pinned machine; "" = unpinned
		tokenID string // token's adopted machine id; "" = none
		want    LanePinAttestation
		refused bool
	}{
		{"on: match", true, "mach-a", "mach-a", LanePinAttestation{true, "match"}, false},
		{"off: match is not enforced", false, "mach-a", "mach-a", LanePinAttestation{false, "match"}, false},
		{"on: unpinned", true, "", "mach-a", LanePinAttestation{true, "unpinned"}, false},
		{"on: no machine id", true, "mach-a", "", LanePinAttestation{true, "no-machine-id"}, false},
		{"off: mismatch", false, "mach-a", "mach-b", LanePinAttestation{false, "mismatch"}, false},
		{"on: mismatch is refused, nothing attested", true, "mach-a", "mach-b", LanePinAttestation{}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newPinHarnessEnforce(t, c.enforce)
			if c.pin != "" {
				if _, err := h.backend.SetLanePin("lane-x", c.pin, "ra", ""); err != nil {
					t.Fatal(err)
				}
			}
			rs := h.hostClient(t, "m1", c.tokenID)
			woke, att, err := rs.WaitAttested(context.Background(), "lane-x", 30*time.Millisecond)
			if c.refused {
				if !errors.Is(err, ErrLanePinMismatch) || att != nil || woke {
					t.Fatalf("refused Wait: woke=%v att=%v err=%v", woke, att, err)
				}
				return
			}
			if err != nil || att == nil || *att != c.want {
				t.Fatalf("attestation = %v err=%v, want %+v", att, err, c.want)
			}
		})
	}
}

// The bootstrap token carries no machine id, so it can never be attested as a match, whatever the caller names.
func TestLanePinAttestationBootstrapTokenNeverMatches(t *testing.T) {
	h := newPinHarnessEnforce(t, true)
	if _, err := h.backend.SetLanePin("lane-x", "mach-a", "ra", ""); err != nil {
		t.Fatal(err)
	}
	boot := NewRemoteStore(h.srv.URL, "host-token")
	boot.sessionDir, boot.agent, boot.now = "", "boot", h.now
	_, att, err := boot.WaitAttested(context.Background(), "lane-x", 30*time.Millisecond)
	if err != nil || att == nil || att.Verdict != "no-machine-id" || !att.Enforced {
		t.Fatalf("bootstrap attestation = %v err=%v", att, err)
	}
}

// Old service (no lane_pin on the wire) reads as no attestation; an old client ignores the new field.
func TestLanePinAttestationOldServiceAndOldClientShapes(t *testing.T) {
	h := newPinHarnessEnforce(t, true)
	if _, err := h.backend.SetLanePin("lane-x", "mach-a", "ra", ""); err != nil {
		t.Fatal(err)
	}
	target, _ := url.Parse(h.srv.URL)
	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.Header.Del("Accept-Encoding") // plain JSON to rewrite
		},
		ModifyResponse: func(r *http.Response) error { // an old service: same answer, no lane_pin
			b, _ := io.ReadAll(r.Body)
			var m map[string]json.RawMessage
			if json.Unmarshal(b, &m) == nil {
				delete(m, "lane_pin")
				b, _ = json.Marshal(m)
			}
			r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(b)), int64(len(b))
			r.Header.Del("Content-Length")
			return nil
		},
	}
	old := httptest.NewServer(proxy)
	t.Cleanup(old.Close)
	plain, _, err := h.backend.MintHostToken("m1", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := h.backend.AdoptTokenMachineID("m1", "mach-a"); err != nil {
		t.Fatal(err)
	}
	rs := NewRemoteStore(old.URL, plain)
	rs.sessionDir, rs.host, rs.agent, rs.now = "", "m1", "caller-m1", h.now
	woke, att, err := rs.WaitAttested(context.Background(), "lane-x", 30*time.Millisecond)
	if err != nil || woke || att != nil {
		t.Fatalf("old service: woke=%v att=%v err=%v (want a working Wait and no attestation)", woke, att, err)
	}

	// Old client: a wireResponse without the field still decodes the new service's answer.
	var oldShape struct {
		Result []json.RawMessage `json:"result"`
		Error  *wireError        `json:"error"`
	}
	stamped, _ := json.Marshal(wireResponse{Result: []json.RawMessage{[]byte("false")}, LanePin: &LanePinAttestation{true, "match"}})
	if err := json.Unmarshal(stamped, &oldShape); err != nil || len(oldShape.Result) != 1 || oldShape.Error != nil {
		t.Fatalf("old client decode: %v %+v", err, oldShape)
	}
}

// The attestation is stamped on the success body only, and the relay forwards that body verbatim, so a lane behind
// the per-Mac spool is attested exactly as one calling the service directly.
func TestLanePinAttestationSurvivesTheRelaySpool(t *testing.T) {
	h := newPinHarnessEnforce(t, true)
	if _, err := h.backend.SetLanePin("lane-x", "mach-a", "ra", ""); err != nil {
		t.Fatal(err)
	}
	plain, _, err := h.backend.MintHostToken("m1", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := h.backend.AdoptTokenMachineID("m1", "mach-a"); err != nil {
		t.Fatal(err)
	}
	spool := t.TempDir()
	rl := &Relay{Spool: spool, Base: h.srv.URL, Token: plain, Log: slog.New(slog.NewTextHandler(&strings.Builder{}, nil))}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = rl.Serve(ctx) }()

	t.Setenv("SIRSI_AGENT_ID", "lane-x")
	t.Setenv("HOME", t.TempDir())
	rs := NewRemoteStore("spool://"+spool, "")
	rs.host, rs.now = "m1", h.now
	_, att, err := rs.WaitAttested(context.Background(), "lane-x", 30*time.Millisecond)
	if err != nil || att == nil || *att != (LanePinAttestation{true, "match"}) {
		t.Fatalf("attestation through the relay spool = %v err=%v", att, err)
	}
}
