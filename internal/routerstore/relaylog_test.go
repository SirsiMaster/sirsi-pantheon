package routerstore

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// openAppend mimics launchd: the file is opened O_APPEND by the "holder".
func openAppend(t *testing.T) (*os.File, string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "relay.log")
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f, p
}

func writeLines(w *CappedLog, n int) {
	for i := 0; i < n; i++ {
		_, _ = fmt.Fprintf(w, "line-%05d %s\n", i, strings.Repeat("x", 90))
	}
}

func TestCappedLogRotatesInPlaceKeepingNewest(t *testing.T) {
	f, p := openAppend(t)
	const max = 10_000
	w := NewCappedLog(f, p, max)
	writeLines(w, 500) // ~50 KB through a 10 KB cap
	st, _ := os.Stat(p)
	if st.Size() > max {
		t.Fatalf("cap not enforced: size %d > %d", st.Size(), max)
	}
	cur, _ := os.ReadFile(p)
	if !strings.Contains(string(cur), "line-00499") {
		t.Fatal("newest line lost")
	}
	prev, err := os.ReadFile(p + ".1")
	if err != nil || len(prev) == 0 {
		t.Fatalf("previous generation missing: %v", err)
	}
	if _, err := os.Stat(p + ".2"); err == nil {
		t.Fatal("only one previous generation may be kept")
	}
	// The holder's descriptor still writes to the live path (no rename).
	if _, err := f.Write([]byte("after\n")); err != nil {
		t.Fatal(err)
	}
	if cur, _ = os.ReadFile(p); !strings.HasSuffix(string(cur), "after\n") {
		t.Fatal("holder fd no longer writes to the live file")
	}
}

// Negative control: with the cap disabled the same workload blows past it.
func TestCappedLogNegativeControlCapDisabled(t *testing.T) {
	f, p := openAppend(t)
	w := NewCappedLog(f, p, 0)
	writeLines(w, 500)
	st, _ := os.Stat(p)
	if st.Size() <= 10_000 {
		t.Fatalf("control invalid: uncapped file only %d bytes", st.Size())
	}
	if _, err := os.Stat(p + ".1"); err == nil {
		t.Fatal("control invalid: rotation happened with the cap disabled")
	}
}

func TestCappedLogConcurrentWrites(t *testing.T) {
	f, p := openAppend(t)
	w := NewCappedLog(f, p, 20_000)
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() { defer wg.Done(); writeLines(w, 300) }()
	}
	wg.Wait()
	if st, _ := os.Stat(p); st.Size() > 20_000 {
		t.Fatalf("size %d over cap", st.Size())
	}
}

func TestCappedLogNeverFailsWrites(t *testing.T) {
	f, p := openAppend(t)
	w := NewCappedLog(f, p, 100)
	_ = os.Remove(p) // rotation source vanishes
	_ = f.Close()    // and the file is closed
	if n, err := w.Write([]byte(strings.Repeat("y", 500))); err != nil || n != 500 {
		t.Fatalf("Write must swallow logging errors: n=%d err=%v", n, err)
	}
}

func newLoggedRelay(buf *strings.Builder) *Relay {
	return &Relay{Log: slog.New(slog.NewTextHandler(buf, nil))}
}

func TestForwardSuccessesAggregatedErrorsAndSlowStayIndividual(t *testing.T) {
	var buf strings.Builder
	rl := newLoggedRelay(&buf)
	for i := 0; i < 100; i++ {
		rl.logForward("lane-a", "SendGuarded", fmt.Sprint(i), 200, time.Millisecond)
	}
	rl.logForward("lane-a", "Get", "e1", 500, time.Millisecond)
	rl.logForward("lane-a", "Get", "e2", 403, time.Millisecond)
	rl.logForward("lane-a", "Inbox", "slow1", 200, relaySlowForward)
	if n := strings.Count(buf.String(), `relay: forwarded"`); n != 3 {
		t.Fatalf("want 3 individual lines (500, 403, slow), got %d:\n%s", n, buf.String())
	}
	if strings.Contains(buf.String(), "id=7 ") {
		t.Fatal("routine success logged individually")
	}
	rl.flushForwardSummary()
	out := buf.String()
	if strings.Count(out, "relay: forwarded summary") != 1 || !strings.Contains(out, "count=100") || !strings.Contains(out, "SendGuarded=100") {
		t.Fatalf("want one summary with count=100:\n%s", out)
	}
	rl.flushForwardSummary() // empty tally logs nothing
	if strings.Count(buf.String(), "summary") != 1 {
		t.Fatal("empty tally must not log")
	}
}
