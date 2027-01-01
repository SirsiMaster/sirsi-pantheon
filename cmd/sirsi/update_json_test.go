package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/updater"
	"github.com/spf13/cobra"
)

func TestUpdateCheckJSON(t *testing.T) {
	oldVersion, oldJSON, oldClient := version, JsonOutput, newUpdateClient
	oldCLI, oldApp, oldRollback, oldConfirm := updateInstallCLI, updateInstallApp, updateRollbackVersion, updateConfirmRollback
	oldReconcile, oldCapability := updateReconcileAppAttempt, updateAppUpdateRecoveryCapability
	t.Cleanup(func() {
		version, JsonOutput, newUpdateClient = oldVersion, oldJSON, oldClient
		updateInstallCLI, updateInstallApp, updateRollbackVersion, updateConfirmRollback = oldCLI, oldApp, oldRollback, oldConfirm
		updateReconcileAppAttempt, updateAppUpdateRecoveryCapability = oldReconcile, oldCapability
	})
	version, JsonOutput = "0.24.240", false
	updateInstallCLI, updateInstallApp, updateRollbackVersion, updateConfirmRollback = false, false, "", false
	updateReconcileAppAttempt, updateAppUpdateRecoveryCapability = false, false
	for _, tc := range []struct {
		name, current, release, state, advisoryStatus string
		available, versionSupported                   *bool
	}{
		{"newer", "0.24.240", "0.24.241", "available", "checked", boolPointer(true), boolPointer(true)},
		{"same", "0.24.240", "0.24.240", "not_newer", "checked", boolPointer(false), boolPointer(true)},
		{"incomplete", "0.24.240", "", "no_eligible_release_in_response", "not_checked", nil, nil},
		{"invalid tag", "0.24.240", "0.24.241-rc.01", "no_eligible_release_in_response", "not_checked", nil, nil},
		{"dev", "dev", "0.24.241", "comparison_unavailable", "checked", nil, boolPointer(true)},
		{"prefixed major", "v1.0.0", "0.99.0", "not_newer", "checked", boolPointer(false), boolPointer(true)},
		{"invalid current", "invalid", "0.24.241", "comparison_unavailable", "checked", nil, boolPointer(true)},
		{"below floor", "0.24.113", "0.24.114", "available", "checked", boolPointer(true), boolPointer(false)},
		{"advisory failure", "0.24.240", "0.24.241", "available", "unavailable", boolPointer(true), boolPointer(true)},
		{"advisory missing", "0.24.240", "0.24.241", "available", "unavailable", boolPointer(true), boolPointer(true)},
		{"advisory null", "0.24.240", "0.24.241", "available", "unavailable", boolPointer(true), boolPointer(true)},
		{"advisory trailing", "0.24.240", "0.24.241", "available", "unavailable", boolPointer(true), boolPointer(true)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			version = tc.current
			var advisoryCalls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Path == "/advisories" {
					advisoryCalls.Add(1)
					if tc.name == "advisory missing" {
						fmt.Fprint(w, `{}`)
						return
					}
					if tc.name == "advisory null" {
						fmt.Fprint(w, `{"advisories":null}`)
						return
					}
					if tc.name == "advisory trailing" {
						fmt.Fprint(w, `{"advisories":[]}garbage`)
						return
					}
					if tc.advisoryStatus == "unavailable" {
						http.Error(w, "unavailable", http.StatusServiceUnavailable)
						return
					}
					fmt.Fprintf(w, `{"advisories":[{"severity":"warning","message":"fixture","affects":[%q]}]}`, strings.TrimPrefix(tc.current, "v"))
					return
				}
				if tc.release == "" {
					fmt.Fprint(w, `[{"tag_name":"v0.24.241","assets":[]}]`)
					return
				}
				fmt.Fprintf(w, `[{"tag_name":"v%s","html_url":"https://example.test/release","assets":[{"name":"SirsiPantheon-%s-arm64.dmg","browser_download_url":"https://example.test/app.dmg","size":1},{"name":"SirsiPantheon-%s-arm64.pkg","browser_download_url":"https://example.test/app.pkg","size":1}]}]`, tc.release, tc.release, tc.release)
			}))
			defer srv.Close()
			newUpdateClient = func() *updater.Client {
				return &updater.Client{ReleasesURL: srv.URL + "/releases", AdvisoryURL: srv.URL + "/advisories"}
			}
			var out bytes.Buffer
			JsonOutput = false
			root := &cobra.Command{Use: "sirsi", SilenceUsage: true}
			root.PersistentFlags().BoolVar(&JsonOutput, "json", false, "JSON output")
			root.AddCommand(&cobra.Command{Use: "update", RunE: runUpdate})
			root.SetOut(&out)
			root.SetArgs([]string{"update", "--json"})
			if err := root.Execute(); err != nil {
				t.Fatal(err)
			}
			var report struct {
				Schema           string             `json:"schema"`
				State            string             `json:"state"`
				Current          string             `json:"current_version"`
				Available        *bool              `json:"update_available"`
				VersionSupported *bool              `json:"version_supported"`
				AdvisoryStatus   string             `json:"advisory_status"`
				Scope            string             `json:"release_scope"`
				Advisories       []updater.Advisory `json:"advisories"`
			}
			if err := json.Unmarshal(out.Bytes(), &report); err != nil {
				t.Fatalf("not JSON: %q: %v", out.String(), err)
			}
			if report.Schema != "sirsi.update.check.v1" || report.State != tc.state || report.Current != version || report.AdvisoryStatus != tc.advisoryStatus || report.Scope != "recent_releases_response" {
				t.Fatalf("unexpected report: %+v", report)
			}
			if (report.Available == nil) != (tc.available == nil) || (report.Available != nil && *report.Available != *tc.available) {
				t.Fatalf("availability: %+v", report.Available)
			}
			if (report.VersionSupported == nil) != (tc.versionSupported == nil) || (report.VersionSupported != nil && *report.VersionSupported != *tc.versionSupported) {
				t.Fatalf("version support: %+v", report.VersionSupported)
			}
			if tc.advisoryStatus == "checked" && (len(report.Advisories) != 1 || report.Advisories[0].Message != "fixture") {
				t.Fatalf("advisory was not preserved: %+v", report.Advisories)
			}
			if tc.advisoryStatus == "not_checked" && advisoryCalls.Load() != 0 {
				t.Fatal("advisory check was reported unattempted but was called")
			}
		})
	}
}

func boolPointer(value bool) *bool { return &value }

func TestUpdateCheckJSONReleaseErrorIsNotSuccess(t *testing.T) {
	oldJSON, oldClient := JsonOutput, newUpdateClient
	oldCLI, oldApp, oldRollback, oldConfirm := updateInstallCLI, updateInstallApp, updateRollbackVersion, updateConfirmRollback
	oldReconcile, oldCapability := updateReconcileAppAttempt, updateAppUpdateRecoveryCapability
	t.Cleanup(func() {
		JsonOutput, newUpdateClient = oldJSON, oldClient
		updateInstallCLI, updateInstallApp, updateRollbackVersion, updateConfirmRollback = oldCLI, oldApp, oldRollback, oldConfirm
		updateReconcileAppAttempt, updateAppUpdateRecoveryCapability = oldReconcile, oldCapability
	})
	JsonOutput, updateInstallCLI, updateInstallApp, updateRollbackVersion, updateConfirmRollback = true, false, false, "", false
	updateReconcileAppAttempt, updateAppUpdateRecoveryCapability = false, false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	newUpdateClient = func() *updater.Client { return &updater.Client{ReleasesURL: srv.URL, AdvisoryURL: srv.URL} }
	var out bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&out)
	if err := runUpdate(cmd, nil); err == nil || out.Len() != 0 {
		t.Fatalf("release failure produced success output %q, error %v", out.String(), err)
	}
}
