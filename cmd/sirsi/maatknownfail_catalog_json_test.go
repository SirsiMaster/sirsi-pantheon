package main

import (
	"encoding/json"
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/maat/knownfail"
)

func TestKnownFailureListJSONExposesInstalledCatalogAndDigest(t *testing.T) {
	old := JsonOutput
	JsonOutput = true
	t.Cleanup(func() { JsonOutput = old })
	var runErr error
	output := captureStdout(t, func() { runErr = maatKnownFailuresListCmd.RunE(maatKnownFailuresListCmd, nil) })
	if runErr != nil {
		t.Fatal(runErr)
	}
	var got struct {
		Schema        string            `json:"schema"`
		CatalogSHA256 string            `json:"catalog_sha256"`
		Entries       []knownfail.Entry `json:"entries"`
	}
	if err := json.Unmarshal([]byte(output), &got); err != nil {
		t.Fatalf("invalid catalog JSON: %v", err)
	}
	want, err := knownfail.Load()
	if err != nil {
		t.Fatal(err)
	}
	if got.Schema != want.Schema || got.CatalogSHA256 != knownfail.CatalogSHA256() || len(got.Entries) != len(want.Entries) || len(got.Entries) == 0 {
		t.Fatalf("catalog JSON does not identify the installed catalog: %+v", got)
	}
}
