package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func TestStacklabModelReportsListingOnly(t *testing.T) {
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"repo":"org/model","revision":"rev1","evidence_scope":"qualified","files":[{"name":"model.bin","size":1,"sha256":"`+strings.Repeat("a", 64)+`"}]}`)
	}))
	defer hub.Close()
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".sirsi", "stacklab")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	account, err := json.Marshal(map[string]any{"token": "fixture", "hub_urls": []string{hub.URL}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "account.json"), account, 0o600); err != nil {
		t.Fatal(err)
	}
	previous := stacklabModelJSON
	t.Cleanup(func() { stacklabModelJSON = previous })
	for _, jsonMode := range []bool{false, true} {
		stacklabModelJSON = jsonMode
		var out bytes.Buffer
		cmd := &cobra.Command{}
		cmd.SetContext(context.Background())
		cmd.SetOut(&out)
		if err := stacklabModelCmd.RunE(cmd, []string{"hub:org/model@rev1"}); err != nil {
			t.Fatal(err)
		}
		if jsonMode {
			var result []struct {
				Scope string `json:"evidence_scope"`
			}
			if err := json.Unmarshal(out.Bytes(), &result); err != nil || len(result) != 1 || result[0].Scope != "hub_listing_only" {
				t.Fatalf("JSON scope: %s; %v", out.String(), err)
			}
		} else if !strings.Contains(out.String(), "listing only; checkout and qualification not verified") {
			t.Fatalf("human scope missing: %s", out.String())
		}
	}
}
