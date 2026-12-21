package main

import (
	"encoding/json"
	"testing"
)

func TestSetupReadinessScope(t *testing.T) {
	for _, tc := range []struct {
		missing    int
		fda, ready bool
	}{
		{0, true, true}, {0, false, false}, {1, true, false}, {1, false, false},
	} {
		rep := setupJSONReport{Ready: setupReady(tc.missing, tc.fda), ReadinessScope: setupReadinessScope}
		if rep.Ready != tc.ready {
			t.Errorf("missing=%d FDA=%t: ready=%t", tc.missing, tc.fda, rep.Ready)
		}
		b, err := json.Marshal(rep)
		if err != nil {
			t.Fatal(err)
		}
		var got struct {
			Ready bool   `json:"ready"`
			Scope string `json:"readiness_scope"`
		}
		if err := json.Unmarshal(b, &got); err != nil {
			t.Fatal(err)
		}
		if got.Ready != tc.ready || got.Scope != "required dependencies and Full Disk Access" {
			t.Errorf("unexpected JSON: %s", b)
		}
	}
}
