//go:build !windows

package routerstore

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
)

// The fake retainer isolates the post-commit-to-return boundary. The dispatch
// process fixture separately exercises the actual retained snapshot adapter.
func TestLegacyReceiptedImportCrashAfterCommitBeforeReturn(t *testing.T) {
	if os.Getenv("PANTHEON_RECEIPT_BOUNDARY_CHILD") == "1" {
		s, err := OpenPath(os.Getenv("PANTHEON_RECEIPT_BOUNDARY_DB"))
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		hooks := legacyImportHooks{afterApply: func() error {
			fmt.Fprintln(os.Stdout, "committed")
			_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
			return nil
		}}
		_, _, err = s.backfillLegacyWithReceipt(func() ([]Item, error) { return []Item{{ID: "fixture"}}, nil }, func(string, string, []Item) (string, error) { return "fake-retainer", nil }, hooks)
		if err != nil {
			t.Fatal(err)
		}
		return
	}
	db := filepath.Join(t.TempDir(), "router.db")
	s, err := OpenPath(db)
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
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestLegacyReceiptedImportCrashAfterCommitBeforeReturn$")
	cmd.Env = append(os.Environ(), "PANTHEON_RECEIPT_BOUNDARY_CHILD=1", "PANTHEON_RECEIPT_BOUNDARY_DB="+db)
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
	select {
	case line := <-lines:
		if line != "committed\n" {
			t.Fatalf("child boundary: %q", line)
		}
	case <-ctx.Done():
		t.Fatal("child did not reach commit boundary")
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	fresh, err := OpenPath(db)
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Close()
	view, found, err := fresh.InspectActiveLegacyAttempt()
	if err != nil || !found || view.State != "completed" || view.ActiveAttemptID != view.AttemptID {
		t.Fatalf("receipt: %+v found=%v err=%v", view, found, err)
	}
	if _, err := fresh.Get("fixture"); err != nil {
		t.Fatalf("committed item: %v", err)
	}
	called := false
	_, _, err = fresh.BackfillLegacyWithReceipt(func() ([]Item, error) { called = true; return nil, nil }, func(string, string, []Item) (string, error) { return "fake-retainer", nil })
	if !errors.Is(err, ErrLegacyAttemptActive) || called {
		t.Fatalf("repeat: called=%v err=%v", called, err)
	}
}
