package supervision

import "testing"

// Third suppression guard: a live watcher process keeps a lane from being
// escalated as stopped even when the thread registry shows no active thread.
func TestUnroutableLaneWithLiveWatcherProcessIsNotEscalated(t *testing.T) {
	states := map[string]LaneState{"claude-deck": StateUnroutable}
	lane := escLaneThreads("claude-deck", 3, 0, 0, 0, false)

	// Control: no threads, no watcher process -> still escalates.
	if got := Escalations([]LaneInput{lane}, states); len(got) != 1 {
		t.Fatalf("control: stopped lane must escalate, got %d", len(got))
	}
	lane.WatcherAlive = true
	if got := Escalations([]LaneInput{lane}, states); len(got) != 0 {
		t.Fatalf("a live watcher process means the lane is running, got %d escalation(s)", len(got))
	}
}
