//go:build !windows

package maat

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/jackal"
	"golang.org/x/sys/unix"
)

func diskGrowthFixture(t *testing.T, increase int64) *jackal.GrowthReport {
	t.Helper()
	return diskGrowthFixtureWithThreshold(t, increase, 1)
}

func diskGrowthFixtureWithThreshold(t *testing.T, increase, threshold int64) *jackal.GrowthReport {
	t.Helper()
	return diskGrowthFixtureOnDay(t, increase, threshold, 0)
}

func diskGrowthFixtureOnDay(t *testing.T, increase, threshold int64, offset int) *jackal.GrowthReport {
	t.Helper()
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, offset)
	a := jackal.AnalyzeResult{Path: "/private/secret-root", SnapshotVersion: 1, RootIdentity: strings.Repeat("a", 64), ScopeComplete: true, StartedAt: t0.Add(-time.Minute), FinishedAt: t0, AllocationAvailable: true, DeviceBoundaryChecked: true, ExcludedPaths: []string{"sensitive-child"}, ExcludedMatches: []string{"sensitive-child"}, ExcludedCount: 1, AllocatedBytes: 100}
	b := a
	b.StartedAt = t0.Add(24*time.Hour - time.Minute)
	b.FinishedAt = t0.Add(24 * time.Hour)
	b.AllocatedBytes += increase
	r, err := jackal.CompareGrowth(&a, &b, threshold)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestDiskGrowthAlertFirstWinsAndRedactsPaths(t *testing.T) {
	j := &FileDecisionJournal{Path: filepath.Join(t.TempDir(), "decisions.jsonl")}
	first := diskGrowthFixture(t, 100)
	d, created, err := j.RecordDiskGrowthAlertOnce(first, strings.Repeat("b", 64), strings.Repeat("c", 64))
	if err != nil || !created || d.DiskGrowthAlert == nil || d.DiskGrowthAlert.BytesPerDay != 100 {
		t.Fatalf("first record: %+v %v %v", d, created, err)
	}
	later := diskGrowthFixture(t, 200)
	d2, created, err := j.RecordDiskGrowthAlertOnce(later, strings.Repeat("d", 64), strings.Repeat("e", 64))
	if err != nil || created || d2.DiskGrowthAlert == nil || d2.DiskGrowthAlert.BytesPerDay != 100 || d2.DiskGrowthAlert.BeforeSHA256 != strings.Repeat("b", 64) {
		t.Fatalf("repeat did not return first record: %+v %v %v", d2, created, err)
	}
	raw, err := os.ReadFile(j.Path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("secret-root")) || bytes.Contains(raw, []byte("sensitive-child")) {
		t.Fatal("journal leaked path or excluded name")
	}
	if bytes.Count(raw, []byte("\n")) != 1 {
		t.Fatalf("expected one retained row: %q", raw)
	}
	info, err := os.Stat(j.Path)
	if err != nil || info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("journal not private: %v %v", info, err)
	}
}

func TestDiskGrowthAlertConcurrentDedup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "decisions.jsonl")
	report := diskGrowthFixture(t, 100)
	const n = 12
	var wg sync.WaitGroup
	errs := make(chan error, n)
	created := make(chan bool, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, newRow, err := (&FileDecisionJournal{Path: path}).RecordDiskGrowthAlertOnce(report, strings.Repeat("b", 64), strings.Repeat("c", 64))
			errs <- err
			created <- newRow
		}()
	}
	wg.Wait()
	close(errs)
	close(created)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	count := 0
	for v := range created {
		if v {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("created %d rows", count)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Count(raw, []byte("\n")) != 1 {
		t.Fatal("duplicate records")
	}
}

func TestDiskGrowthAlertRejectsUncertainOrUnsafeHistory(t *testing.T) {
	for _, kind := range []string{"malformed", "public", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "decisions.jsonl")
			switch kind {
			case "malformed":
				if err := os.WriteFile(path, []byte("{unfinished"), 0600); err != nil {
					t.Fatal(err)
				}
			case "public":
				if err := os.WriteFile(path, nil, 0644); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(path, 0644); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				target := filepath.Join(dir, "target")
				if err := os.WriteFile(target, nil, 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, path); err != nil {
					t.Fatal(err)
				}
			}
			if _, _, err := (&FileDecisionJournal{Path: path}).RecordDiskGrowthAlertOnce(diskGrowthFixture(t, 100), strings.Repeat("b", 64), strings.Repeat("c", 64)); err == nil {
				t.Fatal("unsafe history accepted")
			}
			if kind == "malformed" {
				raw, err := os.ReadFile(path)
				if err != nil || string(raw) != "{unfinished" {
					t.Fatal("malformed history changed")
				}
			}
		})
	}
}

func TestDiskGrowthAlertRejectsTamperingAndBelowThreshold(t *testing.T) {
	j := &FileDecisionJournal{Path: filepath.Join(t.TempDir(), "decisions.jsonl")}
	report := diskGrowthFixture(t, 100)
	changed := *report
	changed.BytesPerDay++
	if _, _, err := j.RecordDiskGrowthAlertOnce(&changed, strings.Repeat("b", 64), strings.Repeat("c", 64)); err == nil {
		t.Fatal("tampered report accepted")
	}
	if _, _, err := j.RecordDiskGrowthAlertOnce(report, "invalid", strings.Repeat("c", 64)); err == nil {
		t.Fatal("invalid snapshot hash accepted")
	}
	below := diskGrowthFixture(t, 0)
	if _, _, err := j.RecordDiskGrowthAlertOnce(below, strings.Repeat("b", 64), strings.Repeat("c", 64)); err == nil {
		t.Fatal("below threshold recorded")
	}
	if _, err := os.Stat(j.Path); !os.IsNotExist(err) {
		t.Fatalf("journal unexpectedly exists: %v", err)
	}
}

func TestDiskGrowthAlertRejectsWritableParent(t *testing.T) {
	parent := filepath.Join(t.TempDir(), "writable")
	if err := os.Mkdir(parent, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(parent, 0777); err != nil {
		t.Fatal(err)
	}
	j := &FileDecisionJournal{Path: filepath.Join(parent, "decisions.jsonl")}
	if _, _, err := j.RecordDiskGrowthAlertOnce(diskGrowthFixture(t, 100), strings.Repeat("b", 64), strings.Repeat("c", 64)); err == nil {
		t.Fatal("writable parent accepted")
	}
	if _, err := os.Lstat(j.Path); !os.IsNotExist(err) {
		t.Fatalf("journal unexpectedly exists: %v", err)
	}
}

func TestDiskGrowthAlertLostAcknowledgementReconciles(t *testing.T) {
	j := &FileDecisionJournal{Path: filepath.Join(t.TempDir(), "decisions.jsonl")}
	report := diskGrowthFixture(t, 100)
	appendThenLose := func(f *os.File, raw []byte) error {
		if _, err := f.Write(raw); err != nil {
			return err
		}
		return errors.New("injected file sync failure after write")
	}
	if _, _, err := j.recordDiskGrowthAlertOnce(report, strings.Repeat("b", 64), strings.Repeat("c", 64), prepareGrowthJournalParent, appendThenLose, func(f *os.File) error { return f.Sync() }, syncGrowthDirectory, func(f *os.File) error { return f.Close() }); err == nil {
		t.Fatal("lost acknowledgement reported success")
	}
	if _, _, err := j.recordDiskGrowthAlertOnce(report, strings.Repeat("b", 64), strings.Repeat("c", 64), prepareGrowthJournalParent, appendGrowthRecord, func(*os.File) error { return errors.New("injected retry sync failure") }, syncGrowthDirectory, func(f *os.File) error { return f.Close() }); err == nil {
		t.Fatal("failed reconciliation sync reported success")
	}
	d, created, err := j.RecordDiskGrowthAlertOnce(report, strings.Repeat("b", 64), strings.Repeat("c", 64))
	if err != nil || created || d.DiskGrowthAlert == nil {
		t.Fatalf("retry failed to reconcile: %+v %v %v", d, created, err)
	}
	raw, err := os.ReadFile(j.Path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Count(raw, []byte("\n")) != 1 {
		t.Fatal("retry duplicated record")
	}
}

func TestDiskGrowthAlertProcessHelper(t *testing.T) {
	path := os.Getenv("SIRSI_TEST_GROWTH_JOURNAL")
	if path == "" {
		t.Skip("helper only")
	}
	threshold := int64(1)
	if os.Getenv("SIRSI_TEST_GROWTH_SECOND_KEY") == "1" {
		threshold = 2
	}
	_, _, err := (&FileDecisionJournal{Path: path}).RecordDiskGrowthAlertOnce(diskGrowthFixtureWithThreshold(t, 100, threshold), strings.Repeat("b", 64), strings.Repeat("c", 64))
	if err != nil {
		t.Fatal(err)
	}
}

func TestDiskGrowthAlertCrossProcessDedup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "decisions.jsonl")
	const n = 4
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestDiskGrowthAlertProcessHelper$")
			cmd.Env = append(os.Environ(), "SIRSI_TEST_GROWTH_JOURNAL="+path, "SIRSI_TEST_GROWTH_SECOND_KEY=0")
			out, err := cmd.CombinedOutput()
			if err != nil {
				errs <- fmt.Errorf("helper: %w: %s", err, out)
				return
			}
			errs <- nil
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Count(raw, []byte("\n")) != 1 {
		t.Fatalf("cross-process duplicate rows: %d", bytes.Count(raw, []byte("\n")))
	}
}

func TestDiskGrowthAlertRefusesUnterminatedHistory(t *testing.T) {
	for _, sameKey := range []bool{true, false} {
		t.Run(fmt.Sprintf("same-key-%t", sameKey), func(t *testing.T) {
			j := &FileDecisionJournal{Path: filepath.Join(t.TempDir(), "decisions.jsonl")}
			first := diskGrowthFixture(t, 100)
			if _, _, err := j.RecordDiskGrowthAlertOnce(first, strings.Repeat("b", 64), strings.Repeat("c", 64)); err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(j.Path)
			if err != nil {
				t.Fatal(err)
			}
			raw = bytes.TrimSuffix(raw, []byte("\n"))
			if err := os.WriteFile(j.Path, raw, 0600); err != nil {
				t.Fatal(err)
			}
			candidate := first
			if !sameKey {
				candidate = diskGrowthFixtureWithThreshold(t, 100, 2)
			}
			if _, _, err := j.RecordDiskGrowthAlertOnce(candidate, strings.Repeat("b", 64), strings.Repeat("c", 64)); err == nil || !strings.Contains(err.Error(), "unterminated") {
				t.Fatalf("unterminated journal not refused: %v", err)
			}
			after, err := os.ReadFile(j.Path)
			if err != nil || !bytes.Equal(raw, after) {
				t.Fatal("unterminated history changed")
			}
		})
	}
}

func TestDiskGrowthAlertDetectsOtherWriterCollision(t *testing.T) {
	j := &FileDecisionJournal{Path: filepath.Join(t.TempDir(), "decisions.jsonl")}
	report := diskGrowthFixture(t, 100)
	other := Decision{Time: report.AfterAt.Format(time.RFC3339Nano), Host: "local", Kind: "other", Requester: "fixture", Resource: "none", Assessed: "fixture", Determination: "review", Why: "fixture", Evidence: "disk-growth:sha256=" + report.AlertKey}
	if err := j.Append(other); err != nil {
		t.Fatal(err)
	}
	if _, _, err := j.RecordDiskGrowthAlertOnce(report, strings.Repeat("b", 64), strings.Repeat("c", 64)); err == nil {
		t.Fatal("cross-kind collision accepted")
	}
	raw, err := os.ReadFile(j.Path)
	if err != nil || bytes.Count(raw, []byte("\n")) != 1 {
		t.Fatal("collision changed journal")
	}
}

func TestDiskGrowthAlertDetectsLaterGenericDuplicate(t *testing.T) {
	j := &FileDecisionJournal{Path: filepath.Join(t.TempDir(), "decisions.jsonl")}
	report := diskGrowthFixture(t, 100)
	d, _, err := j.RecordDiskGrowthAlertOnce(report, strings.Repeat("b", 64), strings.Repeat("c", 64))
	if err != nil {
		t.Fatal(err)
	}
	other := Decision{Time: report.AfterAt.Format(time.RFC3339Nano), Host: "local", Kind: "other", Requester: "fixture", Resource: "none", Assessed: "fixture", Determination: "review", Why: "fixture", Evidence: d.Evidence}
	if err := j.Append(other); err != nil {
		t.Fatal(err)
	}
	if _, _, err := j.RecordDiskGrowthAlertOnce(report, strings.Repeat("b", 64), strings.Repeat("c", 64)); err == nil {
		t.Fatal("duplicate evidence accepted")
	}
	raw, err := os.ReadFile(j.Path)
	if err != nil || bytes.Count(raw, []byte("\n")) != 2 {
		t.Fatal("unexpected journal mutation")
	}
}

func TestDiskGrowthParentCreationSyncFailureRecovers(t *testing.T) {
	for failAt := 1; failAt <= 6; failAt++ {
		t.Run(fmt.Sprintf("sync-%d", failAt), func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "new-a", "new-b", "decisions.jsonl")
			calls := 0
			fail := func(fd int) error {
				calls++
				if calls == failAt {
					return errors.New("injected directory sync failure")
				}
				return unix.Fsync(fd)
			}
			if err := ensureGrowthJournalParentWith(path, fail); err == nil {
				t.Fatalf("sync %d failure reported success", failAt)
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("journal unexpectedly created: %v", err)
			}
			calls = 0
			count := func(fd int) error { calls++; return unix.Fsync(fd) }
			if err := ensureGrowthJournalParentWith(path, count); err != nil {
				t.Fatal(err)
			}
			if calls < 2 {
				t.Fatalf("retry failed to sync ancestor and parent: %d", calls)
			}
			if _, _, err := (&FileDecisionJournal{Path: path}).RecordDiskGrowthAlertOnce(diskGrowthFixture(t, 100), strings.Repeat("b", 64), strings.Repeat("c", 64)); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestDiskGrowthParentAndCloseFailureRecover(t *testing.T) {
	for _, failure := range []string{"parent-sync", "close"} {
		t.Run(failure, func(t *testing.T) {
			j := &FileDecisionJournal{Path: filepath.Join(t.TempDir(), "decisions.jsonl")}
			report := diskGrowthFixture(t, 100)
			syncParent := syncGrowthDirectory
			closeFile := func(f *os.File) error { return f.Close() }
			if failure == "parent-sync" {
				syncParent = func(int) error { return errors.New("injected parent sync failure") }
			} else {
				closeFile = func(f *os.File) error { _ = f.Close(); return errors.New("injected close failure") }
			}
			if _, _, err := j.recordDiskGrowthAlertOnce(report, strings.Repeat("b", 64), strings.Repeat("c", 64), prepareGrowthJournalParent, appendGrowthRecord, func(f *os.File) error { return f.Sync() }, syncParent, closeFile); err == nil {
				t.Fatal("failure reported success")
			}
			_, created, err := j.RecordDiskGrowthAlertOnce(report, strings.Repeat("b", 64), strings.Repeat("c", 64))
			if err != nil || created {
				t.Fatalf("reconciliation failed: %v %v", created, err)
			}
			raw, err := os.ReadFile(j.Path)
			if err != nil || bytes.Count(raw, []byte("\n")) != 1 {
				t.Fatal("recovery duplicated advisory")
			}
		})
	}
}

func TestDiskGrowthParentSymlinkRefused(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "target")
	if err := os.Mkdir(target, 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	j := &FileDecisionJournal{Path: filepath.Join(link, "decisions.jsonl")}
	if _, _, err := j.RecordDiskGrowthAlertOnce(diskGrowthFixture(t, 100), strings.Repeat("b", 64), strings.Repeat("c", 64)); err == nil {
		t.Fatal("symlink parent accepted")
	}
	if _, err := os.Stat(filepath.Join(target, "decisions.jsonl")); !os.IsNotExist(err) {
		t.Fatalf("unexpected target write: %v", err)
	}
}

func TestDiskGrowthAlertCrossProcessMixedKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "decisions.jsonl")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		second := i%2 == 1
		go func() {
			defer wg.Done()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestDiskGrowthAlertProcessHelper$")
			cmd.Env = append(os.Environ(), "SIRSI_TEST_GROWTH_JOURNAL="+path, "SIRSI_TEST_GROWTH_SECOND_KEY=0")
			if second {
				cmd.Env = append(cmd.Env, "SIRSI_TEST_GROWTH_SECOND_KEY=1")
			}
			out, err := cmd.CombinedOutput()
			if err != nil {
				errs <- fmt.Errorf("helper: %w: %s", err, out)
				return
			}
			errs <- nil
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Count(raw, []byte("\n")) != 2 {
		t.Fatalf("want two keys; rows=%d", bytes.Count(raw, []byte("\n")))
	}
}

func TestDiskGrowthParentReplacementAfterPreparationRefused(t *testing.T) {
	root := t.TempDir()
	parent := filepath.Join(root, "maat")
	if err := os.Mkdir(parent, 0700); err != nil {
		t.Fatal(err)
	}
	j := &FileDecisionJournal{Path: filepath.Join(parent, "decisions.jsonl")}
	prepareAndSwap := func(path string) (growthParentBinding, error) {
		b, err := prepareGrowthJournalParent(path)
		if err != nil {
			return b, err
		}
		if err := os.Rename(parent, parent+"-old"); err != nil {
			return b, err
		}
		if err := os.Mkdir(parent, 0700); err != nil {
			return b, err
		}
		return b, nil
	}
	_, _, err := j.recordDiskGrowthAlertOnce(diskGrowthFixture(t, 100), strings.Repeat("b", 64), strings.Repeat("c", 64), prepareAndSwap, appendGrowthRecord, func(f *os.File) error { return f.Sync() }, syncGrowthDirectory, func(f *os.File) error { return f.Close() })
	if err == nil || !strings.Contains(err.Error(), "parent changed") {
		t.Fatalf("parent swap not refused: %v", err)
	}
	for _, p := range []string{j.Path, filepath.Join(parent+"-old", "decisions.jsonl"), filepath.Join(parent, ".decisions.jsonl.lock"), filepath.Join(parent+"-old", ".decisions.jsonl.lock")} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("unexpected journal write: %v", err)
		}
	}
}

func TestDiskGrowthIntermediateSymlinkBinding(t *testing.T) {
	root := t.TempDir()
	a := filepath.Join(root, "a")
	b := filepath.Join(root, "b")
	for _, p := range []string{a, b} {
		if err := os.MkdirAll(filepath.Join(p, "child"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(a, link); err != nil {
		t.Fatal(err)
	}
	j := &FileDecisionJournal{Path: filepath.Join(link, "child", "decisions.jsonl")}
	prepareAndSwap := func(path string) (growthParentBinding, error) {
		bound, err := prepareGrowthJournalParent(path)
		if err != nil {
			return bound, err
		}
		if err := os.Remove(link); err != nil {
			return bound, err
		}
		if err := os.Symlink(b, link); err != nil {
			return bound, err
		}
		return bound, nil
	}
	_, _, err := j.recordDiskGrowthAlertOnce(diskGrowthFixture(t, 100), strings.Repeat("b", 64), strings.Repeat("c", 64), prepareAndSwap, appendGrowthRecord, func(f *os.File) error { return f.Sync() }, syncGrowthDirectory, func(f *os.File) error { return f.Close() })
	if err == nil || !strings.Contains(err.Error(), "parent changed") {
		t.Fatalf("intermediate link swap not refused: %v", err)
	}
	for _, p := range []string{filepath.Join(a, "child", "decisions.jsonl"), filepath.Join(b, "child", "decisions.jsonl"), filepath.Join(a, "child", ".decisions.jsonl.lock"), filepath.Join(b, "child", ".decisions.jsonl.lock")} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("unexpected journal write: %v", err)
		}
	}
	if _, created, err := j.RecordDiskGrowthAlertOnce(diskGrowthFixture(t, 100), strings.Repeat("b", 64), strings.Repeat("c", 64)); err != nil || !created {
		t.Fatalf("stable intermediate symlink refused: %v %v", created, err)
	}
}

func TestDiskGrowthAlertCreatesOnePerUTCDay(t *testing.T) {
	j := &FileDecisionJournal{Path: filepath.Join(t.TempDir(), "decisions.jsonl")}
	for day := 0; day < 2; day++ {
		r := diskGrowthFixtureOnDay(t, 100, 1, day)
		_, created, err := j.RecordDiskGrowthAlertOnce(r, strings.Repeat("b", 64), strings.Repeat("c", 64))
		if err != nil || !created {
			t.Fatalf("day %d: %v %v", day, created, err)
		}
		_, created, err = j.RecordDiskGrowthAlertOnce(r, strings.Repeat("b", 64), strings.Repeat("c", 64))
		if err != nil || created {
			t.Fatalf("repeat day %d: %v %v", day, created, err)
		}
	}
	raw, err := os.ReadFile(j.Path)
	if err != nil || bytes.Count(raw, []byte("\n")) != 2 {
		t.Fatal("daily advisory count differs")
	}
}
