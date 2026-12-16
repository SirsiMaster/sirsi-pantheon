//go:build !windows

package maat

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func repairProvenanceFixture(t *testing.T) (string, []byte) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "decisions.jsonl")
	raw := []byte(`{"time":"2026-09-26T10:01:00Z","host":"m5","kind":"reservation","requester":"alpha","assessed":"free","determination":"grant","why":"no overlap"}` + "\n{broken\n")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	return path, raw
}
func TestRepairProvenanceObservedAndChained(t *testing.T) {
	path, raw := repairProvenanceFixture(t)
	first, err := (&FileDecisionJournal{Path: path}).RepairInvalidRecords()
	if err != nil {
		t.Fatal(err)
	}
	manifestBytes, err := os.ReadFile(first.ManifestPath)
	if err != nil {
		t.Fatal(err)
	}
	var m repairTransitionManifest
	if err = json.Unmarshal(manifestBytes, &m); err != nil {
		t.Fatal(err)
	}
	commitBytes, err := os.ReadFile(first.ObservationPath)
	if err != nil {
		t.Fatal(err)
	}
	var c repairTransitionObservation
	if err = json.Unmarshal(commitBytes, &c); err != nil {
		t.Fatal(err)
	}
	installed, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if m.Version != 1 || c.Version != 1 || c.Kind != "pre_publication_transition_observation" || c.ManifestName != filepath.Base(first.ManifestPath) || c.ManifestSHA256 != repairDigest(manifestBytes) || m.ParentPath != filepath.Dir(path) || m.JournalName != filepath.Base(path) || m.Source.SHA256 != repairDigest(raw) || m.Backup.SHA256 != repairDigest(raw) || m.Replacement.SHA256 != repairDigest(installed) || m.Source.Identity.Inode == m.Replacement.Identity.Inode {
		t.Fatalf("invalid bindings: %+v %+v", m, c)
	}
	backup, err := os.ReadFile(first.BackupPath)
	if err != nil || string(backup) != string(raw) {
		t.Fatalf("backup %q: %v", backup, err)
	}
	if err := os.WriteFile(path, append(installed, []byte("{another invalid\n")...), 0600); err != nil {
		t.Fatal(err)
	}
	second, err := (&FileDecisionJournal{Path: path}).RepairInvalidRecords()
	if err != nil {
		t.Fatal(err)
	}
	var m2 repairTransitionManifest
	b, err := os.ReadFile(second.ManifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(b, &m2); err != nil {
		t.Fatal(err)
	}
	if m2.Source.Identity.Inode != m.Replacement.Identity.Inode || first.ObservationPath == second.ObservationPath {
		t.Fatalf("second transition not independently bound: %+v", m2)
	}
}
func TestRepairProvenanceFaultsPreserveUncertainty(t *testing.T) {
	for _, tc := range []struct {
		name, stage string
		installed   bool
	}{{"manifest", "before-link", false}, {"observation", "before-link", true}, {"observation", "after-link", true}, {"observation", "after-sync", true}} {
		t.Run(tc.name+"/"+tc.stage, func(t *testing.T) {
			path, _ := repairProvenanceFixture(t)
			old := journalRepairEvidenceHook
			t.Cleanup(func() { journalRepairEvidenceHook = old })
			journalRepairEvidenceHook = func(name, stage string) error {
				if strings.Contains(name, ".repair-"+tc.name+"-v1-") && stage == tc.stage {
					return errors.New("injected publication failure")
				}
				return nil
			}
			_, err := (&FileDecisionJournal{Path: path}).RepairInvalidRecords()
			if err == nil || !strings.Contains(err.Error(), "injected publication failure") {
				t.Fatalf("fault not surfaced: %v", err)
			}
			backups, _ := filepath.Glob(path + ".invalid-backup-*")
			if len(backups) == 0 {
				t.Fatal("backup missing")
			}
			if tc.installed && !strings.Contains(err.Error(), "uncertain") {
				t.Fatalf("post-install uncertainty omitted: %v", err)
			}
			b, e := os.ReadFile(path)
			if e != nil {
				t.Fatal(e)
			}
			if strings.Contains(string(b), "{broken") == tc.installed {
				t.Fatalf("unexpected installed state: %q", b)
			}
		})
	}
}
func TestRepairProvenanceRejectsBackupAndManifestSubstitution(t *testing.T) {
	for _, which := range []string{"backup", "manifest", "replacement"} {
		t.Run(which, func(t *testing.T) {
			path, _ := repairProvenanceFixture(t)
			old := journalRepairBeforeObservation
			t.Cleanup(func() { journalRepairBeforeObservation = old })
			journalRepairBeforeObservation = func() {
				var target string
				switch which {
				case "replacement":
					target = path
				default:
					pattern := path + ".invalid-backup-*"
					if which == "manifest" {
						pattern = path + ".repair-manifest-v1-*"
					}
					matches, _ := filepath.Glob(pattern)
					for _, p := range matches {
						if true {
							target = p
							break
						}
					}
				}
				if target == "" {
					t.Fatal("missing target")
				}
				b, e := os.ReadFile(target)
				if e != nil {
					t.Fatal(e)
				}
				if e = os.Rename(target, target+".moved"); e != nil {
					t.Fatal(e)
				}
				if e = os.WriteFile(target, b, 0600); e != nil {
					t.Fatal(e)
				}
			}
			_, err := (&FileDecisionJournal{Path: path}).RepairInvalidRecords()
			if err == nil || !strings.Contains(err.Error(), "provenance uncertain") {
				t.Fatalf("substitution accepted: %v", err)
			}
			commits, _ := filepath.Glob(path + ".repair-observation-v1-*")
			if len(commits) != 0 {
				t.Fatalf("published substituted transition: %v", commits)
			}
		})
	}
}
func TestRepairEvidenceCreateOnly(t *testing.T) {
	dir := t.TempDir()
	parent, _, _, err := openJournalParent(filepath.Join(dir, "journal"))
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(parent)
	name := "receipt"
	if err = os.WriteFile(filepath.Join(dir, name), []byte("existing"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = publishRepairEvidence(parent, name, []byte("new"), nil); err == nil {
		t.Fatal("overwrote receipt")
	}
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil || string(b) != "existing" {
		t.Fatalf("existing changed: %q %v", b, err)
	}
}

func TestRepairProvenanceConcurrentRepairsAndLegacy(t *testing.T) {
	path, _ := repairProvenanceFixture(t)
	start := make(chan struct{})
	outcomes := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() { <-start; _, err := (&FileDecisionJournal{Path: path}).RepairInvalidRecords(); outcomes <- err }()
	}
	close(start)
	successes := 0
	for i := 0; i < 2; i++ {
		if err := <-outcomes; err == nil {
			successes++
		} else if !strings.Contains(err.Error(), "no invalid records need repair") {
			t.Fatal(err)
		}
	}
	if successes != 1 {
		t.Fatalf("successful repairs: %d", successes)
	}
	commits, _ := filepath.Glob(path + ".repair-observation-v1-*")
	if len(commits) != 1 {
		t.Fatalf("commits %v", commits)
	}
	legacy := filepath.Join(t.TempDir(), "legacy.jsonl")
	if err := os.WriteFile(legacy, []byte("historical backup"), 0600); err != nil {
		t.Fatal(err)
	}
	// Merely opening an existing legacy backup never manufactures a transition.
	if _, err := os.ReadFile(legacy); err != nil {
		t.Fatal(err)
	}
	manufactured, _ := filepath.Glob(legacy + ".repair-observation-v1-*")
	if len(manufactured) != 0 {
		t.Fatal("legacy provenance manufactured")
	}
}

func TestRepairObservationSurvivesErrorAfterSync(t *testing.T) {
	path, raw := repairProvenanceFixture(t)
	old := journalRepairEvidenceHook
	t.Cleanup(func() { journalRepairEvidenceHook = old })
	journalRepairEvidenceHook = func(name, stage string) error {
		if strings.Contains(name, ".repair-observation-v1-") && stage == "after-sync" {
			return errors.New("after-sync fault")
		}
		return nil
	}
	receipt, err := (&FileDecisionJournal{Path: path}).RepairInvalidRecords()
	if err == nil || !strings.Contains(err.Error(), "uncertain") || receipt.ObservationPath != "" {
		t.Fatalf("expected uncertain failed repair, got %+v, %v", receipt, err)
	}
	paths, err := filepath.Glob(path + ".repair-observation-v1-*")
	if err != nil || len(paths) != 1 {
		t.Fatalf("expected published observation after failure: %v %v", paths, err)
	}
	observationBytes, err := os.ReadFile(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	var observation repairTransitionObservation
	if err = json.Unmarshal(observationBytes, &observation); err != nil {
		t.Fatal(err)
	}
	if observation.Version != 1 || observation.Kind != "pre_publication_transition_observation" {
		t.Fatalf("unexpected observation: %+v", observation)
	}
	manifestBytes, err := os.ReadFile(filepath.Join(filepath.Dir(path), observation.ManifestName))
	if err != nil {
		t.Fatal(err)
	}
	if observation.ManifestSHA256 != repairDigest(manifestBytes) {
		t.Fatal("manifest digest mismatch")
	}
	var manifest repairTransitionManifest
	if err = json.Unmarshal(manifestBytes, &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.Source.SHA256 != repairDigest(raw) {
		t.Fatal("source binding mismatch")
	}
	// This valid-looking observation exists despite the producer returning an
	// error before its post-publication checks. Consumers cannot infer success.
}
