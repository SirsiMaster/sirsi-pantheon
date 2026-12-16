package router

import (
	"context"
	"os"
	"runtime"
	"runtime/debug"
	"strings"
	"testing"
	"time"
)

// TestWakeLoopMemoryDiscipline fails if the GC settings, the once-per-idle-tick
// release, or the CLI wiring is removed. The settings are process-wide, so the
// loop itself must not apply them (it also runs inside test binaries).
func TestWakeLoopMemoryDiscipline(t *testing.T) {
	prevGC, prevLim := debug.SetGCPercent(100), debug.SetMemoryLimit(-1)
	defer func() { debug.SetGCPercent(prevGC); debug.SetMemoryLimit(prevLim); wakeMemoryDiscipline.Store(false) }()

	// RunWakeLoop alone changes nothing.
	root := wakeTestRoot(t, AgentConfig{ID: "mem-off", Type: "gemma"})
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	if err := RunWakeLoop(ctx, root, "mem-off", 40*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if got := debug.SetGCPercent(100); got != 100 {
		t.Fatalf("RunWakeLoop must not change process-wide GC percent, got %d", got)
	}

	ApplyWakeLoopMemoryDiscipline()
	if got := debug.SetGCPercent(25); got != 25 {
		t.Fatalf("GC percent = %d, want 25", got)
	}
	if got := debug.SetMemoryLimit(24 << 20); got != 24<<20 {
		t.Fatalf("memory limit = %d, want 24 MiB", got)
	}

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	root = wakeTestRoot(t, AgentConfig{ID: "mem-on", Type: "gemma"})
	ctx2, cancel2 := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel2()
	if err := RunWakeLoop(ctx2, root, "mem-on", 40*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	runtime.ReadMemStats(&after)
	if after.NumForcedGC == before.NumForcedGC {
		t.Fatal("an idle tick must call debug.FreeOSMemory")
	}

	src, err := os.ReadFile("../../cmd/sirsi/routercmd.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), "router.ApplyWakeLoopMemoryDiscipline()") {
		t.Fatal("`sirsi router wake-loop` must call ApplyWakeLoopMemoryDiscipline")
	}
}
