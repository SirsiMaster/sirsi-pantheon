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
		if _, err := f.migrate("", "", items); errors.Is(err, routerstore.ErrLegacyAuthority) {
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
