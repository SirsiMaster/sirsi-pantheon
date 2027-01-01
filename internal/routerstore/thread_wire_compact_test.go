package routerstore

import (
	"bytes"
	"encoding/json"
	"math/rand"
	"strings"
	"testing"
)

func TestCompactThreadPayloadRoundTrip(t *testing.T) {
	random := rand.New(rand.NewSource(42))
	for _, n := range []int{0, 1, 2, 3, 4, 5, 7, 8, 31, 32, 1024} {
		for _, zero := range []bool{false, true} {
			src := make([]byte, n)
			if !zero {
				if _, err := random.Read(src); err != nil {
					t.Fatal(err)
				}
			}
			encoded := encodeCompactPayload(src)
			if strings.ContainsAny(encoded, "\"\\<>&") {
				t.Fatalf("encoding requires JSON escaping: %q", encoded)
			}
			out, err := decodeCompactPayload(encoded)
			if err != nil || !bytes.Equal(src, out) {
				t.Fatalf("n=%d zero=%v: %v", n, zero, err)
			}
		}
	}
	for _, bad := range []string{" ", "\\", string(compactAlphabet[0]), string([]byte{compactAlphabet[0], compactAlphabet[85]}), strings.Repeat(string(compactAlphabet[0]), 5), strings.Repeat(string(compactAlphabet[84]), 5)} {
		if _, err := decodeCompactPayload(bad); err == nil {
			t.Fatalf("accepted malformed encoding %q", bad)
		}
	}
}

func TestCompactThreadV4WireRefusesOlderProtocols(t *testing.T) {
	base := ThreadRecord{ThreadID: "id", Agent: "lane", Status: "active", LastSeenAt: "1", Host: "host", Payload: []byte(`{"x":1}`)}
	r := base
	r.UpdateOnlyAgent = r.Agent
	r.Expected = SnapshotThread(base)
	compact, err := compactOwnedThread(r)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal([]any{"thread-owned-update.v4", compact})
	if err != nil {
		t.Fatal(err)
	}
	var decoded ThreadRecord
	if err = decodeThreadCASArgument(raw, &decoded); err != nil || !bytes.Equal(decoded.Payload, r.Payload) || decoded.UpdateOnlyAgent != r.Agent {
		t.Fatalf("v4 decode: %+v %v", decoded, err)
	}
	// A v3 server accepts only its v3 marker, and therefore refuses this v4 array.
	var parts []json.RawMessage
	if err = json.Unmarshal(raw, &parts); err != nil {
		t.Fatal(err)
	}
	var marker string
	if err = json.Unmarshal(parts[0], &marker); err != nil || marker != "thread-owned-update.v4" || marker == "thread-owned-update.v3" {
		t.Fatal("v4 marker missing")
	}
	encodedCompact, err := json.Marshal(compact)
	if err != nil {
		t.Fatal(err)
	}
	unknown := append(append([]byte{}, encodedCompact[:len(encodedCompact)-1]...), []byte(`,"CreateOnly":true}`)...)
	wrapped := append([]byte(`["thread-owned-update.v4",`), unknown...)
	wrapped = append(wrapped, ']')
	if err := decodeThreadCASArgument(wrapped, &decoded); err == nil {
		t.Fatal("accepted unrecognized restriction")
	}
	for _, mutate := range []func(*ownedThreadWireV4){func(w *ownedThreadWireV4) { w.Agent = "" }, func(w *ownedThreadWireV4) { w.Expected = nil }, func(w *ownedThreadWireV4) { bad := "\\"; w.Payload85 = &bad }, func(w *ownedThreadWireV4) { w.Payload85 = nil }, func(w *ownedThreadWireV4) { w.Expected = &ThreadSnapshot{PayloadSHA256: []byte{1}} }} {
		w := compact
		mutate(&w)
		b, _ := json.Marshal([]any{"thread-owned-update.v4", w})
		if err := decodeThreadCASArgument(b, &decoded); err == nil {
			t.Fatal("accepted invalid compact request")
		}
	}
}

func TestCompactThreadPayloadRejectsExpansionBomb(t *testing.T) {
	encoded := strings.Repeat(string(compactAlphabet[85]), (48<<20)/4+1)
	if _, err := decodeCompactPayload(encoded); err == nil {
		t.Fatal("accepted payload expanding past limit")
	}
}
