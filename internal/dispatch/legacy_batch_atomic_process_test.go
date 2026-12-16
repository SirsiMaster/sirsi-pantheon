//go:build !windows

package dispatch

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

func TestAtomicLegacyBatchProcessCrash(t *testing.T) {
	id, authority := strings.Repeat("a", 32), strings.Repeat("b", 32)
	if mode := os.Getenv("PANTHEON_BATCH_CHILD"); mode != "" {
		hook := func() error {
			fmt.Fprintln(os.Stdout, "boundary")
			_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
			return nil
		}
		hooks := legacyBatchHooks{}
		if mode == "stage" {
			hooks.afterStage = hook
		} else {
			hooks.afterLink = hook
		}
		if _, err := retainAtomicLegacyBatch(os.Getenv("PANTHEON_BATCH_HOME"), id, authority, []routerstore.Item{{ID: "fixture"}}, hooks); err != nil {
			t.Fatal(err)
		}
		return
	}
	for _, mode := range []string{"stage", "link"} {
		t.Run(mode, func(t *testing.T) {
			home := t.TempDir()
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestAtomicLegacyBatchProcessCrash$")
			cmd.Env = append(os.Environ(), "PANTHEON_BATCH_CHILD="+mode, "PANTHEON_BATCH_HOME="+home)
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
					t.Fatalf("child boundary: %q", line)
				}
			case <-ctx.Done():
				t.Fatal("child did not reach boundary")
			}
			if err := cmd.Process.Kill(); err != nil {
				t.Fatal(err)
			}
			_ = cmd.Wait()
			stages, err := filepath.Glob(filepath.Join(home, importBatchDir, ".stage-*"))
			if err != nil || len(stages) != 1 {
				t.Fatalf("retained staging entries: %v %v", stages, err)
			}
			_, items, err := LoadAtomicLegacyBatch(home, id)
			if mode == "stage" {
				if err == nil {
					t.Fatal("unpublished staging file appeared as complete")
				}
			} else {
				if err != nil || len(items) != 1 || items[0].ID != "fixture" {
					t.Fatalf("linked readback: %+v %v", items, err)
				}
				if _, err := RetainAtomicLegacyBatch(home, id, authority, []routerstore.Item{{ID: "other"}}); err == nil {
					t.Fatal("existing result replaced")
				}
			}
		})
	}
}
