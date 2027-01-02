package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/maat/knownfail"
)

func TestKnownFailureMatchJSONAndText(t *testing.T) {
	oldJSON, oldMaat := JsonOutput, maatJSON
	t.Cleanup(func() { JsonOutput, maatJSON = oldJSON, oldMaat })
	JsonOutput, maatJSON = true, false
	for _, tc := range []struct {
		text      string
		wantMatch bool
	}{
		{"synthetic unmatched audit phrase 7ca2d571", false},
		{"another golangci-lint instance is running", true},
	} {
		var runErr error
		output := captureStdout(t, func() { runErr = maatKnownFailuresMatchCmd.RunE(maatKnownFailuresMatchCmd, []string{tc.text}) })
		if runErr != nil {
			t.Fatal(runErr)
		}
		var got []knownfail.Entry
		if err := json.Unmarshal([]byte(output), &got); err != nil {
			t.Fatalf("invalid JSON for %q: %v", tc.text, err)
		}
		if got == nil || (len(got) > 0) != tc.wantMatch {
			t.Fatalf("wrong matches for %q: %s", tc.text, output)
		}
	}
	JsonOutput = false
	var runErr error
	text := captureStdout(t, func() {
		runErr = maatKnownFailuresMatchCmd.RunE(maatKnownFailuresMatchCmd, []string{"synthetic unmatched audit phrase 7ca2d571"})
	})
	if runErr != nil || !strings.Contains(text, "no known failure matches") {
		t.Fatalf("human output changed: %q, %v", text, runErr)
	}
}
