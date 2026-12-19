package routerstore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"testing"
)

func liveTokenID(t *testing.T, s Store, host string) string {
	t.Helper()
	toks, err := s.ListHostTokens()
	if err != nil {
		t.Fatal(err)
	}
	for _, tk := range toks {
		if tk.Host == host && tk.Revoked == "" && tk.MachineID == "" {
			return tk.ID
		}
	}
	t.Fatalf("no live un-adopted token for %q", host)
	return ""
}

// Token rotation: the order that works is mint new -> install -> REVOKE old -> adopt on the new token. With both
// live the adoption is ambiguous; a live token on another host name that holds the id refuses it as claimed.
func TestRotationReadoptsMachineIDOrder(t *testing.T) {
	s := newDst(t)
	machineToken(t, s, "Mac")
	if err := s.AdoptTokenMachineID("Mac", "MID-1"); err != nil {
		t.Fatal(err)
	}
	oldID := mustList(t, s)[0].ID
	machineToken(t, s, "Mac") // the rotation mints a replacement: an empty machine id

	// Two live tokens for the host: adopting before the revoke is refused, so the new token stays un-adopted.
	if err := s.AdoptTokenMachineID("Mac", "MID-1"); !errors.Is(err, ErrAmbiguousHostToken) {
		t.Fatalf("adopt with old and new both live = %v, want ErrAmbiguousHostToken", err)
	}
	newID := liveTokenID(t, s, "Mac")

	if err := s.RevokeHostToken(oldID); err != nil {
		t.Fatal(err)
	}
	if err := s.AdoptTokenMachineID("Mac", "MID-1"); err != nil {
		t.Fatalf("adopt after revoking the old token: %v", err)
	}
	for _, tk := range mustList(t, s) {
		if tk.ID == newID && tk.MachineID != "MID-1" {
			t.Fatalf("new token machine id = %q, want MID-1", tk.MachineID)
		}
	}
}

func TestRotationReadoptRefusedWhileAnotherLiveTokenHoldsTheID(t *testing.T) {
	s := newDst(t)
	machineToken(t, s, "OldHostName")
	if err := s.AdoptTokenMachineID("OldHostName", "MID-1"); err != nil {
		t.Fatal(err)
	}
	machineToken(t, s, "Mac")
	if err := s.AdoptTokenMachineID("Mac", "MID-1"); !errors.Is(err, ErrMachineIDClaimed) {
		t.Fatalf("adopt while another live token holds the id = %v, want ErrMachineIDClaimed", err)
	}
	holder := ""
	for _, tk := range mustList(t, s) {
		if tk.Host == "OldHostName" {
			holder = tk.ID
		}
	}
	if err := s.RevokeHostToken(holder); err != nil {
		t.Fatal(err)
	}
	if err := s.AdoptTokenMachineID("Mac", "MID-1"); err != nil {
		t.Fatalf("adopt after the holder is revoked: %v", err)
	}
}

func mustList(t *testing.T, s Store) []HostToken {
	t.Helper()
	toks, err := s.ListHostTokens()
	if err != nil {
		t.Fatal(err)
	}
	return toks
}

// The served read the doctor uses: adopted / not adopted / an old service that does not say.
func TestTokenMachineIDAdopted(t *testing.T) {
	h := newPinHarness(t)
	ctx := context.Background()
	if got, err := h.hostClient(t, "m1", "mach-a").TokenMachineIDAdopted(ctx); err != nil || got == nil || !*got {
		t.Fatalf("adopted token: got %v err %v, want true", got, err)
	}
	if got, err := h.hostClient(t, "m5", "").TokenMachineIDAdopted(ctx); err != nil || got == nil || *got {
		t.Fatalf("un-adopted token: got %v err %v, want false", got, err)
	}

	target, _ := url.Parse(h.srv.URL)
	old := httptest.NewServer(&httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) { pr.SetURL(target); pr.Out.Header.Del("Accept-Encoding") },
		ModifyResponse: func(r *http.Response) error { // an old service: same answer without the new field
			b, _ := io.ReadAll(r.Body)
			var m map[string]json.RawMessage
			if json.Unmarshal(b, &m) == nil {
				delete(m, "machine_id_adopted")
				b, _ = json.Marshal(m)
			}
			r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(b)), int64(len(b))
			r.Header.Del("Content-Length")
			return nil
		},
	})
	t.Cleanup(old.Close)
	plain, _, err := h.backend.MintHostToken("m9", "")
	if err != nil {
		t.Fatal(err)
	}
	rs := NewRemoteStore(old.URL, plain)
	rs.sessionDir, rs.host, rs.agent, rs.now = "", "m9", "caller-m9", h.now
	if got, err := rs.TokenMachineIDAdopted(ctx); err != nil || got != nil {
		t.Fatalf("old service: got %v err %v, want nil,nil", got, err)
	}
}
