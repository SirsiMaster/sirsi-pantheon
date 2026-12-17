package main

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/jackal"
)

func TestValidateGrowthJSONRequiresUniqueFields(t *testing.T) {
	v := jackal.AnalyzeResult{Path: "/fixture", SnapshotVersion: 1, RootIdentity: strings.Repeat("a", 64), Complete: true, ScopeComplete: true, AllocationAvailable: true, DeviceBoundaryChecked: true, StartedAt: time.Now(), FinishedAt: time.Now()}
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := validateGrowthJSON(raw); err != nil {
		t.Fatalf("valid snapshot refused: %v", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	delete(fields, "AllocatedBytes")
	missing, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	if err := validateGrowthJSON(missing); err == nil {
		t.Fatal("missing allocated bytes accepted")
	}
	duplicate := append([]byte(`{"path":"/other",`), raw[1:]...)
	if err := validateGrowthJSON(duplicate); err == nil {
		t.Fatal("duplicate case-insensitive field accepted")
	}
	unicodeAlias := append([]byte(`{"AllocatedByteſ":99,`), raw[1:]...)
	if err := validateGrowthJSON(unicodeAlias); err == nil {
		t.Fatal("Unicode-folded alias accepted")
	}
	if err := validateGrowthJSON(append(raw, []byte(` {}`)...)); err == nil {
		t.Fatal("trailing JSON accepted")
	}
}

type growthFailWriter struct{}

func (growthFailWriter) Write([]byte) (int, error) { return 0, errors.New("injected output failure") }

func TestGrowthOutputFailureAfterRecordingIsUnknown(t *testing.T) {
	for _, jsonMode := range []bool{false, true} {
		err := writeGrowthOutput(growthFailWriter{}, jsonMode, &jackal.GrowthReport{}, &growthRecording{Status: "recorded"})
		if err == nil || !strings.Contains(err.Error(), "may already be recorded") {
			t.Fatalf("missing unknown outcome: %v", err)
		}
	}
}
