package router

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func dutyThreads() []*Thread {
	foreign := quarThread("foreign", "active", 100*time.Hour)
	foreign.Host = "some-other-host-zz"
	cloud := quarThread("cloud", "active", 100*time.Hour)
	cloud.Host = "cloud-board"
	return []*Thread{
		quarThread("old", "active", 30*time.Hour),  // own, quiet >24h: parked
		quarThread("mid", "active", 3*time.Hour),   // stale but under 24h: left alone (listed as stale)
		quarThread("fresh", "active", time.Minute), // fresh: untouched
		foreign, // other Mac: never touched
		cloud,   // dead cloud host: never touched (Ra-only, deliberate)
		quarThread("done", "closed", 200*time.Hour), // terminal: ignored
	}
}

func runDuty(t *testing.T, root, dir string, at time.Time) {
	t.Helper()
	d := ThreadQuarantineDuty{Now: func() time.Time { return at }, EvidenceDir: dir, Log: func(string, ...any) {}}
	if err := d.Run(root); err != nil {
		t.Fatal(err)
	}
}

func TestThreadQuarantineDutyParksOwnStaleAndSnapshots(t *testing.T) {
	stubWatcher(t, false)
	root := writeThreads(t, dutyThreads()...)
	dir := t.TempDir()
	at := time.Now().UTC().Truncate(time.Second)
	runDuty(t, root, dir, at)

	want := map[string]ThreadStatus{"old": ThreadStatusQuarantined, "mid": ThreadStatusActive, "fresh": ThreadStatusActive,
		"foreign": ThreadStatusActive, "cloud": ThreadStatusActive, "done": ThreadStatusClosed}
	for id, st := range want {
		if got := statusOf(t, root, id).Status; got != st {
			t.Errorf("%s status = %s, want %s", id, got, st)
		}
	}
	if q := statusOf(t, root, "old").Quarantine; q == nil || q.By != "thread-quarantine-duty" {
		t.Errorf("audit note wrong: %+v", q)
	}

	b, err := os.ReadFile(filepath.Join(dir, "stale-threads-"+at.Format("20060102T150405Z")+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var snap StaleSnapshot
	if err := json.Unmarshal(b, &snap); err != nil {
		t.Fatal(err)
	}
	if len(snap.Quarantined) != 1 || snap.Quarantined[0].ThreadID != "old" {
		t.Errorf("snapshot quarantined = %+v", snap.Quarantined)
	}
	stale := map[string]bool{}
	for _, r := range snap.Stale {
		stale[r.ThreadID] = true
	}
	if !stale["mid"] || !stale["foreign"] || !stale["cloud"] || stale["fresh"] || stale["old"] || stale["done"] {
		t.Errorf("snapshot stale set wrong: %v", stale)
	}
}

func TestThreadQuarantineDutyKillSwitch(t *testing.T) {
	stubWatcher(t, false)
	t.Setenv(EnvThreadQuarantineDuty, "0")
	root := writeThreads(t, dutyThreads()...)
	dir := t.TempDir()
	runDuty(t, root, dir, time.Now())
	if got := statusOf(t, root, "old").Status; got != ThreadStatusActive {
		t.Fatalf("kill switch off, but duty parked a thread: %s", got)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("kill switch off, but duty wrote a snapshot: %v", entries)
	}
}

func TestStaleSnapshotsKeepNewest30(t *testing.T) {
	stubWatcher(t, false)
	root := writeThreads(t, dutyThreads()...)
	dir := t.TempDir()
	base := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < 35; i++ {
		name := fmt.Sprintf("stale-threads-%s.json", base.Add(time.Duration(i)*time.Hour).Format("20060102T150405Z"))
		if err := os.WriteFile(filepath.Join(dir, name), []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	other := filepath.Join(dir, "unrelated.json")
	if err := os.WriteFile(other, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	runDuty(t, root, dir, time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)) // newest of 36 snapshots
	entries, _ := os.ReadDir(dir)
	n := 0
	for _, e := range entries {
		if e.Name() != "unrelated.json" {
			n++
		}
	}
	if n != StaleSnapshotKeep {
		t.Fatalf("snapshots kept = %d, want %d", n, StaleSnapshotKeep)
	}
	if _, err := os.Stat(filepath.Join(dir, "stale-threads-20261128T120000Z.json")); err != nil {
		t.Fatal("newest snapshot was pruned")
	}
	if _, err := os.Stat(filepath.Join(dir, "stale-threads-20261001T000000Z.json")); err == nil {
		t.Fatal("oldest snapshot was not pruned")
	}
	if _, err := os.Stat(other); err != nil {
		t.Fatal("pruning touched a file that is not a snapshot")
	}
}
