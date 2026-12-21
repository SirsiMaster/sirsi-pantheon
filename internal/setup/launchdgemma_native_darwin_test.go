//go:build darwin

package setup

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestGemmaNativeKernelChildrenDoesNotCreateObserverChild(t *testing.T) {
	const helper = "PANTHEON_GEMMA_KERNEL_CHILD_FIXTURE"
	if os.Getenv(helper) != "1" {
		// Other package tests can own children concurrently. Exercise the real
		// observer in an isolated test process whose child inventory we control.
		executable, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		// Race-instrumented subprocess startup and exit can be delayed by a busy
		// host even after the observation has finished. Keep a bounded deadline
		// but allow scheduling headroom for the full gate.
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, executable, "-test.run=^TestGemmaNativeKernelChildrenDoesNotCreateObserverChild$", "-test.count=1")
		for _, value := range os.Environ() {
			if !strings.HasPrefix(value, helper+"=") {
				cmd.Env = append(cmd.Env, value)
			}
		}
		cmd.Env = append(cmd.Env, helper+"=1")
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("isolated native child observer: %v (context: %v): %s", err, ctx.Err(), output)
		}
		return
	}
	if e := gemmaKernelChildrenClear(os.Getpid()); e != nil {
		t.Fatal(e)
	}
	// Keep the child alive until the inventory check finishes even when the
	// test is descheduled for longer than a fixed sleep duration.
	child := exec.Command("/bin/cat")
	input, e := child.StdinPipe()
	if e != nil {
		t.Fatal(e)
	}
	if e := child.Start(); e != nil {
		_ = input.Close()
		t.Fatal(e)
	}
	defer func() { _ = input.Close(); _ = child.Wait() }()
	if gemmaKernelChildrenClear(os.Getpid()) == nil {
		t.Fatal("actual child ignored")
	}
}
func TestGemmaNativeAbsentPIDNeedsIndependentProof(t *testing.T) {
	child := exec.Command("/usr/bin/true")
	if e := child.Start(); e != nil {
		t.Fatal(e)
	}
	pid := child.Process.Pid
	if e := child.Wait(); e != nil {
		t.Fatal(e)
	}
	if e := unix.Kill(pid, 0); !errors.Is(e, unix.ESRCH) {
		t.Fatal(e)
	}
	if e := gemmaKernelAbsent(pid); e != nil {
		t.Fatal(e)
	}
	if gemmaKernelAbsent(os.Getpid()) == nil {
		t.Fatal("live self became absent")
	}
}
