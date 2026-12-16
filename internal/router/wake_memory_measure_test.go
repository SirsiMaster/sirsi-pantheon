package router

import (
	"fmt"
	"os"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"strings"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/dispatch"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routercfg"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

func gcCPUSeconds() float64 {
	s := []metrics.Sample{{Name: "/cpu/classes/gc/total:cpu-seconds"}}
	metrics.Read(s)
	if s[0].Value.Kind() != metrics.KindFloat64 {
		return 0
	}
	return s[0].Value.Float64()
}

// TestWakeLoopMemoryMeasure is a measurement, not an assertion: it prints the live
// heap and GC cost of one wake-loop tick's reads (OpenItems + LaneTaskLoad) against
// a lane with 100 open items and 400 dispatchable tasks of realistic size, under
// the process-default GC settings and under the wake-loop discipline, with extra
// live ballast to show where a soft memory limit turns into constant collection.
// Off by default. Run: SIRSI_WAKE_MEM_MEASURE=1 go test ./internal/router -run WakeLoopMemoryMeasure -v
func TestWakeLoopMemoryMeasure(t *testing.T) {
	if os.Getenv("SIRSI_WAKE_MEM_MEASURE") != "1" {
		t.Skip("measurement only; set SIRSI_WAKE_MEM_MEASURE=1")
	}
	const agent = "mem-agent"
	root := wakeTestRoot(t, AgentConfig{
		ID: agent, Type: "worker", Cwd: t.TempDir(), Workstream: "test",
		Wake: WakeConfig{Mechanism: "launchagent"},
	})
	t.Setenv(routercfg.StoreWakeEnv, "1")

	f, err := dispatch.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	body := strings.Repeat("Realistic instruction text for a router item, a few sentences long. ", 30) // ~2 KB
	for i := 0; i < 98; i++ {                                                                          // the router refuses sends at 99 unacked items per recipient
		if _, err = f.Store().Send("tester", agent, fmt.Sprintf("item %03d: review request for pull request number %d", i, 1000+i), "review", body); err != nil {
			t.Fatal(err)
		}
	}
	outline := strings.Repeat("Step description with file paths and acceptance criteria. ", 50) // ~3 KB
	charter := strings.Repeat("Charter sentence about scope and owner decisions. ", 20)         // ~1 KB
	for i := 0; i < 400; i++ {
		tl := make([]routerstore.TimelineEntry, 5)
		for j := range tl {
			tl[j] = routerstore.TimelineEntry{Day: "2026-12-01", Owner: "self", Hours: 2, Label: "a timeline step label"}
		}
		task := routerstore.Task{
			Agent: agent, TaskID: fmt.Sprintf("task-%03d", i), Subject: fmt.Sprintf("task %03d: a realistic subject line", i),
			ResponsibleParty: "self", Charter: &charter, Outline: &outline, Timeline: tl,
		}
		if err = f.Store().AddTask(task); err != nil {
			t.Fatal(err)
		}
	}
	_ = f.Close()

	tick := func() {
		items, ierr := OpenItems(root, agent)
		tload, terr := LaneTaskLoad(root, agent)
		if ierr != nil || terr != nil {
			t.Fatalf("reads: %v %v", ierr, terr)
		}
		_ = dispatchDepth(len(items), tload)
	}
	// Live heap while one tick's results are still referenced.
	items, _ := OpenItems(root, agent)
	tload, _ := LaneTaskLoad(root, agent)
	t.Logf("fixture: %d items, dispatchable tasks %d actionable %d", len(items), tload.Dispatchable, tload.Actionable)
	runtime.KeepAlive(items)

	type cfg struct {
		name    string
		gogc    int
		limit   int64
		release bool
	}
	cfgs := []cfg{
		{"default (GOGC=100, no limit)", 100, -1, false},
		{"GOGC=25, limit 24MiB, FreeOSMemory/tick", 25, 24 << 20, true},
		{"GOGC=25, no limit, FreeOSMemory/tick", 25, -1, true},
	}
	prevGC := debug.SetGCPercent(100)
	prevLim := debug.SetMemoryLimit(-1)
	defer func() { debug.SetGCPercent(prevGC); debug.SetMemoryLimit(prevLim) }()

	for _, ballastMB := range []int{0, 8, 16, 32} {
		for _, c := range cfgs {
			debug.SetGCPercent(100)
			debug.SetMemoryLimit(-1)
			ballast := make([]byte, ballastMB<<20)
			for i := range ballast {
				ballast[i] = 1
			}
			runtime.GC()
			var base runtime.MemStats
			runtime.ReadMemStats(&base)
			tick()                  // warm
			live := func() uint64 { // live heap with one tick's results held, above baseline
				its, _ := OpenItems(root, agent)
				runtime.GC()
				var m runtime.MemStats
				runtime.ReadMemStats(&m)
				runtime.KeepAlive(its)
				return m.HeapAlloc - base.HeapAlloc
			}()
			debug.SetGCPercent(c.gogc)
			debug.SetMemoryLimit(c.limit)
			var before runtime.MemStats
			runtime.ReadMemStats(&before)
			cpu0, start := gcCPUSeconds(), time.Now()
			const ticks = 20
			var peak uint64
			for i := 0; i < ticks; i++ {
				tick()
				var m runtime.MemStats
				runtime.ReadMemStats(&m)
				if m.HeapSys-m.HeapReleased > peak {
					peak = m.HeapSys - m.HeapReleased
				}
				if c.release {
					debug.FreeOSMemory()
				}
			}
			wall := time.Since(start)
			cpu := gcCPUSeconds() - cpu0
			var after runtime.MemStats
			runtime.ReadMemStats(&after)
			t.Logf("ballast=%2dMB | %-42s | live(items)=%5.1fMB | peak heap-held=%5.1fMB | idle heap-held=%5.1fMB | GCs/tick=%5.1f | GC cpu/tick=%7.2fms | wall/tick=%7.2fms",
				ballastMB, c.name, float64(live)/1e6, float64(peak)/1e6, float64(after.HeapSys-after.HeapReleased)/1e6,
				float64(after.NumGC-before.NumGC)/ticks, cpu*1000/ticks, float64(wall.Milliseconds())/ticks)
			runtime.KeepAlive(ballast)
		}
	}
}
