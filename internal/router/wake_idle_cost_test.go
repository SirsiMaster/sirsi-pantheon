package router

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A wake loop asks whether its lane is attended on every pass. After the first
// yes it must reread one thread, not list them all, and still answer from fresh
// data.
func TestAttendedProbeRereadsOneThread(t *testing.T) {
	counter, root := liveThreadFixture(t)
	for i := 0; i < 5; i++ {
		if !AttendedSessionLive(root, "lane-a") {
			t.Fatal("lane-a has a fresh attended session")
		}
	}
	if n := counter.live.Load(); n != 1 {
		t.Fatalf("live-list reads = %d over 5 asks, want 1", n)
	}

	// A second session takes over when the remembered one closes.
	now := time.Now().UTC()
	if _, err := RegisterThread(root, &Thread{ThreadID: "thr-next", AgentID: "lane-a", Surface: "claude",
		Status: ThreadStatusActive, SessionID: "s4", StartedAt: now, LastSeenAt: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := CloseThread(root, "thr-live"); err != nil {
		t.Fatal(err)
	}
	if !AttendedSessionLive(root, "lane-a") {
		t.Fatal("the second session still attends lane-a")
	}

	// With none left the answer is no, at once.
	if _, err := CloseThread(root, "thr-next"); err != nil {
		t.Fatal(err)
	}
	if AttendedSessionLive(root, "lane-a") {
		t.Fatal("no attended session is left on lane-a")
	}
}

func TestTickOffsetIsFixedAndWithinInterval(t *testing.T) {
	seen := map[time.Duration]bool{}
	for _, id := range []string{"lane-a", "lane-b", "lane-c", "lane-d"} {
		d := tickOffset(id, time.Minute)
		if d <= 0 || d > time.Minute {
			t.Fatalf("%s: offset %s outside (0, 1m]", id, d)
		}
		if d != tickOffset(id, time.Minute) {
			t.Fatalf("%s: offset changes between calls", id)
		}
		seen[d] = true
	}
	if len(seen) != 4 {
		t.Fatalf("lanes share an offset: %v", seen)
	}
	if d := tickOffset("lane-a", 1); d != 1 {
		t.Fatalf("smallest interval: offset %s", d)
	}
}

// An unchanged transcript is not read again; a changed one is.
func TestWaitingCardsRereadsOnlyChangedTranscripts(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".claude", "projects", "p")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "s1.jsonl")
	now := time.Now().UTC()
	line := `{"type":"assistant","timestamp":"` + now.Add(-time.Hour).Format(time.RFC3339) +
		`","message":{"id":"m1","content":[{"type":"tool_use","id":"card1","name":"AskUserQuestion"}]}}` + "\n"
	if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	read := map[string]tailRead{}
	if got := waitingCards(home, now, read); got["s1"].id != "card1" {
		t.Fatalf("cards = %v", got)
	}
	// Same size and time: the remembered answer stands, so nothing was reread.
	read[path] = tailRead{size: read[path].size, mod: read[path].mod, id: "remembered", since: read[path].since}
	if got := waitingCards(home, now, read); got["s1"].id != "remembered" {
		t.Fatalf("unchanged file was read again: %v", got)
	}
	// The card is answered: the file grows and is read again.
	answer := `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"card1"}]}}` + "\n"
	if err := os.WriteFile(path, []byte(line+answer), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := waitingCards(home, now, read); len(got) != 0 {
		t.Fatalf("answered card still reported: %v", got)
	}
}
