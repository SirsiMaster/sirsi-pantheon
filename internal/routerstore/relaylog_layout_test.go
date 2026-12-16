package routerstore

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func withSmallCap(t *testing.T, n int64) {
	t.Helper()
	old := relayLogMax
	relayLogMax = n
	t.Cleanup(func() { relayLogMax = old })
}

// The M5 system daemon keeps router-relay.log beside its spool dir, not under
// the user's home.
func TestOpenRelayLogCapsDaemonLayoutBesideSpool(t *testing.T) {
	withSmallCap(t, 10_000)
	root, home := t.TempDir(), t.TempDir()
	spool := filepath.Join(root, "relay")
	p := filepath.Join(root, "router-relay.log")
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	w, note := OpenRelayLog(f, RelayLogCandidates(home, spool)...)
	if !strings.Contains(note, "10000") && !strings.Contains(note, "capped") {
		t.Errorf("startup note must state the cap, got %q", note)
	}
	for i := 0; i < 500; i++ {
		_, _ = fmt.Fprintf(w, "line-%05d %s\n", i, strings.Repeat("x", 90))
	}
	if st, _ := os.Stat(p); st.Size() > 10_000 {
		t.Fatalf("daemon-layout log not capped: %d bytes", st.Size())
	}
	if _, err := os.Stat(p + ".1"); err != nil {
		t.Fatalf("no previous generation: %v", err)
	}
}

func TestOpenRelayLogWarnsWhenRegularFileMatchesNoCandidate(t *testing.T) {
	f, err := os.OpenFile(filepath.Join(t.TempDir(), "elsewhere.log"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	_, note := OpenRelayLog(f, RelayLogCandidates(t.TempDir(), filepath.Join(t.TempDir(), "relay"))...)
	if !strings.Contains(note, "uncapped") {
		t.Fatalf("want an uncapped warning, got %q", note)
	}
}

// A log already many times over the cap (the M5's is 5.3 GB) must not be copied
// whole: .1 keeps at most the cap, from a whole line, ending at the newest old line.
func TestRotateOversizedLogBoundsCopyToCap(t *testing.T) {
	f, p := openAppend(t)
	const max = 10_000
	var old bytes.Buffer
	for i := 0; i < 5000; i++ { // ~500 KB, 50x the cap
		fmt.Fprintf(&old, "old-%05d %s\n", i, strings.Repeat("y", 90))
	}
	if err := os.WriteFile(p, old.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	w := NewCappedLog(f, p, max)
	_, _ = w.Write([]byte("fresh line\n"))
	prev, err := os.ReadFile(p + ".1")
	if err != nil {
		t.Fatal(err)
	}
	if len(prev) > max {
		t.Fatalf(".1 is %d bytes, over the %d cap", len(prev), max)
	}
	if !strings.HasPrefix(string(prev), "old-") {
		t.Fatalf(".1 must start on a whole line, starts %q", prev[:20])
	}
	if !strings.Contains(string(prev), "old-04999") {
		t.Fatal(".1 lost the newest old line")
	}
	if cur, _ := os.ReadFile(p); string(cur) != "fresh line\n" {
		t.Fatalf("live log should hold only the new line, got %d bytes", len(cur))
	}
}
