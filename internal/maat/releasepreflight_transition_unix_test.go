//go:build !windows

package maat

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

type transitionFixture struct {
	j                     *FileDecisionJournal
	receipt               JournalRepairReceipt
	observation, manifest []byte
	intent                releaseIntent
	intentPath            string
}

func newTransitionFixture(t *testing.T) transitionFixture {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	anchor, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	j := &FileDecisionJournal{Path: filepath.Join(dir, "journal.jsonl"), ReleaseIntentAnchor: anchor}
	p := syntheticCredentialObservation(t, "")
	_, err = j.recordReviewedCredentials(p.ReviewDigest, reviewAttemptOne, func() (ReleaseCredentialPreflight, error) { return p, nil }, func(f *os.File) error { return f.Sync() })
	if err != nil {
		t.Fatal(err)
	}
	intentPath := filepath.Join(anchor, ".sirsi-release-review-intents", reviewAttemptOne+".json")
	raw, err := os.ReadFile(intentPath)
	if err != nil {
		t.Fatal(err)
	}
	var intent releaseIntent
	if err = json.Unmarshal(raw, &intent); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(j.Path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.WriteString("{broken\n"); err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	receipt, err := j.RepairInvalidRecords()
	if err != nil {
		t.Fatal(err)
	}
	obs, err := os.ReadFile(receipt.ObservationPath)
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := os.ReadFile(receipt.ManifestPath)
	if err != nil {
		t.Fatal(err)
	}
	return transitionFixture{j, receipt, obs, manifest, intent, intentPath}
}

func (f transitionFixture) check() error {
	return withPinnedReleaseJournalMode(f.j.Path, f.j.ReleaseIntentAnchor, false, func(p *pinnedReleaseJournal) error {
		return p.verifyRepairTransitionForIntent(f.intent, filepath.Base(f.receipt.ObservationPath), f.observation, f.manifest)
	})
}

func TestReleaseTransitionRealRepairAndTail(t *testing.T) {
	f := newTransitionFixture(t)
	if err := f.check(); err != nil {
		t.Fatal(err)
	}
	if err := f.j.Append(lockTestDecision(5)); err != nil {
		t.Fatal(err)
	}
	if err := f.check(); err != nil {
		t.Fatal(err)
	}
}

func TestReleaseTransitionRejectsMutations(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*testing.T, *transitionFixture)
	}{
		{"observation retained bytes", func(t *testing.T, f *transitionFixture) { f.observation = append(f.observation, ' ') }},
		{"manifest retained bytes", func(t *testing.T, f *transitionFixture) { f.manifest = append(f.manifest, ' ') }},
		{"observation file", func(t *testing.T, f *transitionFixture) { writeTransition(t, f.receipt.ObservationPath, []byte("{}")) }},
		{"manifest file", func(t *testing.T, f *transitionFixture) { writeTransition(t, f.receipt.ManifestPath, []byte("{}")) }},
		{"manifest source digest", func(t *testing.T, f *transitionFixture) {
			editTransitionManifest(t, f, func(m *repairTransitionManifest) { m.Source.SHA256 = "sha256:bad" })
		}},
		{"manifest parent", func(t *testing.T, f *transitionFixture) {
			editTransitionManifest(t, f, func(m *repairTransitionManifest) { m.Parent.Inode++ })
		}},
		{"manifest partition count", func(t *testing.T, f *transitionFixture) {
			editTransitionManifest(t, f, func(m *repairTransitionManifest) { m.RemovedCount++ })
		}},
		{"manifest replacement digest", func(t *testing.T, f *transitionFixture) {
			editTransitionManifest(t, f, func(m *repairTransitionManifest) { m.Replacement.SHA256 = "sha256:bad" })
		}},
		{"intent symlink", func(t *testing.T, f *transitionFixture) {
			if e := os.Rename(f.intentPath, f.intentPath+".old"); e != nil {
				t.Fatal(e)
			}
			if e := os.Symlink(f.intentPath+".old", f.intentPath); e != nil {
				t.Fatal(e)
			}
		}},
		{"anchor symlink", func(t *testing.T, f *transitionFixture) {
			alias := filepath.Join(t.TempDir(), "anchor")
			if e := os.Symlink(f.j.ReleaseIntentAnchor, alias); e != nil {
				t.Fatal(e)
			}
			f.j.ReleaseIntentAnchor = alias
		}},
		{"backup bytes", func(t *testing.T, f *transitionFixture) { writeTransition(t, f.receipt.BackupPath, []byte("bad")) }},
		{"backup hardlink", func(t *testing.T, f *transitionFixture) {
			if err := os.Link(f.receipt.BackupPath, f.receipt.BackupPath+".link"); err != nil {
				t.Fatal(err)
			}
		}},
		{"backup symlink", func(t *testing.T, f *transitionFixture) {
			if err := os.Rename(f.receipt.BackupPath, f.receipt.BackupPath+".old"); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(f.receipt.BackupPath+".old", f.receipt.BackupPath); err != nil {
				t.Fatal(err)
			}
		}},
		{"replacement inode", func(t *testing.T, f *transitionFixture) {
			b, e := os.ReadFile(f.j.Path)
			if e != nil {
				t.Fatal(e)
			}
			if e = os.Rename(f.j.Path, f.j.Path+".old"); e != nil {
				t.Fatal(e)
			}
			writeTransition(t, f.j.Path, b)
		}},
		{"replacement prefix", func(t *testing.T, f *transitionFixture) {
			b, e := os.ReadFile(f.j.Path)
			if e != nil {
				t.Fatal(e)
			}
			b[1] ^= 1
			writeTransition(t, f.j.Path, b)
		}},
		{"malformed tail", func(t *testing.T, f *transitionFixture) { appendTransition(t, f.j.Path, []byte("{bad\n")) }},
		{"duplicate JSON key", func(t *testing.T, f *transitionFixture) {
			appendTransition(t, f.j.Path, []byte(`{"time":"2026-09-26T10:01:00Z","host":"m5","host":"m1","kind":"reservation","requester":"alpha","assessed":"free","determination":"grant","why":"ok"}`+"\n"))
		}},
		{"case-folded JSON key", func(t *testing.T, f *transitionFixture) {
			appendTransition(t, f.j.Path, []byte(`{"time":"2026-09-26T10:01:00Z","host":"m5","Host":"m1","kind":"reservation","requester":"alpha","assessed":"free","determination":"grant","why":"ok"}`+"\n"))
		}},
		{"incomplete tail", func(t *testing.T, f *transitionFixture) { appendTransition(t, f.j.Path, []byte("{")) }},
		{"duplicate attempt", func(t *testing.T, f *transitionFixture) {
			b, e := os.ReadFile(f.intentPath)
			if e != nil {
				t.Fatal(e)
			}
			var intent releaseIntent
			if e = json.Unmarshal(b, &intent); e != nil {
				t.Fatal(e)
			}
			appendTransition(t, f.j.Path, append(intent.DecisionBytes, '\n'))
		}},
		{"legacy intent", func(t *testing.T, f *transitionFixture) {
			editTransitionIntent(t, f, func(i *releaseIntent) { i.Schema = 1; i.DecisionBytes = nil })
		}},
		{"wrong source inode", func(t *testing.T, f *transitionFixture) {
			editTransitionIntent(t, f, func(i *releaseIntent) { i.JournalInode++ })
		}},
		{"intent hardlink", func(t *testing.T, f *transitionFixture) {
			if err := os.Link(f.intentPath, f.intentPath+".link"); err != nil {
				t.Fatal(err)
			}
		}},
		{"attempt mismatch", func(t *testing.T, f *transitionFixture) { f.intent.Attempt.ReviewDigest = "sha256=" + repeatHex('a') }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newTransitionFixture(t)
			tt.mutate(t, &f)
			if err := f.check(); err == nil {
				t.Fatal("mutation accepted")
			}
		})
	}
}

func TestTransitionUniqueJSONUnicodeFold(t *testing.T) {
	if transitionUniqueJSON([]byte(`{"k":1,"\u212a":2}`)) {
		t.Fatal("Unicode case-folded aliases accepted")
	}
	if !transitionUniqueJSON([]byte(`{"k":1,"z":2}`)) {
		t.Fatal("distinct object keys rejected")
	}
}

func writeTransition(t *testing.T, path string, b []byte) {
	t.Helper()
	if err := os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
}
func appendTransition(t *testing.T, path string, b []byte) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.Write(b); err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
}
func editTransitionIntent(t *testing.T, f *transitionFixture, edit func(*releaseIntent)) {
	t.Helper()
	b, e := os.ReadFile(f.intentPath)
	if e != nil {
		t.Fatal(e)
	}
	var intent releaseIntent
	if e = json.Unmarshal(b, &intent); e != nil {
		t.Fatal(e)
	}
	edit(&intent)
	b, e = json.Marshal(intent)
	if e != nil {
		t.Fatal(e)
	}
	writeTransition(t, f.intentPath, bytes.Clone(append(b, '\n')))
}

func editTransitionManifest(t *testing.T, f *transitionFixture, edit func(*repairTransitionManifest)) {
	t.Helper()
	var m repairTransitionManifest
	if err := json.Unmarshal(f.manifest, &m); err != nil {
		t.Fatal(err)
	}
	edit(&m)
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	f.manifest = b
	writeTransition(t, f.receipt.ManifestPath, b)
	var o repairTransitionObservation
	if err = json.Unmarshal(f.observation, &o); err != nil {
		t.Fatal(err)
	}
	o.ManifestSHA256 = repairDigest(b)
	b, err = json.Marshal(o)
	if err != nil {
		t.Fatal(err)
	}
	f.observation = b
	writeTransition(t, f.receipt.ObservationPath, b)
}
