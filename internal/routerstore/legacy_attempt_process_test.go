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

// The child is an isolated test process using only a fresh test database. It
// deliberately exits while an apply is uncommitted or immediately after it.
func TestLegacyAttemptProcessCrash(t *testing.T) {
	if mode := os.Getenv("PANTHEON_ATTEMPT_CHILD"); mode != "" {
		s, err := OpenPath(os.Getenv("PANTHEON_ATTEMPT_DB"))
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		lock, err := lockLegacyCapture(context.Background(), s.path)
		if err != nil {
			t.Fatal(err)
		}
		defer lock.Close()
		items := []Item{{ID: "fixture", From: "a", To: "b", Title: "x", Status: StatusOpen}}
		a := readLegacyAttempt(t, s)
		_, err = s.backfillLegacyWithAttemptHook(items, &a, func() error {
			if mode == "before-commit" {
				fmt.Fprintln(os.Stdout, "prepared")
				_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if mode == "after-ack" {
			if err := s.withLegacyImportTx(func(tx *txHandle) error { return acknowledgeLegacyAttemptTx(tx, a.ID, a.Authority) }); err != nil {
				t.Fatal(err)
			}
			fmt.Fprintln(os.Stdout, "acknowledged")
		} else {
			fmt.Fprintln(os.Stdout, "committed")
		}
		_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
		return
	}
	for _, mode := range []string{"before-commit", "after-commit", "after-ack"} {
		t.Run(mode, func(t *testing.T) {
			db := filepath.Join(t.TempDir(), "router.db")
			s, err := OpenPath(db)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.InitLegacyFileAuthority(); err != nil {
				t.Fatal(err)
			}
			attempt, err := s.reserveLegacyAttempt()
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestLegacyAttemptProcessCrash$")
			cmd.Env = append(os.Environ(), "PANTHEON_ATTEMPT_CHILD="+mode, "PANTHEON_ATTEMPT_DB="+db)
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
			want := "prepared\n"
			if mode == "after-commit" {
				want = "committed\n"
			} else if mode == "after-ack" {
				want = "acknowledged\n"
			}
			select {
			case line := <-lines:
				if line != want {
					t.Fatalf("child boundary: %q want %q", line, want)
				}
			case <-ctx.Done():
				t.Fatal("child did not reach boundary")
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
			lock, err := lockLegacyCapture(context.Background(), db)
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Close()
			var got legacyAttempt
			if mode == "after-ack" {
				if err := fresh.withLegacyImportTx(func(tx *txHandle) error {
					readback, err := readLegacyAttemptByIDTx(tx, attempt.ID, attempt.Authority)
					if err != nil {
						return err
					}
					if readback.ActiveID != "" {
						return fmt.Errorf("unexpected active pointer: %s", readback.ActiveID)
					}
					got = readback.Attempt
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			} else {
				got = readLegacyAttempt(t, fresh)
			}
			if got.ID != attempt.ID {
				t.Fatalf("attempt changed: %+v", got)
			}
			_, itemErr := fresh.Get("fixture")
			if mode == "before-commit" {
				if got.State != "pending" || !errors.Is(itemErr, ErrNotFound) {
					t.Fatalf("uncommitted recovery: %+v %v", got, itemErr)
				}
			} else if got.State != "completed" || itemErr != nil {
				t.Fatalf("committed recovery: %+v %v", got, itemErr)
			}
			// This isolated fixture knows the killed process is gone, holds the
			// same lock, and reopened the same unchanged temporary database.
			if mode != "after-ack" {
				if err := fresh.withLegacyImportTx(func(tx *txHandle) error { return acknowledgeLegacyAttemptTx(tx, got.ID, got.Authority) }); err != nil {
					t.Fatal(err)
				}
			}
			var raw string
			if err := fresh.db.QueryRow(`SELECT value FROM state WHERE key=?`, legacyAttemptPrefix+got.ID).Scan(&raw); err != nil {
				t.Fatalf("retained receipt: %v", err)
			}
			retained, err := decodeLegacyAttempt(raw, got.ID, got.Authority)
			if err != nil {
				t.Fatal(err)
			}
			wantState := "aborted"
			if mode != "before-commit" {
				wantState = "completed"
			}
			if retained.State != wantState {
				t.Fatalf("retained state: %+v", retained)
			}
			if _, err := fresh.reserveLegacyAttempt(); err != nil {
				t.Fatalf("next attempt: %v", err)
			}
		})
	}
}
