//go:build !windows

package maat

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"sync"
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

func TestRecoverPreparedReleaseRealFiles(t *testing.T) {
	root, digest, j := releaseReviewFixture(t)
	pre, err := PreflightReleaseContract(root)
	if err != nil {
		t.Fatal(err)
	}
	d, err := RecordSystemOne(&captureScreen{}, "sirsi maat preflight release", pre.Verdict)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("sirsi.maat.release-root.v1\x00" + root))
	b := ReleaseReviewAttempt{Schema: 1, AttemptID: reviewAttemptOne, ReviewDigest: digest, RootBinding: "sha256=" + hex.EncodeToString(sum[:])}
	d.ReleaseReview = &b
	if err := normalizeDecision(&d); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	if err := withPinnedReleaseJournal(j.Path, j.ReleaseIntentAnchor, func(p *pinnedReleaseJournal) error { return p.bindAttempt(b, d, true) }); err != nil {
		t.Fatal(err)
	}
	if _, err := j.RecoverPreparedCredentialsIntent(digest, reviewAttemptOne); err == nil {
		t.Fatal("source intent accepted in credential domain")
	}
	intent := filepath.Join(j.ReleaseIntentAnchor, ".sirsi-release-review-intents", reviewAttemptOne+".json")
	before, err := os.ReadFile(intent)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("tamper", func(t *testing.T) {
		altered := append([]byte(nil), raw...)
		altered = append(altered, ' ')
		if _, err := j.RecoverPreparedRelease(root, digest, reviewAttemptOne, altered); err == nil {
			t.Fatal("tampered bytes accepted")
		}
	})
	t.Run("different canonical decision", func(t *testing.T) {
		altered := d
		altered.Why += " changed"
		other, err := json.Marshal(altered)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := j.RecoverPreparedRelease(root, digest, reviewAttemptOne, other); err == nil {
			t.Fatal("different decision accepted")
		}
	})
	t.Run("sidecar tamper", func(t *testing.T) {
		bad := append([]byte(nil), before...)
		bad[len(bad)-2] ^= 1
		if err := os.WriteFile(intent, bad, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := j.RecoverPreparedReleaseIntent(root, digest, reviewAttemptOne); err == nil {
			t.Fatal("altered intent accepted")
		}
		if err := os.WriteFile(intent, before, 0600); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("journal replacement", func(t *testing.T) {
		old := j.Path + ".saved"
		if err := os.Rename(j.Path, old); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(j.Path, nil, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := j.RecoverPreparedReleaseIntent(root, digest, reviewAttemptOne); err == nil {
			t.Fatal("replacement accepted")
		}
		if err := os.Remove(j.Path); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(old, j.Path); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("partial append", func(t *testing.T) {
		if err := os.WriteFile(j.Path, []byte("{partial"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := j.RecoverPreparedReleaseIntent(root, digest, reviewAttemptOne); err == nil {
			t.Fatal("partial tail accepted")
		}
		if err := os.WriteFile(j.Path, nil, 0600); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("concurrent", func(t *testing.T) {
		var wg sync.WaitGroup
		errs := make(chan error, 8)
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, err := j.RecoverPreparedRelease(root, digest, reviewAttemptOne, raw)
				errs <- err
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatal(err)
			}
		}
	})
	after, err := os.ReadFile(intent)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("intent changed", err)
	}
	rows, err := j.Recent(10)
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows=%d err=%v", len(rows), err)
	}
}

func TestRecoveryProcessHelper(t *testing.T) {
	mode := os.Getenv("MAAT_RECOVERY_HELPER")
	if mode == "" {
		return
	}
	root, digest := os.Getenv("MAAT_TEST_ROOT"), os.Getenv("MAAT_TEST_DIGEST")
	j := &FileDecisionJournal{Path: os.Getenv("MAAT_TEST_JOURNAL"), ReleaseIntentAnchor: os.Getenv("MAAT_TEST_ANCHOR")}
	if mode == "credential-recover" {
		if _, err := j.RecoverPreparedCredentialsIntent(digest, reviewAttemptOne); err != nil {
			t.Fatal(err)
		}
		return
	}
	if mode == "credential-prepare" {
		p := syntheticCredentialObservation(t, "")
		sum := sha256.Sum256([]byte("sirsi.maat.credential-observation.v1"))
		_, err := j.recordReviewedObservationWithHook(digest, reviewAttemptOne, "sha256="+hex.EncodeToString(sum[:]), "sirsi maat preflight credentials", func() (string, MaatVerdict, error) { return p.ReviewDigest, p.Verdict, nil }, func(rows []Decision, d Decision) error { return verifyReviewScreen(rows, d, "", digest, true) }, func(f *os.File) error { return f.Sync() }, func() { os.Exit(42) })
		t.Fatalf("credential prepare not interrupted: %v", err)
	}
	if mode == "recover" {
		if _, err := j.RecoverPreparedReleaseIntent(root, digest, reviewAttemptOne); err != nil {
			t.Fatal(err)
		}
		return
	}
	sum := sha256.Sum256([]byte("sirsi.maat.release-root.v1\x00" + root))
	_, err := j.recordReviewedObservationWithHook(digest, reviewAttemptOne, "sha256="+hex.EncodeToString(sum[:]), "sirsi maat preflight release", func() (string, MaatVerdict, error) {
		p, e := PreflightReleaseContract(root)
		return p.ReviewDigest, p.Verdict, e
	}, func(rows []Decision, d Decision) error { return verifyReviewScreen(rows, d, root, digest, false) }, func(f *os.File) error { return f.Sync() }, func() { os.Exit(42) })
	t.Fatalf("did not interrupt after preparation: %v", err)
}

func TestRecoverPreparedReleaseCrossProcess(t *testing.T) {
	root, digest, j := releaseReviewFixture(t)
	helper := func(mode string) *exec.Cmd {
		c := exec.Command(os.Args[0], "-test.run=^TestRecoveryProcessHelper$")
		c.Env = append(os.Environ(), "MAAT_RECOVERY_HELPER="+mode, "MAAT_TEST_ROOT="+root, "MAAT_TEST_DIGEST="+digest, "MAAT_TEST_JOURNAL="+j.Path, "MAAT_TEST_ANCHOR="+j.ReleaseIntentAnchor)
		return c
	}
	c := helper("prepare")
	err := c.Run()
	if e, ok := err.(*exec.ExitError); !ok || e.ExitCode() != 42 {
		t.Fatalf("prepare exit: %v", err)
	}
	raw, err := os.ReadFile(j.Path)
	if err != nil || len(raw) != 0 {
		t.Fatalf("interrupted journal=%q err=%v", raw, err)
	}
	const n = 4
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out, err := helper("recover").CombinedOutput()
			if err != nil {
				errs <- fmt.Errorf("%w: %s", err, out)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	rows, err := j.Recent(10)
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows %d: %v", len(rows), err)
	}
}

func TestRecoveryLegacyAndMissingJournal(t *testing.T) {
	root, digest, j := releaseReviewFixture(t)
	if _, err := j.RecoverPreparedReleaseIntent(root, digest, reviewAttemptOne); err == nil {
		t.Fatal("missing journal accepted")
	}
	if _, err := os.Stat(j.Path); !os.IsNotExist(err) {
		t.Fatalf("journal created: %v", err)
	}
	pre, err := PreflightReleaseContract(root)
	if err != nil {
		t.Fatal(err)
	}
	d, err := RecordSystemOne(&captureScreen{}, "sirsi maat preflight release", pre.Verdict)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("sirsi.maat.release-root.v1\x00" + root))
	b := ReleaseReviewAttempt{Schema: 1, AttemptID: reviewAttemptOne, ReviewDigest: digest, RootBinding: "sha256=" + hex.EncodeToString(sum[:])}
	d.ReleaseReview = &b
	if err := normalizeDecision(&d); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	if err := withPinnedReleaseJournal(j.Path, j.ReleaseIntentAnchor, func(p *pinnedReleaseJournal) error { return p.bindAttempt(b, d, true) }); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(j.ReleaseIntentAnchor, ".sirsi-release-review-intents", reviewAttemptOne+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var intent releaseIntent
	if err := json.Unmarshal(data, &intent); err != nil {
		t.Fatal(err)
	}
	intent.Schema = 1
	intent.DecisionBytes = nil
	data, err = json.Marshal(intent)
	if err != nil {
		t.Fatal(err)
	}
	data = append(data, '\n')
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := j.RecoverPreparedReleaseIntent(root, digest, reviewAttemptOne); err == nil {
		t.Fatal("legacy without bytes accepted")
	}
	if _, err := j.RecoverPreparedRelease(root, digest, reviewAttemptOne, raw); err != nil {
		t.Fatal(err)
	}
	if _, err := j.RecordReviewedRelease(root, digest, reviewAttemptOne); err != nil {
		t.Fatalf("v1 replay: %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(after, data) {
		t.Fatal("legacy intent changed", err)
	}
}

func TestRecoverPreparedCredentialsCrossProcessAndDomain(t *testing.T) {
	p := syntheticCredentialObservation(t, "")
	root, _, j := releaseReviewFixture(t)
	helper := func(mode string) *exec.Cmd {
		c := exec.Command(os.Args[0], "-test.run=^TestRecoveryProcessHelper$")
		c.Env = append(os.Environ(), "MAAT_RECOVERY_HELPER="+mode, "MAAT_TEST_ROOT="+root, "MAAT_TEST_DIGEST="+p.ReviewDigest, "MAAT_TEST_JOURNAL="+j.Path, "MAAT_TEST_ANCHOR="+j.ReleaseIntentAnchor)
		return c
	}
	if err := helper("credential-prepare").Run(); err == nil {
		t.Fatal("prepare did not exit")
	} else if e, ok := err.(*exec.ExitError); !ok || e.ExitCode() != 42 {
		t.Fatalf("prepare: %v", err)
	}
	if _, err := j.RecoverPreparedReleaseIntent(root, p.ReviewDigest, reviewAttemptOne); err == nil {
		t.Fatal("credential intent accepted in source domain")
	}
	if _, err := j.RecoverPreparedCredentialsIntent("sha256="+repeatHex('b'), reviewAttemptOne); err == nil {
		t.Fatal("wrong digest accepted")
	}
	sidecar := filepath.Join(j.ReleaseIntentAnchor, ".sirsi-release-review-intents", reviewAttemptOne+".json")
	before, err := os.ReadFile(sidecar)
	if err != nil {
		t.Fatal(err)
	}
	const n = 4
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out, err := helper("credential-recover").CombinedOutput()
			if err != nil {
				errs <- fmt.Errorf("%w: %s", err, out)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	rows, err := j.Recent(10)
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows=%d err=%v", len(rows), err)
	}
	receipt, err := j.RecoverPreparedCredentialsIntent(p.ReviewDigest, reviewAttemptOne)
	if err != nil || !receipt.Replayed {
		t.Fatalf("replay=%+v err=%v", receipt, err)
	}
	after, err := os.ReadFile(sidecar)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("intent changed", err)
	}
}

func TestRecoverPreparedCredentialsLegacyAndTamper(t *testing.T) {
	p := syntheticCredentialObservation(t, "")
	j := credentialJournal(t)
	d, err := RecordSystemOne(&captureScreen{}, "sirsi maat preflight credentials", p.Verdict)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("sirsi.maat.credential-observation.v1"))
	b := ReleaseReviewAttempt{Schema: 1, AttemptID: reviewAttemptOne, ReviewDigest: p.ReviewDigest, RootBinding: "sha256=" + hex.EncodeToString(sum[:])}
	d.ReleaseReview = &b
	if err := normalizeDecision(&d); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	if err := withPinnedReleaseJournal(j.Path, j.ReleaseIntentAnchor, func(p *pinnedReleaseJournal) error { return p.bindAttempt(b, d, true) }); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(j.ReleaseIntentAnchor, ".sirsi-release-review-intents", reviewAttemptOne+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var intent releaseIntent
	if err := json.Unmarshal(data, &intent); err != nil {
		t.Fatal(err)
	}
	intent.DecisionBytes[0] ^= 1
	bad, err := json.Marshal(intent)
	if err != nil {
		t.Fatal(err)
	}
	bad = append(bad, '\n')
	if err := os.WriteFile(path, bad, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := j.RecoverPreparedCredentialsIntent(p.ReviewDigest, reviewAttemptOne); err == nil {
		t.Fatal("tampered bytes accepted")
	}
	if err := json.Unmarshal(data, &intent); err != nil {
		t.Fatal(err)
	}
	intent.Schema = 1
	intent.DecisionBytes = nil
	legacy, err := json.Marshal(intent)
	if err != nil {
		t.Fatal(err)
	}
	legacy = append(legacy, '\n')
	if err := os.WriteFile(path, legacy, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := j.RecoverPreparedCredentialsIntent(p.ReviewDigest, reviewAttemptOne); err == nil {
		t.Fatal("v1 without bytes accepted")
	}
	if _, err := j.RecoverPreparedCredentials(p.ReviewDigest, reviewAttemptOne, raw); err != nil {
		t.Fatal(err)
	}
	if _, err := j.RecordReviewedCredentials(p.ReviewDigest, reviewAttemptOne); err != nil {
		t.Fatalf("v1 replay: %v", err)
	}
}
