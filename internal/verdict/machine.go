package verdict

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// Snapshot is one measurement of a machine: the size of every top-level
// folder in $HOME outside the user's personal folders. Comparing snapshots is
// how Anubis learns where a machine's disk goes over time.
type Snapshot struct {
	Taken time.Time        `json:"taken"`
	Sizes map[string]int64 `json:"sizes"` // "~/name" -> bytes
}

// Change is how much one folder grew (negative: shrank) between snapshots.
type Change struct {
	Path  string `json:"path"`
	Bytes int64  `json:"bytes"`
	Delta int64  `json:"delta"`
}

// TakeSnapshot measures home with size (cleaner.DirSize in production).
// Symlinks and personal folders are skipped.
func TakeSnapshot(home string, size func(string) int64, now time.Time) (Snapshot, error) {
	entries, err := os.ReadDir(home)
	if err != nil {
		return Snapshot{}, fmt.Errorf("read home: %w", err)
	}
	s := Snapshot{Taken: now.UTC(), Sizes: map[string]int64{}}
	for _, e := range entries {
		norm := "~/" + e.Name()
		if !e.IsDir() || e.Type()&os.ModeSymlink != 0 || isPersonal(norm) {
			continue
		}
		s.Sizes[norm] = size(filepath.Join(home, e.Name()))
	}
	return s, nil
}

func isPersonal(norm string) bool {
	for _, dir := range personal {
		if under(norm, "~/"+dir) {
			return true
		}
	}
	return false
}

// Growth lists every folder in cur by growth since prev, largest first.
// A folder new since prev counts its whole size as growth.
func Growth(prev, cur Snapshot) []Change {
	out := make([]Change, 0, len(cur.Sizes))
	for p, b := range cur.Sizes {
		out = append(out, Change{Path: p, Bytes: b, Delta: b - prev.Sizes[p]})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Delta != out[j].Delta {
			return out[i].Delta > out[j].Delta
		}
		return out[i].Path < out[j].Path
	})
	return out
}

// SnapshotDir is ~/.config/anubis/learned/snapshots.
func SnapshotDir(home string) string {
	return filepath.Join(home, ".config", "anubis", "learned", "snapshots")
}

// SaveSnapshot writes s into dir, named by its time.
func SaveSnapshot(dir string, s Snapshot) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create snapshot dir: %w", err)
	}
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, s.Taken.Format("20060102T150405Z")+".json"), data, 0o600)
}

// LatestSnapshot returns the newest saved snapshot, or nil when none exists.
func LatestSnapshot(dir string) (*Snapshot, error) {
	matches, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil || len(matches) == 0 {
		return nil, err
	}
	sort.Strings(matches) // names are UTC timestamps: lexical = chronological
	data, err := os.ReadFile(matches[len(matches)-1])
	if err != nil {
		return nil, err
	}
	var s Snapshot
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, fmt.Errorf("parse snapshot: %w", err)
	}
	return &s, nil
}
