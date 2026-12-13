package router

import (
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
)

// Host-wide consumer concurrency cap. Each wake loop is nearly free when idle (a
// 2-minute probe cost 0.05 CPU-seconds); the CPU on a busy Mac is the headless
// consumers it spawns, each a full agent session. Lane gates are per-lane, so six
// lanes could each run one. This caps how many run at once on the host: a lane
// whose turn it is simply waits for the next tick (the wake is level-triggered, so
// nothing is lost, only paced).

const HoldSlots = "slots" // the host is already running its maximum number of consumers

var consumerSlotScanMu sync.RWMutex
var consumerSlotAfterIntentScanFn = func() {}

func getConsumerSlotAfterIntentScanFn() func() {
	consumerSlotScanMu.RLock()
	defer consumerSlotScanMu.RUnlock()
	return consumerSlotAfterIntentScanFn
}

func setConsumerSlotAfterIntentScanFn(fn func()) {
	consumerSlotScanMu.Lock()
	defer consumerSlotScanMu.Unlock()
	if fn == nil {
		fn = func() {}
	}
	consumerSlotAfterIntentScanFn = fn
}

// maxConcurrentConsumers is SIRSI_MAX_CONSUMERS if set, else one per five cores
// (at least one): 2 on a 10-core Mac, 3 on an 18-core one.
func maxConcurrentConsumers() int {
	if v, err := strconv.Atoi(strings.TrimSpace(os.Getenv("SIRSI_MAX_CONSUMERS"))); err == nil && v > 0 {
		return v
	}
	if n := runtime.NumCPU() / 5; n > 1 {
		return n
	}
	return 1
}

// runningConsumersExcept counts consumers alive on this host (from the per-lane pid
// markers in the router root), not counting agentID's own marker.
func runningConsumersExcept(routerRoot, agentID string) int {
	n := 0
	own := filepath.Base(consumerPIDFilePath(routerRoot, agentID))
	counted := make(map[string]bool)
	// Publishers install the marker before removing the intent. Scan intents
	// first so an intent-to-marker transition cannot fall between these scans.
	intents, _ := filepath.Glob(filepath.Join(routerRoot, "wake-consumer-*.pid.intent"))
	for _, intent := range intents {
		marker := strings.TrimSuffix(intent, ".intent")
		if filepath.Base(marker) == own || counted[marker] {
			continue
		}
		counted[marker] = true
		n++ // an unresolved admission may still have a live consumer
	}
	getConsumerSlotAfterIntentScanFn()()
	matches, _ := filepath.Glob(filepath.Join(routerRoot, "wake-consumer-*.pid"))
	for _, m := range matches {
		if filepath.Base(m) == own || counted[m] {
			continue
		}
		data, err := os.ReadFile(m)
		if err != nil {
			n++ // an unreadable marker is not proof that a slot is free
			counted[m] = true
			continue
		}
		pid, started, err := parseConsumerMarker(data)
		if err != nil {
			n++ // preserve capacity when marker identity is uncertain
			counted[m] = true
			continue
		}
		if !DeadByOSTruth(PIDStateOf(pid, started)) {
			n++
			counted[m] = true
		}
	}
	return n
}

// consumerSlotsFull reports whether starting another consumer would exceed the host
// cap. Quiet: the caller logs.
func consumerSlotsFull(routerRoot, agentID string) bool {
	limit := maxConcurrentConsumers()
	if consumerHasReservedSlot(routerRoot, agentID) {
		limit++ // one reserved slot beyond the cap, shared by every flagged lane
	}
	return runningConsumersExcept(routerRoot, agentID) >= limit
}

// consumerHasReservedSlot reports whether the lane's registry entry carries
// consumer.reserved_slot. An unreadable registry or an unknown lane is "no":
// the cap stays the cap.
func consumerHasReservedSlot(routerRoot, agentID string) bool {
	reg, err := LoadRegistry(routerRoot)
	if err != nil {
		return false
	}
	cfg, err := reg.Lookup(agentID)
	return err == nil && cfg != nil && cfg.Consumer.ReservedSlot
}

func hostConsumerSlotsFull(routerRoot, agentID string, depth int) bool {
	if !consumerSlotsFull(routerRoot, agentID) {
		return false
	}
	log.Printf("wake-loop %s: dispatch held — %d consumer(s) already running on this host (max %d); will retry (inbox depth %d)",
		agentID, runningConsumersExcept(routerRoot, agentID), maxConcurrentConsumers(), depth)
	return true
}

// ConsumerSlotUsage reports how many consumers run on this host (all lanes) and the
// cap, for status surfaces.
func ConsumerSlotUsage(routerRoot string) (running, max int) {
	return runningConsumersExcept(routerRoot, ""), maxConcurrentConsumers()
}
