package dispatch

import (
	"bufio"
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

	"github.com/SirsiMaster/sirsi-pantheon/internal/routercfg"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
	"github.com/SirsiMaster/sirsi-pantheon/internal/work"
)

// This is a regression for a snapshot captured before promotion. The helper
// runs in another process, using an independent connection to the same
// disposable database. It pauses between the actual snapshot and import.
func TestLegacyImportAcrossProcessesPreservesStoreClosure(t *testing.T) {
	if os.Getenv("PANTHEON_TEST_LEGACY_CHILD") == "1" {
		s, err := routerstore.OpenPath(os.Getenv("PANTHEON_TEST_DB"))
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		f := New(os.Getenv("PANTHEON_TEST_ROOT"), s)
		if routercfg.StoreWake() {
			t.Fatal("fixture must begin in legacy mode")
		}
		items, err := f.PrepareMigration()
		if err != nil || len(items) != 1 {
			t.Fatalf("snapshot: count=%d err=%v", len(items), err)
		}
		fmt.Fprintln(os.Stdout, "snapshot-ready")
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil || line != "continue\n" {
			t.Fatalf("barrier: %q %v", line, err)
		}
		if _, _, err := s.BackfillLegacyFromSource(func() ([]routerstore.Item, error) { return items, nil }); errors.Is(err, routerstore.ErrLegacyAuthority) {
			fmt.Fprintln(os.Stdout, "import-refused-authority")
		} else if err != nil {
			t.Fatalf("unexpected import failure: %v", err)
		} else {
			fmt.Fprintln(os.Stdout, "import-completed")
		}
		return
	}
	t.Setenv(routercfg.StoreWakeEnv, "0")
	t.Setenv("SIRSI_ROUTER_URL", "")
	dir := t.TempDir()
	root, db := filepath.Join(dir, "router"), filepath.Join(dir, "router.db")
	writeTestRegistry(t, root)
	s, err := routerstore.OpenPath(db)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.InitLegacyFileAuthority(); err != nil {
		t.Fatal(err)
	}
	f := New(root, s)
	id, err := work.SendTyped(root, "a", "b", "fixture", "review", "body")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Migrate(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestLegacyImportAcrossProcessesPreservesStoreClosure$")
	cmd.Env = append(os.Environ(), "PANTHEON_TEST_LEGACY_CHILD=1", "PANTHEON_TEST_DB="+db, "PANTHEON_TEST_ROOT="+root)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); _ = stdin.Close(); _ = cmd.Wait() })
	r := bufio.NewReader(stdout)
	line, err := r.ReadString('\n')
	if err != nil || line != "snapshot-ready\n" {
		t.Fatalf("child did not capture snapshot: %q %v %s", line, err, stderr.String())
	}
	if err := s.PromoteLegacyStoreAuthority(); err != nil {
		t.Fatal(err)
	}
	if err := s.AckItem(id); err != nil {
		t.Fatal(err)
	}
	if err := s.CloseItem(id, "done after snapshot"); err != nil {
		t.Fatal(err)
	}
	before, err := s.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	if before.Status != "closed" || before.AckedAt == "" || before.Result != "done after snapshot" {
		t.Fatalf("bad fixture: %+v", before)
	}
	if _, err := fmt.Fprintln(stdin, "continue"); err != nil {
		t.Fatal(err)
	}
	line, err = r.ReadString('\n')
	if err != nil || line != "import-refused-authority\n" {
		t.Fatalf("child result: %q %v %s", line, err, stderr.String())
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("child: %v %s", err, stderr.String())
	}
	after, err := s.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	if after.Status != before.Status || after.AckedAt != before.AckedAt || after.Result != before.Result || after.Closed != before.Closed {
		t.Fatalf("stale cross-process import (%s) replaced closure/ack: before=%+v after=%+v", strings.TrimSpace(line), before, after)
	}
}

// Negative control: a database writer lock alone cannot order independently
// captured file snapshots. This synthetic fixture records the still-open gap;
// it is not proof that production took this path.
func TestLegacyImportReorderedSnapshotsNegativeControl(t *testing.T) {
	t.Setenv(routercfg.StoreWakeEnv, "0")
	f := testFacade(t)
	id, err := work.SendTyped(f.root, "a", "b", "fixture", "review", "body")
	if err != nil {
		t.Fatal(err)
	}
	older, err := f.PrepareMigration()
	if err != nil || len(older) != 1 {
		t.Fatalf("older snapshot: count=%d err=%v", len(older), err)
	}
	if err := work.Close(f.root, id, "newer file result"); err != nil {
		t.Fatal(err)
	}
	newer, err := f.PrepareMigration()
	if err != nil || len(newer) != 1 {
		t.Fatalf("newer snapshot: count=%d err=%v", len(newer), err)
	}
	if _, err := f.Store().Backfill(newer); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Store().Backfill(older); err != nil {
		t.Fatal(err)
	}
	got, err := f.Store().Get(id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != "open" || got.Result != "" {
		t.Fatalf("negative control no longer reproduces snapshot reorder: %+v", got)
	}
}

// Cooperating importers must acquire the database writer boundary before
// reading files. This does not coordinate file writers or older importers.
func TestLegacyImportSerializesSnapshotCapture(t *testing.T) {
	t.Setenv(routercfg.StoreWakeEnv, "0")
	dir := t.TempDir()
	root, db := filepath.Join(dir, "router"), filepath.Join(dir, "router.db")
	writeTestRegistry(t, root)
	a, err := routerstore.OpenPath(db)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := routerstore.OpenPath(db)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	c, err := routerstore.OpenPath(db)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := a.InitLegacyFileAuthority(); err != nil {
		t.Fatal(err)
	}
	f := New(root, a)
	id, err := work.SendTyped(root, "a", "b", "fixture", "review", "body")
	if err != nil {
		t.Fatal(err)
	}
	captured, resume := make(chan struct{}), make(chan struct{})
	var captureOnce sync.Once
	first, second := make(chan error, 1), make(chan error, 1)
	go func() {
		_, _, err := a.BackfillLegacyFromSource(func() ([]routerstore.Item, error) {
			items, err := f.PrepareMigration()
			captureOnce.Do(func() { close(captured) })
			<-resume
			return items, err
		})
		first <- err
	}()
	select {
	case <-captured:
	case err := <-first:
		t.Fatalf("capture failed before starting: %v", err)
	case <-time.After(10 * time.Second):
		close(resume)
		t.Fatal("capture did not start")
	}
	// A slow file scan must not monopolize SQLite's writer lock. This uses
	// another connection while the first importer is paused inside capture.
	writeDone := make(chan error, 1)
	go func() { writeDone <- c.SetState("fixture-unrelated-writer", "progress") }()
	select {
	case err := <-writeDone:
		if err != nil {
			close(resume)
			t.Fatalf("independent writer: %v", err)
		}
	case <-time.After(2 * time.Second):
		close(resume)
		t.Fatal("file capture blocked an unrelated database writer")
	}
	if err := work.Close(root, id, "newer file result"); err != nil {
		close(resume)
		t.Fatal(err)
	}
	go func() { _, err := New(root, b).Migrate(); second <- err }()
	select {
	case err := <-second:
		close(resume)
		t.Fatalf("second import passed active capture: %v", err)
	case <-time.After(150 * time.Millisecond):
	}
	close(resume)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	if err := <-second; err != nil {
		t.Fatal(err)
	}
	got, err := a.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != "closed" || got.Result != "newer file result" {
		t.Fatalf("newer capture not retained: %+v", got)
	}
}

func TestLegacyImportOrdersRealProcesses(t *testing.T) {
	if os.Getenv("PANTHEON_ORDER_CHILD") == "1" {
		s, err := routerstore.OpenPath(os.Getenv("PANTHEON_TEST_DB"))
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		fmt.Fprintln(os.Stdout, "starting")
		if _, err := New(os.Getenv("PANTHEON_TEST_ROOT"), s).Migrate(); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintln(os.Stdout, "finished")
		return
	}
	t.Setenv(routercfg.StoreWakeEnv, "0")
	t.Setenv("SIRSI_ROUTER_URL", "")
	dir := t.TempDir()
	root, db := filepath.Join(dir, "router"), filepath.Join(dir, "router.db")
	writeTestRegistry(t, root)
	s, err := routerstore.OpenPath(db)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.InitLegacyFileAuthority(); err != nil {
		t.Fatal(err)
	}
	f := New(root, s)
	id, err := work.SendTyped(root, "a", "b", "fixture", "review", "body")
	if err != nil {
		t.Fatal(err)
	}
	captured, resume := make(chan struct{}), make(chan struct{})
	var captureOnce sync.Once
	first := make(chan error, 1)
	go func() {
		_, _, err := s.BackfillLegacyFromSource(func() ([]routerstore.Item, error) {
			items, err := f.PrepareMigration()
			captureOnce.Do(func() { close(captured) })
			<-resume
			return items, err
		})
		first <- err
	}()
	select {
	case <-captured:
	case err := <-first:
		t.Fatalf("capture failed before starting: %v", err)
	case <-time.After(10 * time.Second):
		close(resume)
		t.Fatal("capture did not start")
	}
	defer func() {
		select {
		case <-resume:
		default:
			close(resume)
		}
	}()
	if err := work.Close(root, id, "closed after first capture"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestLegacyImportOrdersRealProcesses$")
	cmd.Env = append(os.Environ(), "PANTHEON_ORDER_CHILD=1", "PANTHEON_TEST_DB="+db, "PANTHEON_TEST_ROOT="+root)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); _ = cmd.Wait() })
	r := bufio.NewReader(stdout)
	if line, err := r.ReadString('\n'); err != nil || line != "starting\n" {
		t.Fatalf("child start: %q %v %s", line, err, stderr.String())
	}
	finished := make(chan string, 1)
	go func() { line, _ := r.ReadString('\n'); finished <- line }()
	select {
	case line := <-finished:
		t.Fatalf("child returned while capture held: %q", line)
	case <-time.After(150 * time.Millisecond):
	}
	close(resume)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	if line := <-finished; line != "finished\n" {
		t.Fatalf("child result: %q %s", line, stderr.String())
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("child: %v %s", err, stderr.String())
	}
	got, err := s.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != "closed" || got.Result != "closed after first capture" {
		t.Fatalf("newer snapshot not retained: %+v", got)
	}
}
