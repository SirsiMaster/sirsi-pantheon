package mcp

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/maat/knownfail"
)

func TestMaatKnownFailuresMCPUsesInstalledCatalog(t *testing.T) {
	server := NewServer()
	handler, ok := server.toolHandlers["maat_known_failures"]
	if !ok {
		t.Fatal("known-failure tool not registered")
	}
	result, err := handler(map[string]interface{}{})
	if err != nil || result == nil || result.IsError || len(result.Content) != 1 || result.Content[0].MimeType != "application/json" {
		t.Fatalf("catalog read failed: %+v %v", result, err)
	}
	var got struct {
		Schema        string            `json:"schema"`
		CatalogSHA256 string            `json:"catalog_sha256"`
		Entries       []knownfail.Entry `json:"entries"`
	}
	if err := json.Unmarshal([]byte(result.Content[0].Text), &got); err != nil {
		t.Fatal(err)
	}
	want, err := knownfail.Load()
	if err != nil {
		t.Fatal(err)
	}
	// Compiled regex state is private to the canonical package; compare JSON projection.
	a, _ := json.Marshal(got.Entries)
	b, _ := json.Marshal(want.Entries)
	if got.Schema != want.Schema || got.CatalogSHA256 != knownfail.CatalogSHA256() || string(a) != string(b) {
		t.Fatal("catalog projection differs from installed catalog")
	}
}

func TestMaatKnownFailuresMCPMatchAndPrivacy(t *testing.T) {
	for _, text := range []string{"synthetic-private-unmatched-7ca2d571", "first line\nanother golangci-lint instance is running"} {
		response, err := sendRequest(t, "tools/call", ToolCallParams{Name: "maat_known_failures", Arguments: map[string]interface{}{"mode": "match", "text": text}}, 4)
		if err != nil || response.Error != nil {
			t.Fatalf("RPC failed: %+v %v", response, err)
		}
		raw, err := json.Marshal(response.Result)
		if err != nil {
			t.Fatal(err)
		}
		var result ToolResult
		if err = json.Unmarshal(raw, &result); err != nil || result.IsError || len(result.Content) != 1 {
			t.Fatalf("tool result: %+v %v", result, err)
		}
		if strings.Contains(result.Content[0].Text, "synthetic-private-unmatched-7ca2d571") || strings.Contains(result.Content[0].Text, "first line") {
			t.Fatal("input text leaked into result")
		}
		var got []knownfail.Entry
		if err = json.Unmarshal([]byte(result.Content[0].Text), &got); err != nil || got == nil {
			t.Fatalf("invalid match array: %q %v", result.Content[0].Text, err)
		}
		want := knownfail.Match(text)
		if want == nil {
			want = []knownfail.Entry{}
		}
		a, _ := json.Marshal(got)
		b, _ := json.Marshal(want)
		if !reflect.DeepEqual(a, b) {
			t.Fatalf("match projection differs: %s vs %s", a, b)
		}
	}
}

func TestMaatKnownFailuresMCPRejectsInvalidInputAndLoadErrors(t *testing.T) {
	cases := []map[string]interface{}{
		{"mode": "bogus"}, {"mode": "match"}, {"mode": "match", "text": "  "}, {"mode": "match", "text": 4},
		{"mode": "match", "text": "bad\x00text"}, {"mode": "match", "text": strings.Repeat("x", 8193)},
		{"mode": "catalog", "text": ""}, {"mode": "catalog", "unknown": true},
	}
	for _, args := range cases {
		result, err := handleMaatKnownFailures(args)
		if err != nil || result == nil || !result.IsError {
			t.Fatalf("invalid arguments accepted: %+v %v", result, err)
		}
	}
	called := false
	result, err := handleMaatKnownFailuresWith(map[string]interface{}{"mode": "match", "text": "secret"}, func() (knownfail.Catalog, error) { return knownfail.Catalog{}, errors.New("internal detail") }, func(string) []knownfail.Entry { called = true; return nil })
	if err != nil || result == nil || !result.IsError || called || strings.Contains(result.Content[0].Text, "internal detail") || strings.Contains(result.Content[0].Text, "secret") {
		t.Fatalf("catalog failure mishandled: %+v %v", result, err)
	}
}
