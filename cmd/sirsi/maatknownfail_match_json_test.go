package main

import (
	"encoding/json"
	"errors"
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
	JsonOutput, maatJSON = false, true
	var maatErr error
	maatOutput := captureStdout(t, func() {
		maatErr = maatKnownFailuresMatchCmd.RunE(maatKnownFailuresMatchCmd, []string{"synthetic unmatched audit phrase 7ca2d571"})
	})
	if maatErr != nil || strings.TrimSpace(maatOutput) != "[]" {
		t.Fatalf("Ma’at JSON output: %q, %v", maatOutput, maatErr)
	}
	JsonOutput, maatJSON = false, false
	var runErr error
	text := captureStdout(t, func() {
		runErr = maatKnownFailuresMatchCmd.RunE(maatKnownFailuresMatchCmd, []string{"synthetic unmatched audit phrase 7ca2d571"})
	})
	if runErr != nil || !strings.Contains(text, "no known failure matches") {
		t.Fatalf("human output changed: %q, %v", text, runErr)
	}
	matched := captureStdout(t, func() {
		runErr = maatKnownFailuresMatchCmd.RunE(maatKnownFailuresMatchCmd, []string{"another golangci-lint instance is running"})
	})
	if runErr != nil || !strings.Contains(matched, "KNOWN failure") {
		t.Fatalf("matched human output changed: %q, %v", matched, runErr)
	}
}

func TestCheckedKnownFailureMatchesPropagatesCatalogFailure(t *testing.T) {
	want := errors.New("catalog unavailable")
	called := false
	_, err := checkedKnownFailureMatches([]string{"text"}, func() (knownfail.Catalog, error) { return knownfail.Catalog{}, want }, func(string) []knownfail.Entry { called = true; return nil })
	if !errors.Is(err, want) || called {
		t.Fatalf("catalog failure lost: err=%v matcher called=%v", err, called)
	}
}

func TestCheckedKnownFailureMatchesPreservesExactInput(t *testing.T) {
	var got string
	_, err := checkedKnownFailureMatches([]string{"first", "last"}, func() (knownfail.Catalog, error) { return knownfail.Catalog{}, nil }, func(text string) []knownfail.Entry { got = text; return nil })
	if err != nil || got != "first last" {
		t.Fatalf("unexpected matcher input %q: %v", got, err)
	}
}
