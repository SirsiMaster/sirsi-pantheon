//go:build !windows

package dispatch

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routercfg"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
	"github.com/SirsiMaster/sirsi-pantheon/internal/work"
)

func TestLocalReceiptedMigrationProcessCrash(t *testing.T) {
	if mode := os.Getenv("PANTHEON_LOCAL_RECEIPT_CHILD"); mode != "" {
		s, err := routerstore.OpenPath(os.Getenv("PANTHEON_LOCAL_RECEIPT_DB"))
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		f := New(os.Getenv("PANTHEON_LOCAL_RECEIPT_ROOT"), s)
		if mode == "after-apply" || mode == "after-promotion" {
			rep, err := f.MigrateWithLocalReceipt(os.Getenv("PANTHEON_LOCAL_RECEIPT_HOME"))
			if err != nil || rep.BatchID == "" {
				t.Fatalf("migration: %+v %v", rep, err)
			}
			if mode == "after-promotion" {
				before, found, err := f.InspectLocalLegacyRecovery(os.Getenv("PANTHEON_LOCAL_RECEIPT_HOME"))
				if err != nil || !found {
					t.Fatalf("active receipt: %+v %v %v", before, found, err)
				}
				if _, err := f.PromoteLocalLegacyRecovery(os.Getenv("PANTHEON_LOCAL_RECEIPT_HOME"), before.Receipt); err != nil {
					t.Fatal(err)
				}
			}
			fmt.Fprintln(os.Stdout, "boundary")
			_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
			return
		}
		retainer := func(id, a string, items []routerstore.Item) (string, error) {
			path, err := RetainAtomicLegacyBatch(os.Getenv("PANTHEON_LOCAL_RECEIPT_HOME"), id, a, items)
			if err != nil {
				return path, err
			}
			if mode == "before-apply" {
				fmt.Fprintln(os.Stdout, "boundary")
				_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
			}
			return path, nil
		}
		_, _, err = s.BackfillLegacyWithReceipt(f.PrepareMigration, retainer)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintln(os.Stdout, "boundary")
		_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
		return
	}
	for _, mode := range []string{"before-apply", "after-apply", "after-promotion"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv(routercfg.StoreWakeEnv, "0")
			t.Setenv("SIRSI_ROUTER_URL", "")
			base := t.TempDir()
			root, db, home := filepath.Join(base, "router"), filepath.Join(base, "router.db"), filepath.Join(base, "home")
			if err := os.Mkdir(home, 0700); err != nil {
				t.Fatal(err)
			}
			writeTestRegistry(t, root)
			id, err := work.SendTyped(root, "a", "b", "fixture", "review", "body")
			if err != nil {
				t.Fatal(err)
			}
			s, err := routerstore.OpenPath(db)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.InitLegacyFileAuthority(); err != nil {
				t.Fatal(err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestLocalReceiptedMigrationProcessCrash$")
			cmd.Env = append(os.Environ(), "PANTHEON_LOCAL_RECEIPT_CHILD="+mode, "PANTHEON_LOCAL_RECEIPT_ROOT="+root, "PANTHEON_LOCAL_RECEIPT_DB="+db, "PANTHEON_LOCAL_RECEIPT_HOME="+home)
			stdin, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			stdout, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { cancel(); _ = stdin.Close(); _ = cmd.Wait() })
			lines := make(chan string, 1)
			go func() { line, _ := bufio.NewReader(stdout).ReadString('\n'); lines <- line }()
			var boundary string
			select {
			case line := <-lines:
				boundary = line
			case <-ctx.Done():
				t.Fatal("child did not reach boundary")
			}
			if boundary != "boundary\n" {
				t.Fatalf("child boundary: %q", boundary)
			}
			if err := cmd.Process.Kill(); err != nil {
				t.Fatal(err)
			}
			_ = cmd.Wait()
			fresh, err := routerstore.OpenPath(db)
			if err != nil {
				t.Fatal(err)
			}
			defer fresh.Close()
			if mode == "after-promotion" {
				recovery, found, err := New(root, fresh).InspectPromotedLocalLegacyRecovery(home)
				if err != nil || !found || recovery.Receipt.State != "completed" || len(recovery.Failures) != 0 {
					t.Fatalf("promoted recovery: %+v %v %v", recovery, found, err)
				}
				if _, err := fresh.Get(id); err != nil {
					t.Fatalf("promoted item: %v", err)
				}
				return
			}
			view, found, err := fresh.InspectActiveLegacyAttempt()
			wantState := "pending"
			if mode == "after-apply" {
				wantState = "completed"
			}
			if err != nil || !found || view.AttemptID == "" || view.AuthorityID == "" || view.ActiveAttemptID != view.AttemptID || view.State != wantState {
				t.Fatalf("inspection: %+v found=%v err=%v", view, found, err)
			}
			authority, items, err := LoadAtomicLegacyBatch(home, view.AttemptID)
			if err != nil || authority != view.AuthorityID || len(items) != 1 || items[0].ID != id {
				t.Fatalf("snapshot: %+v %v", items, err)
			}
			recovery, active, recoveryErr := New(root, fresh).InspectLocalLegacyRecovery(home)
			if mode == "before-apply" && (!active || recoveryErr == nil) {
				t.Fatalf("pending attempt accepted as completed: %+v active=%v err=%v", recovery, active, recoveryErr)
			}
			if mode == "after-apply" && (recoveryErr != nil || !active || recovery.Receipt.AttemptID != view.AttemptID || len(recovery.Failures) != 0) {
				t.Fatalf("completed recovery: %+v active=%v err=%v", recovery, active, recoveryErr)
			}
			_, itemErr := fresh.Get(id)
			if mode == "before-apply" && !errors.Is(itemErr, routerstore.ErrNotFound) {
				t.Fatalf("pre-apply item: %v", itemErr)
			}
			if mode == "after-apply" && itemErr != nil {
				t.Fatalf("committed item: %v", itemErr)
			}
			called := false
			_, _, err = fresh.BackfillLegacyWithReceipt(func() ([]routerstore.Item, error) { called = true; return nil, nil }, func(string, string, []routerstore.Item) (string, error) { return "fixture", nil })
			if !errors.Is(err, routerstore.ErrLegacyAttemptActive) || called {
				t.Fatalf("repeat: called=%v err=%v", called, err)
			}
		})
	}
}
