//go:build unix

package router

import (
	"bytes"
	"log"
	"strings"
	"testing"
)

// The FIRST good attestation is a state change (nothing -> authorized) and logs its one line, but it
// must not pulse kick: kick is for a backlog held by a lost authority, and a first success has none
// (the start-up pass already ran). Later changes keep one line each, and regaining still kicks.
func TestLaneAuthLogsFirstAttestationWithoutKick(t *testing.T) {
	scratchHome(t)
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(prev)
	lines := func() int { return strings.Count(buf.String(), "\n") }

	a := newLaneAuth("first-agent")
	a.observe(attMatch, nil)
	if n := lines(); n != 1 || !strings.Contains(buf.String(), "lane-pin attested (enforced, match)") {
		t.Fatalf("first good attestation must log exactly one attested line, got %d:\n%s", n, buf.String())
	}
	if len(a.kick) != 0 {
		t.Fatal("first success pulsed kick: it could double-trigger a dispatch pass")
	}
	a.observe(attMatch, nil)
	if n := lines(); n != 1 {
		t.Fatalf("a repeated good attestation logged again (%d lines)", n)
	}
	a.observe(nil, errUnreachable)
	a.observe(nil, errUnreachable)
	if n := lines(); n != 2 || !strings.Contains(buf.String(), "HELD: no attestation: Wait failed") {
		t.Fatalf("a hold logs once, got %d lines:\n%s", n, buf.String())
	}
	a.observe(attMatch, nil)
	if n := lines(); n != 3 {
		t.Fatalf("regaining logs once, got %d lines:\n%s", n, buf.String())
	}
	if len(a.kick) != 1 {
		t.Fatal("regaining authority after a hold must still kick")
	}
}
