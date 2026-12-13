package main

import (
	"errors"
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/jackal"
)

func TestMarkFullScanCoverage(t *testing.T) {
	errFailure := errors.New("synthetic failure")
	for _, tc := range []struct {
		name                          string
		scanErr, ghostErr, contextErr error
		want                          string
	}{
		{name: "success"},
		{name: "engine", scanErr: errFailure, want: "scan engine"},
		{name: "ghost", ghostErr: errFailure, want: "ghost scan"},
		{name: "interrupted", contextErr: errFailure, want: "scan interrupted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := &jackal.ScanResult{}
			markFullScanCoverage(result, tc.scanErr, tc.ghostErr, tc.contextErr)
			if !result.FullScan {
				t.Fatal("full scan scope not marked")
			}
			if tc.want == "" && len(result.Errors) != 0 {
				t.Fatal(result.Errors)
			}
			if tc.want != "" && (len(result.Errors) != 1 || result.Errors[0].RuleName != tc.want) {
				t.Fatal(result.Errors)
			}
		})
	}
}
