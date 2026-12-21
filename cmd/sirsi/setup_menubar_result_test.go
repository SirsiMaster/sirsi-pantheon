package main

import (
	"strings"
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/setup"
)

func TestSetupMenubarFailurePreservesIntentionalSkip(t *testing.T) {
	for _, tc := range []struct {
		name        string
		status      setup.Status
		intentional bool
		wantErr     bool
	}{
		{"installed", setup.StatusOK, false, false},
		{"quarantine preserved", setup.StatusSkipped, true, false},
		{"unqualified preserved state", setup.StatusSkipped, false, true},
		{"failed", setup.StatusFailed, false, true},
		{"missing", setup.StatusMissing, false, true},
		{"unknown status", setup.Status(99), false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := setupMenubarFailure(setup.InstallResult{Status: tc.status, IntentionalSkip: tc.intentional, Message: "fixture reason"})
			if (err != nil) != tc.wantErr {
				t.Fatalf("status %v: error = %v", tc.status, err)
			}
			if err != nil && (!strings.Contains(err.Error(), "fixture reason") || !strings.Contains(err.Error(), "may already have completed")) {
				t.Fatalf("missing reason or partial-outcome warning: %v", err)
			}
		})
	}
}
