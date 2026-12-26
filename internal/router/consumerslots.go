package router

import (
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// Host-wide consumer concurrency cap. Each wake loop is nearly free when idle (a
// 2-minute probe cost 0.05 CPU-seconds); the CPU on a busy Mac is the headless
// consumers it spawns, each a full agent session. Lane gates are per-lane, so six
// lanes could each run one. This caps how many run at once on the host: a lane
// whose turn it is simply waits for the next tick (the wake is level-triggered, so
// nothing is lost, only paced).

const HoldSlots = "slots" // the host is already running its maximum number of consumers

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

// Consumer markers and pending launches share one host directory. Admission
// fails closed if it cannot inventory that directory. Status reads never
// reclaim a reservation: only an admission holding the host lock may do so.
func countConsumerSlots(root, agent string, reclaim bool) (int, error) {
	entries, err := os.ReadDir(root)
	// A status probe can precede creation of the first dispatch directory.
	// Mutating admission must always have an inventory under its host lock.
	if !reclaim && os.IsNotExist(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	own := filepath.Base(consumerPIDFilePath(root, agent))
	n := 0
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, "wake-consumer-") {
			continue
		}
		path := filepath.Join(root, name)
		if marker, _, ok := strings.Cut(name, ".pid.pending-"); ok {
			alive, e := pendingConsumer(path, reclaim)
			if e != nil {
				log.Printf("router: counting unreadable reservation %q as one occupied slot: %v", name, e)
				alive = true
			}
			if alive {
				if marker+".pid" == own && agent != "" {
					return 0, fmt.Errorf("%w: dispatch already reserved", errSlotsBusy)
				}
				n++
			}
			continue
		}
		if name == own || !strings.HasSuffix(name, ".pid") {
			continue
		}
		data, e := os.ReadFile(path)
		if os.IsNotExist(e) {
			continue
		}
		if e != nil {
			log.Printf("router: counting unreadable marker %q as one occupied slot: %v", name, e)
			n++
			continue
		}
		line, started, _ := strings.Cut(strings.TrimSpace(string(data)), "\n")
		pid, e := strconv.Atoi(strings.TrimSpace(line))
		if e != nil || pid < minAgentPID {
			log.Printf("router: counting invalid marker %q as one occupied slot", name)
			n++
			continue
		}
		if !DeadByOSTruth(PIDStateOf(pid, strings.TrimSpace(started))) {
			n++
		}
	}
	return n, nil
}

func runningConsumersExcept(root, agent string) int {
	n, err := countConsumerSlots(root, agent, false)
	if err != nil {
		log.Printf("router: holding dispatch: cannot count consumers: %v", err)
		return maxConcurrentConsumers() + 1
	}
	return n
}

var errSlotsBusy = errors.New("consumer slots full")

// A reservation survives the dispatcher's death. Only the launcher writes
// the provisional PID. Never signal a process using this unsigned start
// identity; only the normal PID marker supports adoption and termination.
type consumerReservation struct{ file *os.File }

func (slot consumerReservation) close() {
	if err := os.Remove(slot.file.Name()); err != nil && !os.IsNotExist(err) {
		log.Printf("router: release reservation: %v", err)
	}
	if err := slot.file.Close(); err != nil {
		log.Printf("router: close reservation: %v", err)
	}
}

func reserveConsumerSlot(root, agent string, limit int) (consumerReservation, error) {
	n, err := countConsumerSlots(root, agent, true)
	if err != nil {
		return consumerReservation{}, fmt.Errorf("count consumers: %w", err)
	}
	if n >= limit {
		return consumerReservation{}, fmt.Errorf("%w (%d/%d)", errSlotsBusy, n, limit)
	}
	if admitAfterAdoptMiss != nil {
		admitAfterAdoptMiss()
	}
	f, err := os.CreateTemp(root, filepath.Base(consumerPIDFilePath(root, agent))+".pending-")
	if err != nil {
		return consumerReservation{}, fmt.Errorf("reserve consumer: %w", err)
	}
	slot := consumerReservation{file: f}
	if err = holdPending(f); err != nil {
		slot.close()
		return consumerReservation{}, err
	}
	return slot, nil
}

// An interruption after marker publication can count the same worker twice.
// An orphan receipt has no start signature and a reused PID can keep its
// place occupied. Both cases temporarily reduce available capacity.
//
// An empty reservation is reclaimable after the grace period only when
// neither the dispatcher nor its pre-exec child still owns the descriptor.
// A recorded PID continues to consume capacity until OS truth says gone.
func pendingConsumer(path string, reclaim bool) (bool, error) {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return false, err
	}
	if time.Since(info.ModTime()) < 5*time.Second {
		return true, nil
	}
	if err = holdPending(f); err != nil {
		if errors.Is(err, errSlotsBusy) {
			return true, nil
		}
		return false, err
	}
	// A partially written PID must not be interpreted as a smaller PID.
	var buf [32]byte
	n, err := f.Read(buf[:])
	if err != nil && !errors.Is(err, io.EOF) {
		return false, err
	}
	pid, parseErr := strconv.Atoi(strings.TrimSpace(string(buf[:n])))
	if parseErr != nil || pid < minAgentPID || info.Size() >= int64(len(buf)) {
		// No child claimed an empty file. Only malformed, nonempty
		// receipts need the longer uncertainty window.
		if info.Size() != 0 && time.Since(info.ModTime()) < time.Hour {
			return false, fmt.Errorf("missing or malformed provisional pid")
		}
	} else if !DeadByOSTruth(PIDStateOf(pid, "")) {
		return true, nil
	}
	if reclaim {
		if err = os.Remove(path); err != nil && !os.IsNotExist(err) {
			return false, err
		}
	}
	return false, nil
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

func hostConsumerSlotsFull(routerRoot, agentID, prefix string, depth int) bool {
	if !consumerSlotsFull(routerRoot, agentID) {
		return false
	}
	log.Printf("%s: dispatch held — %d consumer(s) already running on this host (max %d); will retry (inbox depth %d)",
		prefix, runningConsumersExcept(routerRoot, agentID), maxConcurrentConsumers(), depth)
	return true
}

// ConsumerSlotUsage reports how many consumers run on this host (all lanes) and the
// cap, for status surfaces.
func ConsumerSlotUsage(routerRoot string) (running, max int) {
	return runningConsumersExcept(routerRoot, ""), maxConcurrentConsumers()
}
