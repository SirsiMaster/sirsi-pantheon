package jackal

import (
	"errors"
	"testing"
	"time"
)

func TestPersistScanCoverage(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	tests := []struct {
		name     string
		scan     ScanResult
		coverage string
		stages   int
	}{
		{"other entry point", ScanResult{}, "unverified", 0},
		{"full scan", ScanResult{FullScan: true}, "no_reported_errors", 0},
		{"failed rule", ScanResult{FullScan: true, Errors: []RuleError{{RuleName: "dev", Err: errors.New("private path")}}}, "partial", 1},
		{"partial other scan", ScanResult{Errors: []RuleError{{RuleName: "dev", Err: errors.New("failure")}}}, "partial", 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := Persist(&tt.scan, time.Second); err != nil {
				t.Fatal(err)
			}
			got, err := LoadLatest()
			if err != nil {
				t.Fatal(err)
			}
			if got.Coverage != tt.coverage || len(got.Incomplete) != tt.stages {
				t.Fatalf("coverage=%q stages=%v", got.Coverage, got.Incomplete)
			}
			if tt.stages > 0 && got.Incomplete[0] != "dev" {
				t.Fatalf("stage = %q", got.Incomplete[0])
			}
		})
	}
}
