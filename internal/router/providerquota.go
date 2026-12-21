package router

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

// Only complete provider diagnostic lines from a failed consumer's output are
// recognized. Quoted prose, item bodies mentioning quota, generic 429s and
// ambiguous reset hints must not become durable provider holds.
func providerQuotaFailure(tail string) bool {
	// Require the whole diagnostic, not a matching line embedded in item/model prose.
	line := strings.ToLower(strings.TrimSpace(tail))
	if strings.ContainsAny(line, "\n\r") {
		return false
	}
	// Observed suffix is informational, never a reset authority.
	if strings.HasPrefix(line, "you've hit your monthly spend limit · raise it at claude.ai/settings/usage?") {
		return true
	}
	switch line {
	case "you've hit your monthly spend limit", "you've hit your monthly spend limit.",
		"error: you've hit your monthly spend limit", "error: you've hit your monthly spend limit.",
		"error: monthly spend limit reached", "monthly spend limit reached":
		return true
	}
	return false
}

// usageLimitWait is the fixed pause after a Codex usage-limit exit. The reset
// date in the provider's text is shown, never parsed for control: a refused
// launch costs nothing, and an hourly try notices credits bought early.
const usageLimitWait = time.Hour

var usageLimitRE = regexp.MustCompile(`^(?:error: )?you['’]ve hit your usage limit\.(?: visit \S+ to purchase more credits\.?)?(?: (?:or )?try again (?:at|in) .+)?$`)

// usageLimitLine returns the provider's diagnostic only when it is the LAST
// non-empty line of the output; the same words earlier in a prompt, item body or
// model prose do not match. Callers must also require a failed exit.
func usageLimitLine(tail string) (string, bool) {
	lines := strings.Split(strings.TrimRight(tail, " \t\r\n"), "\n")
	last := strings.TrimSpace(lines[len(lines)-1])
	return last, usageLimitRE.MatchString(strings.ToLower(last))
}

// usageLimitExit is the one shared scorer for both dispatch paths. When the
// consumer failed with the usage-limit line it returns the lane detail and the
// next allowed dispatch time, and logs one line. It never touches the fruitless
// count or the durable quota hold; the callers keep them.
func usageLimitExit(agent, tail string, exitErr error) (detail string, next time.Time, ok bool) {
	return usageLimitExitAt(agent, tail, exitErr, time.Now())
}

// usageLimitExitAt bases the retry deadline on the observed child exit, not on
// a later queue or ledger read that may have delayed scoring. A zero timestamp
// means the exit time is unknown and retains the existing conservative policy.
func usageLimitExitAt(agent, tail string, exitErr error, exitedAt time.Time) (detail string, next time.Time, ok bool) {
	line, ok := usageLimitLine(tail)
	if !ok || exitErr == nil {
		return "", time.Time{}, false
	}
	if exitedAt.IsZero() {
		exitedAt = time.Now()
	}
	next = exitedAt.Add(usageLimitWait)
	log.Printf("lane %s: provider usage limit hit: %s; not counted as fruitless; estimated retry time %s (sleep can extend wait)", agent, line, next.UTC().Format(time.RFC3339))
	return "the account on this Mac is out of usage; provider says: " + line + "; this lane retries hourly by itself", next, true
}

func knownExitedFailure(tail string, exitErr error) string {
	k := KnownFailure(tail)
	if (k == OutcomeProviderQuota || k == OutcomeUsageLimit) && exitErr == nil {
		return ""
	}
	return k
}

type providerQuotaRecovery struct {
	Generation uint64    `json:"generation"`
	At         time.Time `json:"at"`
	Evidence   string    `json:"evidence"`
}

type providerQuotaRecord struct {
	Generation          uint64                  `json:"generation"`
	AvailableGeneration uint64                  `json:"available_generation,omitempty"`
	Recoveries          []providerQuotaRecovery `json:"recovery_history,omitempty"`
	History             []time.Time             `json:"failure_history,omitempty"`
	BlockedAt           time.Time               `json:"blocked_at"`
	AvailableAt         time.Time               `json:"available_at,omitempty"`
	Evidence            string                  `json:"availability_evidence,omitempty"`
}

func providerQuotaPath(agent string) (string, error) {
	if agent == "" || agent == "." || agent == ".." || strings.ContainsAny(agent, "/\\") {
		return "", fmt.Errorf("invalid quota lane")
	}
	path := dispatchLedgerPath(agent)
	if path == "" {
		return "", fmt.Errorf("dispatch directory unavailable")
	}
	return path + ".quota.json", nil
}
func readProviderQuota(agent string) (providerQuotaRecord, error) {
	var r providerQuotaRecord
	p, e := providerQuotaPath(agent)
	if e != nil {
		return r, e
	}
	b, e := os.ReadFile(p)
	if os.IsNotExist(e) {
		return r, nil
	}
	if e != nil {
		return r, e
	}
	e = json.Unmarshal(b, &r)
	if e == nil && r.BlockedAt.IsZero() {
		e = fmt.Errorf("invalid quota record")
	}
	return r, e
}
func writeProviderQuota(agent string, r providerQuotaRecord) error {
	p, e := providerQuotaPath(agent)
	if e != nil {
		return e
	}
	if e = os.MkdirAll(filepath.Dir(p), 0700); e != nil {
		return e
	}
	b, e := json.Marshal(r)
	if e != nil {
		return e
	}
	f, e := os.CreateTemp(filepath.Dir(p), ".quota-")
	if e != nil {
		return e
	}
	defer os.Remove(f.Name())
	if _, e = f.Write(b); e == nil {
		e = f.Sync()
	}
	ce := f.Close()
	if e == nil {
		e = ce
	}
	if e != nil {
		return e
	}
	if e = os.Rename(f.Name(), p); e != nil {
		return e
	}
	dir, e := os.Open(filepath.Dir(p))
	if e != nil {
		return e
	}
	defer dir.Close()
	return dir.Sync()
}

// A separate stable lock inode protects rename-based state replacement across
// processes. The lock covers local read/write/fsync only, never consumer work.
func withProviderQuotaLock(agent string, fn func() error) (resultErr error) {
	p, e := providerQuotaPath(agent)
	if e != nil {
		return e
	}
	if e = os.MkdirAll(filepath.Dir(p), 0700); e != nil {
		return e
	}
	f, e := os.OpenFile(p+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if e != nil {
		return e
	}
	defer f.Close()
	// Normal read/fsync/rename operations may briefly contend, but the
	// controller must never wait indefinitely and lose its heartbeat.
	lockDeadline := time.Now().Add(200 * time.Millisecond)
	for {
		e = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if e == nil {
			break
		}
		if (e != syscall.EWOULDBLOCK && e != syscall.EAGAIN) || !time.Now().Before(lockDeadline) {
			return fmt.Errorf("quota state busy: %w", e)
		}
		time.Sleep(5 * time.Millisecond)
	}
	defer func() {
		if unlockErr := syscall.Flock(int(f.Fd()), syscall.LOCK_UN); resultErr == nil && unlockErr != nil {
			resultErr = fmt.Errorf("unlock provider quota state: %w", unlockErr)
		}
	}()
	return fn()
}

// observeProviderQuotaExit is independent of queue-progress scoring: a
// consumer may have acknowledged work before the provider refuses its next
// request. Keep that real progress, but never use it as proof of availability.
func observeProviderQuotaExit(agent, tail string, exitErr error) (bool, error) {
	if knownExitedFailure(tail, exitErr) != OutcomeProviderQuota {
		return false, nil
	}
	return true, recordProviderQuota(agent)
}

// Check the writable/syncable durable state path BEFORE starting a consumer.
// A persistence outage must not become a restart-and-paid-retry loop.
func checkProviderQuotaStorage(agent string) error {
	return withProviderQuotaLock(agent, func() error {
		p, e := providerQuotaPath(agent)
		if e != nil {
			return e
		}
		f, e := os.CreateTemp(filepath.Dir(p), ".quota-probe-")
		if e != nil {
			return e
		}
		name := f.Name()
		defer os.Remove(name)
		e = f.Sync()
		ce := f.Close()
		if e != nil {
			return e
		}
		if ce != nil {
			return ce
		}
		return nil
	})
}
func recordProviderQuota(agent string) error {
	return withProviderQuotaLock(agent, func() error {
		r, e := readProviderQuota(agent)
		if e != nil {
			return e
		}
		r.Generation++
		r.BlockedAt = time.Now().UTC()
		r.History = append(r.History, r.BlockedAt)
		return writeProviderQuota(agent, r)
	})
}
func providerQuotaBlocked(agent string) (bool, error) {
	// Read errors are always a hold, including malformed state after restart.
	r, e := readProviderQuota(agent)
	if e != nil {
		return true, e
	}
	return !r.BlockedAt.IsZero() && (r.Generation == 0 || r.AvailableGeneration != r.Generation), nil
}

// RecordProviderAvailability requires the exact failure generation independently
// inspected by the custodian. A stale recovery can NEVER clear a newer failure.
func RecordProviderAvailability(agent, evidence string, generation uint64) error {
	if strings.TrimSpace(evidence) == "" {
		return fmt.Errorf("availability evidence reference required")
	}
	return withProviderQuotaLock(agent, func() error {
		r, e := readProviderQuota(agent)
		if e != nil {
			return e
		}
		if r.BlockedAt.IsZero() || generation == 0 || r.Generation != generation {
			return fmt.Errorf("quota failure generation changed or missing; inspect current state")
		}
		r.AvailableAt = time.Now().UTC()
		r.AvailableGeneration = generation
		r.Evidence = evidence
		r.Recoveries = append(r.Recoveries, providerQuotaRecovery{Generation: generation, At: r.AvailableAt, Evidence: evidence})
		return writeProviderQuota(agent, r)
	})
}
