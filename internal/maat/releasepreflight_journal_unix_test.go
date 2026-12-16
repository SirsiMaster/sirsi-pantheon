//go:build !windows

package maat

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
)

func TestPinnedReleaseJournalRejectsSymlinkLeaf(t *testing.T) {
	root, digest, j := releaseReviewFixture(t)
	target := filepath.Join(t.TempDir(), "target")
	if err := os.WriteFile(target, []byte("untouched\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, j.Path); err != nil {
		t.Fatal(err)
	}
	if _, err := j.RecordReviewedRelease(root, digest, reviewAttemptOne); err == nil {
		t.Fatal("symlink accepted")
	}
	raw, err := os.ReadFile(target)
	if err != nil || string(raw) != "untouched\n" {
		t.Fatalf("target changed: %q %v", raw, err)
	}
}

func TestPinnedReleaseJournalRejectsReplacement(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.jsonl")
	err := withPinnedReleaseJournal(path, t.TempDir(), func(j *pinnedReleaseJournal) error {
		if _, _, err := j.read(); err != nil {
			return err
		}
		if err := os.Rename(path, path+".prior"); err != nil {
			return err
		}
		if err := os.WriteFile(path, []byte("replacement\n"), 0600); err != nil {
			return err
		}
		return j.append([]byte("should-not-append\n"))
	})
	if err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatalf("replacement accepted: %v", err)
	}
	old, err := os.ReadFile(path + ".prior")
	if err != nil || len(old) != 0 {
		t.Fatalf("old journal changed: %q %v", old, err)
	}
	replacement, err := os.ReadFile(path)
	if err != nil || string(replacement) != "replacement\n" {
		t.Fatalf("replacement changed: %q %v", replacement, err)
	}
}

func TestPinnedReleaseJournalCreatesPrivateJournal(t *testing.T) {
	root, digest, j := releaseReviewFixture(t)
	j.Path = filepath.Join(t.TempDir(), "new", "nested", "journal.jsonl")
	if _, err := j.RecordReviewedRelease(root, digest, reviewAttemptOne); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(j.Path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("mode=%o", info.Mode().Perm())
	}
	if _, err := j.RecordReviewedRelease(root, digest, reviewAttemptOne); err != nil {
		t.Fatalf("replay: %v", err)
	}
}

func TestReleaseDirectoryChainSyncIncludesExistingAncestors(t *testing.T) {
	parent := filepath.Join(t.TempDir(), "already-created", "nested")
	if err := os.MkdirAll(parent, 0700); err != nil {
		t.Fatal(err)
	}
	var seen []string
	if err := syncReleaseDirectoryChain(parent, func(path string) error { seen = append(seen, path); return nil }); err != nil {
		t.Fatal(err)
	}
	if len(seen) < 3 || seen[0] != parent || seen[1] != filepath.Dir(parent) || seen[len(seen)-1] != string(filepath.Separator) {
		t.Fatalf("incomplete chain: %v", seen)
	}
	calls := 0
	if err := syncReleaseDirectoryChain(parent, func(string) error { calls++; return fmt.Errorf("sync failure") }); err == nil || calls != 1 {
		t.Fatalf("failure not propagated: calls=%d err=%v", calls, err)
	}
}

func TestReviewedReleaseRejectsRetryAfterPostAppendReplacement(t *testing.T) {
	for _, parentReplacement := range []bool{false, true} {
		t.Run(fmt.Sprintf("parent-%t", parentReplacement), func(t *testing.T) {
			root, digest, j := releaseReviewFixture(t)
			_, err := j.recordReviewedRelease(root, digest, reviewAttemptOne, func(f *os.File) error {
				if parentReplacement {
					parent := filepath.Dir(j.Path)
					if err := os.Rename(parent, parent+".displaced"); err != nil {
						return err
					}
					if err := os.Mkdir(parent, 0700); err != nil {
						return err
					}
					if err := os.WriteFile(j.Path, nil, 0600); err != nil {
						return err
					}
				} else {
					if err := os.Rename(j.Path, j.Path+".displaced"); err != nil {
						return err
					}
					if err := os.WriteFile(j.Path, nil, 0600); err != nil {
						return err
					}
				}
				return f.Sync()
			})
			if err == nil || !strings.Contains(err.Error(), "outcome may be recorded") {
				t.Fatalf("uncertain write not reported: %v", err)
			}
			if _, err := j.RecordReviewedRelease(root, digest, reviewAttemptOne); err == nil || !strings.Contains(err.Error(), "previously prepared") {
				t.Fatalf("replacement retry accepted: %v", err)
			}
			raw, err := os.ReadFile(j.Path)
			if err != nil || len(raw) != 0 {
				t.Fatalf("replacement journal changed: %q %v", raw, err)
			}
		})
	}
}

func TestReviewedReleaseAliasUsesSameAttemptBinding(t *testing.T) {
	root, digest, j := releaseReviewFixture(t)
	parent := filepath.Dir(j.Path)
	alias := filepath.Join(filepath.Dir(parent), "journal-parent-alias")
	if err := os.Symlink(parent, alias); err != nil {
		t.Fatal(err)
	}
	if _, err := j.RecordReviewedRelease(root, digest, reviewAttemptOne); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(j.Path, j.Path+".displaced"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(j.Path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	aliasJournal := &FileDecisionJournal{Path: filepath.Join(alias, filepath.Base(j.Path)), ReleaseIntentAnchor: j.ReleaseIntentAnchor}
	if _, err := aliasJournal.RecordReviewedRelease(root, digest, reviewAttemptOne); err == nil || !strings.Contains(err.Error(), "previously prepared") {
		t.Fatalf("alias retry accepted replacement: %v", err)
	}
	raw, err := os.ReadFile(j.Path)
	if err != nil || len(raw) != 0 {
		t.Fatalf("replacement changed: %q %v", raw, err)
	}
}

func TestReviewedReleaseRefusesEmptyJournalWithSameIdentity(t *testing.T) {
	root, digest, j := releaseReviewFixture(t)
	if _, err := j.RecordReviewedRelease(root, digest, reviewAttemptOne); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(j.Path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(j.Path, 0); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(j.Path)
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("fixture changed inode: %v", err)
	}
	if _, err := j.RecordReviewedRelease(root, digest, reviewAttemptOne); err == nil || !strings.Contains(err.Error(), "previously prepared") {
		t.Fatalf("empty same-inode retry accepted: %v", err)
	}
	raw, err := os.ReadFile(j.Path)
	if err != nil || len(raw) != 0 {
		t.Fatalf("journal changed: %q %v", raw, err)
	}
}

func TestReviewedReleasePreparedBeforeAppendRequiresReconciliation(t *testing.T) {
	root, digest, j := releaseReviewFixture(t)
	preflight, err := PreflightReleaseContract(root)
	if err != nil {
		t.Fatal(err)
	}
	screen, err := RecordSystemOne(&captureScreen{}, "sirsi maat preflight release", preflight.Verdict)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("sirsi.maat.release-root.v1\x00" + root))
	binding := ReleaseReviewAttempt{Schema: 1, AttemptID: reviewAttemptOne, ReviewDigest: digest, RootBinding: "sha256=" + hex.EncodeToString(sum[:])}
	screen.ReleaseReview = &binding
	if err := normalizeDecision(&screen); err != nil {
		t.Fatal(err)
	}
	if err := withPinnedReleaseJournal(j.Path, j.ReleaseIntentAnchor, func(p *pinnedReleaseJournal) error { return p.bindAttempt(binding, screen, true) }); err != nil {
		t.Fatal(err)
	}
	if _, err := j.RecordReviewedRelease(root, digest, reviewAttemptOne); err == nil || !strings.Contains(err.Error(), "previously prepared") || !strings.Contains(err.Error(), "retain the same attempt ID") {
		t.Fatalf("prepared intent retried: %v", err)
	}
	raw, err := os.ReadFile(j.Path)
	if err != nil || len(raw) != 0 {
		t.Fatalf("journal changed: %q %v", raw, err)
	}
}

func TestReviewedReleaseRetargetedAliasCannotReuseAttempt(t *testing.T) {
	root, digest, j := releaseReviewFixture(t)
	base := t.TempDir()
	alias := filepath.Join(base, "alias")
	if err := os.Symlink(filepath.Dir(j.Path), alias); err != nil {
		t.Fatal(err)
	}
	throughAlias := &FileDecisionJournal{Path: filepath.Join(alias, filepath.Base(j.Path)), ReleaseIntentAnchor: j.ReleaseIntentAnchor}
	if _, err := throughAlias.RecordReviewedRelease(root, digest, reviewAttemptOne); err != nil {
		t.Fatal(err)
	}
	targetB := filepath.Join(base, "other")
	if err := os.Mkdir(targetB, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(alias); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(targetB, alias); err != nil {
		t.Fatal(err)
	}
	if _, err := throughAlias.RecordReviewedRelease(root, digest, reviewAttemptOne); err == nil || !strings.Contains(err.Error(), "previously prepared") {
		t.Fatalf("retargeted alias accepted: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(targetB, filepath.Base(j.Path)))
	if err != nil || len(raw) != 0 {
		t.Fatalf("new journal changed: %q %v", raw, err)
	}
}

func TestReviewedReleaseRejectsAlteredStoredJSONBytes(t *testing.T) {
	for _, variation := range []string{"whitespace", "unknown", "duplicate", "crlf"} {
		t.Run(variation, func(t *testing.T) {
			root, digest, j := releaseReviewFixture(t)
			if _, err := j.RecordReviewedRelease(root, digest, reviewAttemptOne); err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(j.Path)
			if err != nil {
				t.Fatal(err)
			}
			s := string(raw)
			switch variation {
			case "whitespace":
				s = " " + s
			case "unknown":
				s = strings.Replace(s, "{", `{"extra":1,`, 1)
			case "duplicate":
				s = strings.Replace(s, `"kind":"system one screen"`, `"kind":"system one screen","kind":"system one screen"`, 1)
			case "crlf":
				s = strings.TrimSuffix(s, "\n") + "\r\n"
			}
			if s == string(raw) {
				t.Fatal("fixture did not alter bytes")
			}
			if err := os.WriteFile(j.Path, []byte(s), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := j.RecordReviewedRelease(root, digest, reviewAttemptOne); err == nil {
				t.Fatal("altered retained bytes accepted")
			}
			after, err := os.ReadFile(j.Path)
			if err != nil || string(after) != s {
				t.Fatalf("journal changed: %v", err)
			}
		})
	}
}

func TestReviewedReleaseInitializesExternalIntentAnchor(t *testing.T) {
	root, digest, j := releaseReviewFixture(t)
	j.ReleaseIntentAnchor = filepath.Join(t.TempDir(), "new", "anchor")
	if _, err := j.RecordReviewedRelease(root, digest, reviewAttemptOne); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(j.ReleaseIntentAnchor)
	if err != nil || !info.IsDir() {
		t.Fatalf("anchor: %v", err)
	}
	if _, err := j.RecordReviewedRelease(root, digest, reviewAttemptOne); err != nil {
		t.Fatalf("replay: %v", err)
	}
}

func TestReleaseIntentAnchorUsesAccountHome(t *testing.T) {
	got, err := releaseIntentAnchorFromAccount(&user.User{HomeDir: "/fixture/account-home"}, nil)
	if err != nil || got != "/fixture/account-home/.sirsi" {
		t.Fatalf("anchor=%q err=%v", got, err)
	}
	for _, tc := range []struct {
		account *user.User
		err     error
	}{{nil, fmt.Errorf("lookup failed")}, {nil, nil}, {&user.User{HomeDir: "relative"}, nil}} {
		if _, err := releaseIntentAnchorFromAccount(tc.account, tc.err); err == nil {
			t.Fatalf("invalid account accepted: %+v", tc)
		}
	}
}

func TestReviewedReleaseMissingIntentDoesNotInventOne(t *testing.T) {
	root, digest, j := releaseReviewFixture(t)
	if _, err := j.RecordReviewedRelease(root, digest, reviewAttemptOne); err != nil {
		t.Fatal(err)
	}
	intent := filepath.Join(j.ReleaseIntentAnchor, ".sirsi-release-review-intents", reviewAttemptOne+".json")
	if err := os.Remove(intent); err != nil {
		t.Fatal(err)
	}
	if _, err := j.RecordReviewedRelease(root, digest, reviewAttemptOne); err == nil {
		t.Fatal("missing intent accepted")
	}
	if _, err := os.Stat(intent); !os.IsNotExist(err) {
		t.Fatalf("intent recreated: %v", err)
	}
	rows, err := j.Recent(10)
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows=%d err=%v", len(rows), err)
	}
}

func TestReviewedReleaseRejectsIntentSymlink(t *testing.T) {
	root, digest, j := releaseReviewFixture(t)
	if _, err := j.RecordReviewedRelease(root, digest, reviewAttemptOne); err != nil {
		t.Fatal(err)
	}
	intent := filepath.Join(j.ReleaseIntentAnchor, ".sirsi-release-review-intents", reviewAttemptOne+".json")
	if err := os.Remove(intent); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "target")
	if err := os.WriteFile(target, []byte("untouched"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, intent); err != nil {
		t.Fatal(err)
	}
	if _, err := j.RecordReviewedRelease(root, digest, reviewAttemptOne); err == nil {
		t.Fatal("intent symlink accepted")
	}
	raw, err := os.ReadFile(target)
	if err != nil || string(raw) != "untouched" {
		t.Fatalf("target changed: %q %v", raw, err)
	}
}

func TestReviewedReleaseRepairRequiresReconciliationWithoutAppending(t *testing.T) {
	root, digest, j := releaseReviewFixture(t)
	first, err := j.RecordReviewedRelease(root, digest, reviewAttemptOne)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(j.Path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("not-json\n"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	repair, err := j.RepairInvalidRecords()
	if err != nil {
		t.Fatal(err)
	}
	if repair.RemovedCount != 1 || repair.BackupPath == "" {
		t.Fatalf("repair=%+v", repair)
	}
	if _, err := j.RecordReviewedRelease(root, digest, reviewAttemptOne); err == nil || !strings.Contains(err.Error(), "reconcile") {
		t.Fatalf("repair replay unexpectedly accepted: %v", err)
	}
	rows, err := j.Recent(10)
	if err != nil || len(rows) != 1 || rows[0].Evidence != first.Evidence {
		t.Fatalf("rows=%+v err=%v", rows, err)
	}
	if _, err := os.Stat(repair.BackupPath); err != nil {
		t.Fatalf("backup missing: %v", err)
	}
}
