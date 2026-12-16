//go:build !windows

package routerstore

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"testing"
	"time"
)

func TestLegacyReceiptPromotionCrashBoundaries(t *testing.T) {
	if mode := os.Getenv("PANTHEON_PROMOTION_CHILD"); mode != "" {
		s, err := OpenPath(os.Getenv("PANTHEON_PROMOTION_DB"))
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		boundary := func() { fmt.Fprintln(os.Stdout, "boundary"); _, _ = bufio.NewReader(os.Stdin).ReadString('\n') }
		hooks := legacyPromotionHooks{}
		if mode == "before-commit" {
			hooks.afterClear = boundary
		} else {
			hooks.afterTransaction = boundary
		}
		if err := s.promoteLegacyWithReceipt(os.Getenv("PANTHEON_PROMOTION_ID"), os.Getenv("PANTHEON_PROMOTION_AUTHORITY"), []Item{{ID: "one"}}, hooks); err != nil {
			t.Fatal(err)
		}
		return
	}
	for _, mode := range []string{"before-commit", "after-commit"} {
		t.Run(mode, func(t *testing.T) {
			items := []Item{{ID: "one"}}
			s, id, authority := promotionFixture(t, items)
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestLegacyReceiptPromotionCrashBoundaries$")
			cmd.Env = append(os.Environ(), "PANTHEON_PROMOTION_CHILD="+mode, "PANTHEON_PROMOTION_DB="+s.path, "PANTHEON_PROMOTION_ID="+id, "PANTHEON_PROMOTION_AUTHORITY="+authority)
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
				if line != "boundary\n" {
					t.Fatalf("boundary: %q", line)
				}
			case <-ctx.Done():
				t.Fatal("child did not reach boundary")
			}
			if err := cmd.Process.Kill(); err != nil {
				t.Fatal(err)
			}
			_ = cmd.Wait()
			fresh, err := OpenPath(s.path)
			if err != nil {
				t.Fatal(err)
			}
			defer fresh.Close()
			if mode == "before-commit" {
				view, found, err := fresh.InspectActiveLegacyAttempt()
				if err != nil || !found || view.AttemptID != id || view.State != "completed" {
					t.Fatalf("rollback recovery: %+v %v %v", view, found, err)
				}
			} else {
				view, found, err := fresh.InspectPromotedLegacyAttempt()
				if err != nil || !found || view.AttemptID != id || view.State != "completed" || view.ActiveAttemptID != "" {
					t.Fatalf("promotion recovery: %+v %v %v", view, found, err)
				}
			}
			if err := fresh.PromoteLegacyWithReceipt(id, authority, items); err != nil {
				t.Fatalf("reconciled retry: %v", err)
			}
		})
	}
}
