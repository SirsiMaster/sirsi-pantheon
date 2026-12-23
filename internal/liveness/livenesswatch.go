// Package liveness — the OS-level (launchd) liveness watch.
//
// The router conduit, the gemma generation broker, and the menubar are watched
// today only by Claude-app scheduled tasks: those survive a session close but
// NOT a full OS reboot until a human relaunches the app. A prior memory-pressure
// incident was associated with scheduled-task sessions, but that does not prove
// each run leaks a session or establish session-level causation. This
// LaunchAgent is OS-managed (RunAtLoad + StartInterval), needs no Claude app, and spawns NO
// Claude session. Routed by claude-home;
// canon A32 (overseer) + the launchd-durability item. Decision: this is the thin
// liveness+alert safety net ONLY — it never runs the router's heavy passes.
//
// Load-bearing safety (A32/ADR-040): Run() is strictly read-and-route. It NEVER
// signals, kills, resizes, or restarts any process, never touches /Applications,
// and never acts on an unverified PID. Remediation stays with the owner (routed
// as one non-duplicate item) and the existing governors — the watch only sees.
package liveness

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/SirsiMaster/sirsi-pantheon/internal/dispatch"
	"github.com/SirsiMaster/sirsi-pantheon/internal/gemma"
	"github.com/SirsiMaster/sirsi-pantheon/internal/guard"
	"github.com/SirsiMaster/sirsi-pantheon/internal/platform"
	"github.com/SirsiMaster/sirsi-pantheon/internal/reaper"
)

// Label is the LaunchAgent label for the liveness watch.
const Label = "ai.sirsi.liveness-watch"

// StartInterval is how often launchd fires the watch (~15 min): frequent enough
// to catch a wedge within one cadence, rare enough to cost nothing.
const StartInterval = 900

// probeTimeout bounds the gemma generation probe. Longer than a healthy answer,
// short enough that a wedged broker (>30s to first token) reads as wedged. var
// (not const) so tests can shrink it to exercise the timeout/retry path fast.
var probeTimeout = 30 * time.Second

// minWeightedBytes is the Metal-allocation floor below which a running broker
// is treated as weightless — no model loaded onto the GPU. Any serious gemma
// model (even the smallest 2B variant) allocates several GB via MLX; an
// allocation under this floor cannot be serving real inference regardless of
// what a bare /health 200 implies. Read from mlx_active_bytes — the number MLX
// itself reports as currently allocated, not inferred from a proxy metric.
//
// Superseded 2026-08-06 (PRD R6, sirsi-pantheon-fabric
// docs/prd/SNE_HETEROGENEOUS_COMPUTE.md): this used to be an RSS floor
// (minWeightedRSSKB) whose comment claimed it "can never false-positive on a
// loaded model." That claim was false — measured the same day, broker RSS was
// 4.2 GB while mlx_active_bytes was 24.9-31.4 GB, a 27 GB gap RSS cannot see in
// either direction. minWeightedRSSKB is retained ONLY as the fallback for when
// /health itself is unreachable (see brokerMLXBytesFn below).
const minWeightedBytes = 1 * 1024 * 1024 * 1024 // 1 GB

// minWeightedRSSKB is the fallback RSS floor (in KB), used only when the
// broker's /health endpoint cannot be reached (port file present but the
// process is not actually answering). See minWeightedBytes.
const minWeightedRSSKB = 1 * 1024 * 1024 // 1 GB in KB

// WeightsAbsentSentinel is the canonical marker embedded in ProbeGemmaState's
// GemmaWedged detail string when the broker process is running but has no model
// weights loaded (RSS below the weight floor). Exported so the self-healing
// duty in internal/router/gemmaliveness.go can match it without duplicating the
// string — a restart cannot fix this class of wedge.
const WeightsAbsentSentinel = "weights likely absent"

// brokerRSSFn reads the RSS (in KB) of the gemma broker process. Returns 0 if
// the PID file is absent or the process cannot be queried. Injectable (A16/A21)
// so tests can stub it without a live process.
var (
	brokerRSSMu sync.RWMutex
	brokerRSSFn = defaultBrokerRSS
)

func getBrokerRSSFn() func(pidFile string) int64 {
	brokerRSSMu.RLock()
	defer brokerRSSMu.RUnlock()
	return brokerRSSFn
}

func setBrokerRSSFn(fn func(pidFile string) int64) {
	brokerRSSMu.Lock()
	defer brokerRSSMu.Unlock()
	brokerRSSFn = fn
}

// brokerMLXBytesFn reads the broker's true current Metal allocation from its
// own /health endpoint (guard.BrokerMLXActiveBytes — mlx_active_bytes).
// Returns ok=false when the broker is unreachable, in which case the caller
// falls back to brokerRSSFn. Injectable (A16/A21) so tests can stub it
// without a live broker.
var (
	brokerMLXMu      sync.RWMutex
	brokerMLXBytesFn = guard.BrokerMLXActiveBytes
)

func getBrokerMLXBytesFn() func() (int64, bool) {
	brokerMLXMu.RLock()
	defer brokerMLXMu.RUnlock()
	return brokerMLXBytesFn
}

func setBrokerMLXBytesFn(fn func() (int64, bool)) {
	brokerMLXMu.Lock()
	defer brokerMLXMu.Unlock()
	brokerMLXBytesFn = fn
}

// defaultBrokerRSS reads the PID from pidFile and returns the process RSS in KB
// via `ps -o rss=`. Returns 0 on any error — fail-open (never falsely reap a
// live broker because the PID file is missing or ps is unavailable).
func defaultBrokerRSS(pidFile string) int64 {
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		return 0
	}
	pid := strings.TrimSpace(string(raw))
	if pid == "" {
		return 0
	}
	out, err := exec.Command("ps", "-o", "rss=", "-p", pid).Output()
	if err != nil {
		return 0
	}
	rss, err := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
	if err != nil {
		return 0
	}
	return rss
}

// PlistPath is where the LaunchAgent is written (per-user).
func PlistPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "Library", "LaunchAgents", Label+".plist")
}

// Installed reports whether the LaunchAgent plist is in place. macOS only.
func Installed() bool {
	return runtime.GOOS == "darwin" && fileExists(PlistPath())
}

func fileExists(p string) bool {
	if p == "" {
		return false
	}
	_, err := os.Stat(p)
	return err == nil
}

// PlistContent renders the LaunchAgent. RunAtLoad fires it once at login/load;
// StartInterval repeats it. KeepAlive is deliberately ABSENT: the watch runs and
// exits, so KeepAlive would restart it in a tight loop. WorkingDirectory pins the
// repo root so the router root under .agents/idea-router/ resolves.
func PlistContent(sirsiBin, workDir string) string {
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>%[1]s</string>
	<key>WorkingDirectory</key>
	<string>%[3]s</string>
	<key>ProgramArguments</key>
	<array>
		<string>%[2]s</string>
		<string>liveness-watch</string>
		<string>run</string>
	</array>
	<key>RunAtLoad</key>
	<true/>
	<key>StartInterval</key>
	<integer>%[4]d</integer>
	<key>StandardOutPath</key>
	<string>/tmp/sirsi-liveness-watch.log</string>
	<key>StandardErrorPath</key>
	<string>/tmp/sirsi-liveness-watch.err</string>
	<key>ProcessType</key>
	<string>Background</string>
</dict>
</plist>
`, Label, sirsiBin, workDir, StartInterval)
}

// Install writes the LaunchAgent and loads it so the watch runs now and at every
// login. macOS only; idempotent (a re-install reloads). Returns a status line.
func Install(sirsiBin, workDir string) (string, error) {
	if runtime.GOOS != "darwin" {
		return "liveness watch is macOS only", nil
	}
	if sirsiBin == "" {
		return "", fmt.Errorf("sirsi binary path could not be resolved")
	}
	path := PlistPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(path, []byte(PlistContent(sirsiBin, workDir)), 0o644); err != nil {
		return "", err
	}
	// Reload: unload first so a re-install picks up changes (ignore the not-loaded error).
	_ = exec.Command("launchctl", "unload", path).Run()
	if err := exec.Command("launchctl", "load", path).Run(); err != nil {
		return "", fmt.Errorf("wrote LaunchAgent but launchctl load failed: %w", err)
	}
	return "liveness watch installed and started (fires now + every " + strconv.Itoa(StartInterval/60) + " min)", nil
}

// Uninstall unloads and removes the LaunchAgent. Idempotent.
func Uninstall() (string, error) {
	path := PlistPath()
	_ = exec.Command("launchctl", "unload", path).Run()
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return "", err
	}
	return "liveness watch uninstalled", nil
}

// Finding is one liveness signal read by Run.
type Finding struct {
	Check   string // "gemma-broker" | "menubar" | "memory-death"
	OK      bool
	Detail  string
	Fixable bool   // an owner-fixable, currently-actionable blocker (route it)
	Title   string // deterministic router title for dedup (empty when OK)
	Body    string // routed instructions when !OK && Fixable
}

// Run performs the liveness checks and routes ONE non-duplicate item to owner
// for the worst current owner-fixable blocker. routerRoot is the idea-router
// root (…/.agents/idea-router). Read-and-route only — never kills a process.
func Run(routerRoot string, w io.Writer) error {
	return runWithObservationProviders(routerRoot, w, os.Hostname, time.Now, currentLivenessFindings)
}

// RunWithGeneration is Run with the explicit generation probe in place of the
// health-only one. For a person who asked (`--probe-generation`); it may load
// the model. The scheduled LaunchAgent never calls it.
func RunWithGeneration(routerRoot string, w io.Writer) error {
	return runWithObservationProviders(routerRoot, w, os.Hostname, time.Now, func(home string) []Finding {
		return livenessFindings(home, probeGemmaGeneration)
	})
}

func currentLivenessFindings(home string) []Finding { return livenessFindings(home, probeGemma) }

func livenessFindings(home string, gemma func(string) Finding) []Finding {
	// Preserve severity order: broker, sampled memory spiral, session-candidate
	// count, then menubar. These are separate signals; candidate counts alone do
	// not establish the cause of memory pressure.
	return []Finding{
		probeLaunchdDisabled(),
		gemma(home),
		probeMemoryDeath(),
		probeSessionLeak(),
		probeMenubar(),
	}
}

func runWithObservationProviders(routerRoot string, w io.Writer, hostname func() (string, error), now func() time.Time, probeFindings func(home string) []Finding) error {
	observationStartedAt := now().UTC()
	host, err := hostname()
	if err != nil || strings.TrimSpace(host) == "" {
		host = "unavailable"
	}
	home, _ := os.UserHomeDir()
	findings := probeFindings(home)
	observationFinishedAt := now().UTC()

	for _, f := range findings {
		status := "ok"
		if !f.OK {
			status = "WEDGED"
		}
		fmt.Fprintf(w, "%-14s %-7s %s\n", f.Check, status, f.Detail)
	}

	// Route the single worst blocker (order = severity: broker, then memory, then
	// menubar). One item per pass, deduplicated against the open `user` inbox so a
	// persistent wedge does not flood the router every 15 minutes.
	worst := pickWorst(findings)
	if worst == nil {
		return nil
	}
	// Route to the agent that OWNS the remediation, not the owner queue (owner
	// standing correction 2026-07-24: liveness + machine-health remediation
	// belongs to Pantheon, not `user`). Every machine-health condition here —
	// a wedged broker, a memory spiral, a leaked-session pileup, a dead menubar
	// — is one codex-pantheon now remediates under A32/ADR-040 (broker
	// right-size/restart, safe caller-protected reap, launchd kickstart). Only
	// a genuinely owner-only condition (none today) would fall through to user.
	recipient := recipientFor(worst.Check)

	// Send through the ONE dispatch facade, never internal/work directly. A raw
	// work.Send writes items/<id>.md with no store row at all — which post-cutover
	// means the alert never reaches the wake path (consumers block on `router
	// wait`, which reads the store) while still piling into the legacy file dir
	// that observers union back in as phantom open work. This was the last
	// file-only writer in the tree.
	f, err := dispatch.OpenRoot(routerRoot)
	if err != nil {
		return fmt.Errorf("route blocker: open dispatch: %w", err)
	}
	defer func() { _ = f.Close() }()

	if hasOpen(f, recipient, worst.Title) {
		fmt.Fprintf(w, "route          skip    already open: %q\n", worst.Title)
		return nil
	}
	body := routedObservationBody(*worst, host, observationStartedAt, observationFinishedAt)
	res, err := f.Send("horus", recipient, worst.Title, "decision", body)
	if err != nil {
		return fmt.Errorf("route blocker: %w", err)
	}
	fmt.Fprintf(w, "route          sent    %s → %s (%s)\n", worst.Title, recipient, res.ID)
	return nil
}

const maxRoutedFindingDetailContentBytes = 2048

// routedObservationBody preserves the finding's generic guidance and adds only
// the measured detail and its bounded watch-pass provenance. This observation
// does not authorize a repair; the recipient must verify current state.
func routedObservationBody(f Finding, host string, observedFrom, observedThrough time.Time) string {
	if strings.TrimSpace(host) == "" {
		host = "unavailable"
	}
	detail := boundedRoutedFindingDetail(f.Detail)
	if detail == "" {
		detail = "[probe returned no detail]"
	}
	return fmt.Sprintf("%s\n\nMeasured observation (not current action authority):\nHost: %s\nObservation bracket UTC: %s through %s\nFinding detail: %s\nRecheck the current state and exact target before acting.",
		f.Body, host, observedFrom.UTC().Format(time.RFC3339Nano), observedThrough.UTC().Format(time.RFC3339Nano), detail)
}

func boundedRoutedFindingDetail(detail string) string {
	if len(detail) <= maxRoutedFindingDetailContentBytes {
		return detail
	}
	var b strings.Builder
	for _, r := range detail {
		if b.Len()+utf8.RuneLen(r) > maxRoutedFindingDetailContentBytes {
			break
		}
		b.WriteRune(r)
	}
	return b.String() + "… [truncated]"
}

// recipientFor maps a finding's Check to the agent that owns its remediation.
// Machine-health conditions go to codex-pantheon (which fixes them under
// A32/ADR-040 — claude-pantheon retired 2026-10-15, owner correction: no
// such lane exists); anything unclassified falls through to `user` so a
// novel condition still reaches the owner rather than being silently
// misrouted.
func recipientFor(check string) string {
	switch check {
	case "gemma-broker", "memory-death", "session-leak", "menubar", "launchd-disabled":
		return "codex-pantheon"
	default:
		return "owner"
	}
}

// pickWorst returns the highest-severity fixable non-OK finding, or nil.
// Severity order is the findings slice order in Run: broker > memory > menubar.
func pickWorst(fs []Finding) *Finding {
	for i := range fs {
		if !fs[i].OK && fs[i].Fixable {
			return &fs[i]
		}
	}
	return nil
}

// hasOpen reports whether the recipient already has an open item with this
// title. It reads through the same facade the send goes through — reading files
// while writing the store is what let a persistent blocker re-alert on every
// 15-minute tick: the dedupe could never see its own previous send.
func hasOpen(f *dispatch.Facade, agent, title string) bool {
	items, err := f.Inbox(agent)
	if err != nil {
		return false // can't read the inbox → don't suppress the alert
	}
	for _, it := range items {
		if it.Title == title {
			return true
		}
	}
	return false
}

// GemmaStatus classifies the broker's liveness for consumers that need to ACT on
// it (the router's self-healing gemma-liveness duty), not just alert.
type GemmaStatus int

const (
	// GemmaHealthy — answered a real generation.
	GemmaHealthy GemmaStatus = iota
	// GemmaDown — nothing is serving: no port file, or the connection is refused.
	// The correct restore is to START the broker.
	GemmaDown
	// GemmaWedged — the port responds but the broker is not generating (non-200,
	// zero tokens produced, abnormal finish_reason, or slower than probeTimeout).
	// "Health lies" — /v1/models can return 200 while completions return nothing
	// (2026-07-17). The correct restore is a GRACEFUL restart (stop + start),
	// never a SIGKILL (A32/ADR-040).
	GemmaWedged
	// GemmaBusy — the broker timed out while the local self-hosted runner is
	// active. That is degraded capacity, not proof of a wedge; the watch must not
	// route a wedged item and the restore duty must not restart the broker.
	GemmaBusy
)

// probeRetryPause is the drain between a timed-out probe and its single retry.
// The broker serializes requests (mlx_lm.server), and the triage loop /
// gemma-worker / conduit keep it generating — so a probe that fires mid-request
// queues behind an in-flight generation and can exceed probeTimeout on a
// perfectly HEALTHY broker (observed live: 21.58s queued vs 0.39s idle). A short
// pause lets the blocking generation drain; the retry then answers fast, while a
// truly wedged broker fails both attempts.
var probeRetryPause = 3 * time.Second

var (
	runnerWorkerMu     sync.RWMutex
	runnerWorkerActive = defaultRunnerWorkerActive
)

func getRunnerWorkerActive() func() bool {
	runnerWorkerMu.RLock()
	defer runnerWorkerMu.RUnlock()
	return runnerWorkerActive
}

func setRunnerWorkerActive(fn func() bool) {
	runnerWorkerMu.Lock()
	defer runnerWorkerMu.Unlock()
	runnerWorkerActive = fn
}

func defaultRunnerWorkerActive() bool {
	return exec.Command("pgrep", "-f", "Runner.Worker").Run() == nil
}

// healthTimeout bounds the /health check. /health answers from memory and loads
// nothing, so a few seconds is generous. var so tests can shrink it.
var healthTimeout = 5 * time.Second

// gemmaPort reads the broker port file. A non-empty detail means Down.
func gemmaPort(home string) (int, string) {
	portRaw, err := os.ReadFile(filepath.Join(home, ".sirsi/gemma-server.port"))
	if err != nil {
		return 0, "no port file (broker not running)"
	}
	port, err := strconv.Atoi(strings.TrimSpace(string(portRaw)))
	if err != nil || port == 0 {
		return 0, "port file unreadable"
	}
	return port, ""
}

// ProbeGemmaState asks ONLY whether the local model service answers: one GET
// /health, which returns ok and loads nothing. It is the probe for every
// AUTOMATIC caller — the launchd liveness watch (every StartInterval) and the
// router's gemma-liveness duty — because the service unloads idle models, and a
// generation request from a scheduler reloads ~13 GB on every tick and keeps
// the model resident for good. Rule: no model is loaded automatically, and
// "no model loaded" is a healthy state — never an alarm, restart or reload.
//
// DETECTION LOST on the automatic path (deliberately, 2026-12-20): a service
// that answers /health but cannot generate (the "health lies" wedge, 2026-07-17)
// and the "weights likely absent" diagnosis are no longer seen automatically.
// Both remain available on demand via ProbeGemmaGeneration (`sirsi liveness-watch
// run --probe-generation`). A service that does not answer still reads Down or
// Wedged exactly as before.
func ProbeGemmaState(home string) (GemmaStatus, string) {
	port, detail := gemmaPort(home)
	if detail != "" {
		return GemmaDown, detail
	}
	start := time.Now()
	resp, err := (&http.Client{Timeout: healthTimeout}).Get(fmt.Sprintf("http://127.0.0.1:%d/health", port))
	if err != nil {
		if ne, ok := err.(net.Error); ok && ne.Timeout() {
			return GemmaWedged, fmt.Sprintf("/health gave no answer in %s (timed out)", time.Since(start).Round(time.Second))
		}
		return GemmaDown, fmt.Sprintf("connection failed in %s (%v)", time.Since(start).Round(time.Second), err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusServiceUnavailable && resp.Header.Get("Retry-After") != "" {
		return GemmaBusy, "HTTP 503 BUSY (Retry-After supplied; capacity backpressure, not a wedge)"
	}
	if resp.StatusCode != http.StatusOK {
		return GemmaWedged, fmt.Sprintf("/health HTTP %d (up but erroring)", resp.StatusCode)
	}
	return GemmaHealthy, "service answers /health (no generation requested; a loaded or unloaded model is both healthy)"
}

// ProbeGemmaGeneration runs a real chat completion against the broker and
// classifies the result. Health lies, so it generates and inspects the answer
// rather than trusting a 200. A single timeout can't distinguish WEDGED from
// merely BUSY (serialized behind real work), so a timed-out attempt is retried
// once. It LOADS THE MODEL if the service has unloaded it, so it is for explicit
// use by a person only — never a scheduler (see ProbeGemmaState).
func ProbeGemmaGeneration(home string) (GemmaStatus, string) {
	port, detail := gemmaPort(home)
	if detail != "" {
		return GemmaDown, detail
	}

	model := gemma.ResolveModel(home, "", false) // env > conf if Apollo lists it > Apollo's Gemma > conf > shared
	status, detail, timedOut := probeGemmaAttempt(port, model)
	if timedOut {
		// Busy vs wedged: let the blocking generation drain, then retry once.
		time.Sleep(probeRetryPause)
		status, detail, timedOut = probeGemmaAttempt(port, model)
		switch {
		case timedOut:
			if getRunnerWorkerActive()() {
				return GemmaBusy, detail + " (twice while self-hosted runner is active — degraded, not wedged)"
			}
			detail += " (twice — wedged, not just busy)"
		case status == GemmaHealthy:
			detail += " (on retry — broker was busy, not wedged)"
		}
	}
	if status != GemmaWedged {
		return status, detail
	}

	// The broker failed to generate. Before reporting a generic wedge, check
	// whether it can generate AT ALL — a broker with no model weights loaded
	// onto the GPU cannot, regardless of what a bare /health 200 implies, and
	// a restart cannot fix it when the HF cache is absent.
	//
	// This runs AFTER the generation probe, not before: weights load lazily on
	// the first request, so a freshly-restarted, idle-but-healthy broker
	// legitimately reports mlx_active_bytes==0 before ever being asked to
	// generate. Floor-first misread that as "weights absent", restarted a
	// working broker, and the restarted broker was — of course — idle again on
	// the next tick: a self-sustaining false-positive loop (measured
	// 2026-08-09, two firings 8m42s apart against a 900s interval; router item
	// 20260809-060146, evidence from claude-home). The functional probe is
	// truth for BOTH the idle-but-healthy case (passes here, floor never
	// consulted) and the weights-genuinely-absent case (fails here — a broker
	// with no weights cannot generate either), so gating the floor on a prior
	// generation failure keeps the "restart won't fix it" diagnosis without
	// the lazy-init false positive.
	//
	// Primary signal is mlx_active_bytes (ground truth, read from the broker's
	// own /health) — RSS is understated by up to 27 GB (measured 2026-08-06,
	// PRD R6) and can swing either side of any floor. RSS is used ONLY when
	// /health itself is unreachable, so the check still fails safe instead of
	// skipping entirely.
	if bytes, ok := getBrokerMLXBytesFn()(); ok {
		if bytes < minWeightedBytes {
			return GemmaWedged, fmt.Sprintf(
				"%s; broker mlx_active_bytes=%d MB is below the %d MB weight floor — model "+WeightsAbsentSentinel+"; "+
					"a restart will not fix this (check HF model cache and re-download weights)",
				detail, bytes/(1024*1024), minWeightedBytes/(1024*1024),
			)
		}
	} else {
		// /health unreachable even though the port file exists — fall back to
		// the RSS floor. Fail-open: if the PID file is missing or ps fails,
		// rss==0 and we skip the floor check rather than falsely classifying a
		// healthy broker as weightless.
		pidFile := filepath.Join(home, ".sirsi/gemma-server.pid")
		if rss := getBrokerRSSFn()(pidFile); rss > 0 && rss < minWeightedRSSKB {
			return GemmaWedged, fmt.Sprintf(
				"%s; broker RSS %d MB is below the %d MB weight floor (fallback: /health unreachable) — model "+WeightsAbsentSentinel+"; "+
					"a restart will not fix this (check HF model cache and re-download weights)",
				detail, rss/1024, minWeightedRSSKB/1024,
			)
		}
	}
	return status, detail
}

// probeGemmaAttempt is ONE generation probe. The third return is true ONLY when
// the request itself timed out — the busy-vs-wedged ambiguity ProbeGemmaState
// resolves with a retry — never for a decisive non-200 or zero-token result.
func probeGemmaAttempt(port int, model string) (GemmaStatus, string, bool) {
	body, _ := json.Marshal(map[string]any{
		"model":       model,
		"messages":    []map[string]string{{"role": "user", "content": "Reply with the single word: OK"}},
		"max_tokens":  32, // we assert on tokens-produced, not content, so a tiny budget is enough (cheap probe)
		"temperature": 0,
	})
	start := time.Now()
	cl := &http.Client{Timeout: probeTimeout}
	resp, err := cl.Post(fmt.Sprintf("http://127.0.0.1:%d/v1/chat/completions", port), "application/json", bytes.NewReader(body))
	if err != nil {
		// A timeout means the server is there but not answering in time (wedged
		// OR busy — the caller retries to tell them apart); anything else
		// (connection refused, no listener) means nothing is serving (down).
		if ne, ok := err.(net.Error); ok && ne.Timeout() {
			return GemmaWedged, fmt.Sprintf("no answer in %s (timed out)", time.Since(start).Round(time.Second)), true
		}
		return GemmaDown, fmt.Sprintf("connection failed in %s (%v)", time.Since(start).Round(time.Second), err), false
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusServiceUnavailable && resp.Header.Get("Retry-After") != "" {
		return GemmaBusy, "HTTP 503 BUSY (Retry-After supplied; capacity backpressure, not a wedge)", false
	}
	if resp.StatusCode != http.StatusOK {
		return GemmaWedged, fmt.Sprintf("HTTP %d (up but erroring)", resp.StatusCode), false
	}
	var out struct {
		Choices []struct {
			// A reasoning model (gemma-4) fills `reasoning` first, then `content`.
			// At a small max_tokens the whole budget is spent in `reasoning` and
			// `content` is legitimately empty on a perfectly healthy broker — so
			// "empty content" is a MODEL-BEHAVIOR assumption, not a liveness fact.
			Message struct {
				Content   string `json:"content"`
				Reasoning string `json:"reasoning"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage struct {
			CompletionTokens int `json:"completion_tokens"`
		} `json:"usage"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return GemmaWedged, "unparseable response (up but not generating)", false
	}
	if len(out.Choices) == 0 {
		return GemmaWedged, fmt.Sprintf("no choices after %s (up but not generating)", time.Since(start).Round(time.Second)), false
	}
	// Transport truth, not content shape: the broker IS generating if it stopped
	// for a normal reason AND produced tokens — whether the budget landed in
	// content, in reasoning, or is only visible in usage. Reading content alone
	// false-flags a reasoning model as "wedged" and pages the owner every cycle.
	ch := out.Choices[0]
	producedTokens := out.Usage.CompletionTokens > 0 ||
		strings.TrimSpace(ch.Message.Content) != "" ||
		strings.TrimSpace(ch.Message.Reasoning) != ""
	normalFinish := ch.FinishReason == "stop" || ch.FinishReason == "length" || ch.FinishReason == ""
	if producedTokens && normalFinish {
		return GemmaHealthy, fmt.Sprintf("answered in %s (%d tok, finish=%q)", time.Since(start).Round(time.Second), out.Usage.CompletionTokens, ch.FinishReason), false
	}
	return GemmaWedged, fmt.Sprintf("no tokens generated after %s (finish=%q, up but not generating)", time.Since(start).Round(time.Second), ch.FinishReason), false
}

// probeGemma is the read-only liveness-watch wrapper over ProbeGemmaState
// (health only — loads no model).
func probeGemma(home string) Finding { return gemmaFinding(home, ProbeGemmaState) }

// probeGemmaGeneration is the same finding fed by an explicit generation probe.
func probeGemmaGeneration(home string) Finding { return gemmaFinding(home, ProbeGemmaGeneration) }

func gemmaFinding(home string, probe func(string) (GemmaStatus, string)) Finding {
	f := Finding{Check: "gemma-broker", Fixable: true,
		Title: "liveness-watch: gemma broker (" + BrokerBinary + ") wedged",
		Body: "The launchd liveness watch found the warm gemma broker unresponsive " +
			"(no port, connection error, non-200 or no answer from /health; an unloaded model is NOT a fault, and the scheduled watch never generates — " +
			"`sirsi liveness-watch run --probe-generation` does, on request). " +
			"NOTE ON THE NAME: the label is " + BrokerLabel + " but the process it starts is " + BrokerBinary + " " +
			"(Go, engine sirsi-go-mlx) — NOT the legacy python/mlx_lm gemma path, which no longer exists. " +
			"Do not act on this finding as if a Python service were involved; probing or killing by process name finds the wrong thing. " +
			"The broker is the Tier-0 substrate the router/reconcile/gemma-builder depend on. " +
			"If the detail says 'weights likely absent': the HF model cache was deleted — a restart will NOT fix this; " +
			"re-download the model weights first (`huggingface-cli download <model>`). " +
			"Otherwise the router's gemma-liveness duty auto-restores it " +
			"(load-bearing-safe, A32/ADR-040: right-size, never SIGKILL — `sirsi gemma serve --stop && sirsi gemma serve`); " +
			"this alert fires when a restore did not stick (e.g. RAM won't fit the model — free memory)."}
	status, detail := probe(home)
	// An owner quarantine (`sirsi gemma quarantine`) leaves the plist in place,
	// so plist presence alone cannot tell "deliberately stopped" from "failed to
	// restore". Without this the alarm below would blame RAM for a policy state.
	if status == GemmaDown {
		if _, err := os.Stat(filepath.Join(home, ".sirsi", "gemma-quarantine")); err == nil {
			f.OK = true
			f.Fixable = false
			f.Detail = detail + " — owner-quarantined (~/.sirsi/gemma-quarantine): deliberately stopped, not a failed restore"
			return f
		}
	}
	if suppressGemmaDown(status, launchAgentPlistPresent(BrokerLabel)) {
		f.OK = true
		f.Fixable = false
		f.Detail = detail + " — broker not installed (no " + BrokerLabel +
			".plist in LaunchAgents): deliberately absent, nothing to restore"
		return f
	}
	f.OK = status == GemmaHealthy || status == GemmaBusy
	f.Detail = detail
	return f
}

// BrokerLabel is the LaunchAgent label for the warm gemma broker. The label
// says "gemma" but the process it starts is sne-server, not python — probing
// by process name finds the wrong thing.
const BrokerLabel = "ai.sirsi.gemma-broker"

// BrokerBinary is the executable BrokerLabel actually starts. It is named in
// every owner-facing finding about the broker because the label alone has
// already caused real harm: an agent read "gemma-broker", concluded it was the
// legacy python/mlx_lm gemma service, and issued a directive to permanently
// down it — taking the Tier-0 substrate offline. The label cannot be renamed
// without a bootout/bootstrap of a live load-bearing server, so the cheaper
// repair is that no report about this service ever says only "gemma".
const BrokerBinary = "sne-server"

// suppressGemmaDown reports whether a GemmaDown result describes a DELIBERATE
// absence rather than a failure, and so must not raise a finding.
//
// A35 (scope the check to the claim): probeGemma claims "the gemma broker is
// wedged" and prescribes a restore. Its actual scope is "nothing answered on
// the port" — which is equally what a broker that was never started looks
// like. Retiring or quarantining a service moves its plist out of
// LaunchAgents, so there is nothing to bootstrap and the prescribed restore
// cannot succeed; firing anyway pages the owner every StartInterval about an
// intended state, with a guessed cause ("RAM won't fit the model") that was
// never measured. Observed 2026-08-06: 23 plists parked in
// ~/.sirsi/quarantined-wake-plists/ produced a standing alarm loop on the
// owner board while the binary and model were both present on disk.
//
// Only GemmaDown collapses this way. A wedged or busy broker is a running
// process, so whether its plist is installed says nothing about its health.
func suppressGemmaDown(status GemmaStatus, plistPresent bool) bool {
	return status == GemmaDown && !plistPresent
}

// approximateModelGB returns a rough RAM estimate for a Gemma model based on
// its name — enough to classify "fits" vs "too large" without any network or
// disk I/O beyond the conf file. Returns 0 for unknown names.
//
// Two-phase parse: (1) parameter-count bucket sets the 4-bit base; (2) the
// quantizer suffix scales it. Arms are checked largest-first — "2b" also
// matches "12b" and "32b", so ordering is load-bearing; do not reorder.
func approximateModelGB(modelID string) float64 {
	id := strings.ToLower(modelID)
	var base float64
	switch {
	case strings.Contains(id, "27b"):
		base = 14.0 // ~14 GB at 4bit
	case strings.Contains(id, "12b"):
		base = 7.0 // ~7 GB at 4bit
	case strings.Contains(id, "9b"):
		base = 5.0 // ~5 GB at 4bit
	case strings.Contains(id, "2b"):
		base = 1.5 // ~1.5 GB at 4bit
	default:
		return 0
	}
	// Scale by quantizer. "4bit" (explicit or implied) → ×1; "8bit" → ×2;
	// "bf16"/"fp16"/"16bit" without a "4bit" suffix → ×4.
	// "bf16-4bit" contains "4bit" so the first branch wins (×1, correct).
	switch {
	case strings.Contains(id, "4bit"):
		return base
	case strings.Contains(id, "8bit"):
		return base * 2
	case strings.Contains(id, "bf16"), strings.Contains(id, "fp16"), strings.Contains(id, "16bit"):
		return base * 4
	default:
		return base // unspecified → assume 4bit
	}
}

// brokerMLXActiveFn reads mlx_active_bytes from the broker's /health endpoint.
// Returns (0, nil) when the endpoint is absent or field is missing; returns
// error only for a 200 with an unparseable body. Injectable (A16/A21).
var (
	brokerMLXActiveMu sync.RWMutex
	brokerMLXActive   = defaultBrokerMLXActive
)

func getBrokerMLXActive() func(port int) (int64, error) {
	brokerMLXActiveMu.RLock()
	defer brokerMLXActiveMu.RUnlock()
	return brokerMLXActive
}

func setBrokerMLXActive(fn func(port int) (int64, error)) {
	brokerMLXActiveMu.Lock()
	defer brokerMLXActiveMu.Unlock()
	brokerMLXActive = fn
}

func defaultBrokerMLXActive(port int) (int64, error) {
	cl := &http.Client{Timeout: 2 * time.Second}
	resp, err := cl.Get(fmt.Sprintf("http://127.0.0.1:%d/health", port))
	if err != nil {
		return 0, nil // broker not running or not answering
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, nil
	}
	var h struct {
		MLXActiveBytes int64 `json:"mlx_active_bytes"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64*1024)).Decode(&h); err != nil {
		return 0, fmt.Errorf("parse /health: %w", err)
	}
	return h.MLXActiveBytes, nil
}

// extractModelGen returns the "gemma-N" generation prefix from a lowercased
// model id (e.g. "gemma-2", "gemma-4"), or "" if the pattern is not found.
func extractModelGen(idLower string) string {
	const prefix = "gemma-"
	i := strings.Index(idLower, prefix)
	if i < 0 || i+len(prefix) >= len(idLower) {
		return ""
	}
	c := idLower[i+len(prefix)]
	if c < '1' || c > '9' {
		return ""
	}
	return idLower[i : i+len(prefix)+1]
}

// rightSizeAdvice returns snapshot sizing context when the active broker model
// exceeds the availableGB fit check; it does not issue or execute a command.
//
// Size authority (in order):
//  1. /health mlx_active_bytes — allocator-truthful; model weights are
//     mmap'd file-backed and excluded from ps RSS, so RSS is ~185 MB while
//     the real footprint is 37 GB. mlx_active_bytes counts the actual
//     allocator pages (already including KV cache and transient pages).
//  2. approximateModelGB — name-based fallback for when the broker is not
//     running or /health is unreachable (e.g. during a memory death spiral).
//
// Headroom formulas differ by path — approximateModelGB returns *weights only*
// while mlx_active_bytes already includes KV cache:
//
//	measured path:   measuredGiB + 4 GiB  (KV already counted; +4 = OS headroom)
//	estimated path:  1.4*weightsGiB + 4 GiB (×1.4 reserves for KV cache not in the
//	                                       weight estimate; gb+4 alone falls below
//	                                       the live KV-inclusive allocator pool,
//	                                       causing false-fits in the death-spiral
//	                                       fallback where /health is unreachable)
//
// RSS is never used here.
func rightSizeAdvice(home string, availableGB float64) string {
	model := gemma.ResolveModel(home, "", false)
	var modelGB float64
	measured := false

	// Prefer /health mlx_active_bytes (reads port from gemma-server.port).
	portRaw, err := os.ReadFile(filepath.Join(home, ".sirsi/gemma-server.port"))
	if err == nil {
		if port, pErr := strconv.Atoi(strings.TrimSpace(string(portRaw))); pErr == nil && port > 0 {
			if activeBytes, hErr := getBrokerMLXActive()(port); hErr == nil && activeBytes > 0 {
				modelGB = float64(activeBytes) / (1 << 30)
				measured = true
			}
		}
	}

	// Fall back to name-based estimate when broker is unreachable.
	if modelGB == 0 {
		modelGB = approximateModelGB(model)
	}

	// kvScale accounts for KV cache on the estimated path (approximateModelGB is
	// weights-only); measured path already includes KV in mlx_active_bytes.
	// ponytail: 1.4 is calibrated to observed 12b-8bit allocator pool (~20 GB);
	// revisit if a measured-peak survey shows consistent divergence above 25%.
	kvScale := 1.0
	if !measured {
		kvScale = 1.4
	}

	if modelGB == 0 || kvScale*modelGB+4 <= availableGB {
		return "" // unknown size or fits
	}

	label := model
	if i := strings.LastIndex(model, "/"); i >= 0 {
		label = model[i+1:]
	}
	var provenance string
	if measured {
		provenance = fmt.Sprintf(
			"measured MLX /health mlx_active_bytes is %.2f GiB active allocation "+
				"(includes KV cache and transient pages); measured fit threshold = %.2f GiB + 4 GiB OS headroom = %.2f GiB",
			modelGB, modelGB, modelGB+4)
	} else {
		provenance = fmt.Sprintf(
			"model-ID estimate is %.2f GiB of weights only; estimated fit threshold = "+
				"1.4 × %.2f GiB weights + 4 GiB OS headroom = %.2f GiB (1.4 reserves for KV cache)",
			modelGB, modelGB, kvScale*modelGB+4)
	}
	snapshot := fmt.Sprintf(
		"Sizing snapshot: available memory is %.2f GiB (free plus inactive). Configured model ID %s: %s. "+
			"This point-in-time sizing is not current truth; cause is unknown. Refresh readings, confirm the exact workload owner/custody and current demand, then use its supported resolution at its own idle boundary.",
		availableGB, label, provenance)

	// Offer a smaller same-generation tier if one fits.
	allTiers := []struct {
		id string
		gb float64
	}{
		{"mlx-community/gemma-2-9b-it-4bit", 5.0},
		{"mlx-community/gemma-2-2b-it-4bit", 1.5},
	}
	modelLower := strings.ToLower(model)
	for _, t := range allTiers {
		if modelGen := extractModelGen(modelLower); modelGen != "" {
			if !strings.Contains(strings.ToLower(t.id), modelGen) {
				continue // skip cross-generation downgrade
			}
		}
		if kvScale*t.gb+4 <= availableGB {
			return fmt.Sprintf(
				"%s Same-generation tier candidate from the existing fit check: %s "+
					"(catalog weight estimate %.2f GiB).",
				snapshot, t.id, t.gb)
		}
	}
	return snapshot + " No same-generation tier passed the existing fit check; this alert does not issue a stop or restart instruction."
}

// sessionLeakThreshold is the candidate count that triggers the session
// observation alert. Candidate classification does not establish a leak or cause.
const sessionLeakThreshold = 8

// sessionLeakCountFn returns (candidate count, estimated reclaimable MB) — the
// caller's own ancestry is never counted (reaper.Plan). Injectable
// (A16/A21) so the threshold branch is testable without a live process table.
var (
	sessionLeakMu    sync.RWMutex
	sessionLeakCount = func() (int, int) {
		p, err := reaper.Plan(reaper.Options{}, reaper.RealDeps())
		if err != nil {
			return 0, 0
		}
		return len(p.Candidates), p.ReclaimMBEst
	}
)

func getSessionLeakCount() func() (int, int) {
	sessionLeakMu.RLock()
	defer sessionLeakMu.RUnlock()
	return sessionLeakCount
}

func setSessionLeakCount(fn func() (int, int)) {
	sessionLeakMu.Lock()
	defer sessionLeakMu.Unlock()
	sessionLeakCount = fn
}

// probeSessionLeak reports the sampled candidate count only. It does not infer
// a leak, assign causation, or reap sessions; action requires fresh exact-owner
// and custody confirmation outside this alert.
func probeSessionLeak() Finding {
	sampleStartedAt := time.Now().UTC()
	n, mb := getSessionLeakCount()()
	sampleFinishedAt := time.Now().UTC()
	f := Finding{Check: "session-leak", Fixable: true,
		Title: "liveness-watch: Claude Desktop session candidates observed",
		Body: fmt.Sprintf("Session candidate sample window UTC: %s through %s. %d Claude Desktop task-runner candidate sessions (~%d MB estimated reclaimable). "+
			"Candidate count does not prove a leak or cause. Refresh readings, confirm the exact workload owner/custody and current demand, then use its supported resolution at its own idle boundary.",
			sampleStartedAt.Format(time.RFC3339Nano), sampleFinishedAt.Format(time.RFC3339Nano), n, mb)}
	if n < sessionLeakThreshold {
		f.OK = true
		f.Detail = fmt.Sprintf("%d candidates observed (below %d threshold)", n, sessionLeakThreshold)
		return f
	}
	f.Detail = fmt.Sprintf("%d candidates observed (~%d MB estimated reclaimable) — snapshot only", n, mb)
	return f
}

// MenubarLabel is the LaunchAgent label for the SwiftUI menubar surface.
const MenubarLabel = "ai.sirsi.pantheon"

// MenubarQuarantineMarkerPath is the file whose presence tells the liveness
// watch (and any other restorer) the owner took the menubar offline on
// purpose. Same shape as gemmaliveness.QuarantineMarkerPath: plist presence
// alone is NOT a reliable "quarantined" signal — a `launchctl bootout`
// leaves the exact-named plist in place (observed 2026-08-08/09: "quarantine
// excluded by construction" was false, the plist was excluded explicitly),
// so the plist-absence heuristic in suppressMenubarDown re-alarms and a
// live agent reading the routed finding "helpfully" relaunches the app the
// owner just quarantined (router item 20260809-093638). `sirsi menubar
// quarantine` / `unquarantine` are the sanctioned way to set or clear it.
func MenubarQuarantineMarkerPath(home string) string {
	return filepath.Join(home, ".sirsi", "menubar-quarantine")
}

var (
	menubarQuarantineMu    sync.RWMutex
	isMenubarQuarantinedFn = func(home string) bool {
		_, err := os.Stat(MenubarQuarantineMarkerPath(home))
		return err == nil
	}
)

// SetMenubarQuarantinedFn installs a test double for the menubar quarantine
// check. Passing nil restores the real os.Stat-backed default.
func SetMenubarQuarantinedFn(fn func(home string) bool) {
	menubarQuarantineMu.Lock()
	defer menubarQuarantineMu.Unlock()
	if fn != nil {
		isMenubarQuarantinedFn = fn
		return
	}
	isMenubarQuarantinedFn = func(home string) bool {
		_, err := os.Stat(MenubarQuarantineMarkerPath(home))
		return err == nil
	}
}

func getMenubarQuarantinedFn() func(home string) bool {
	menubarQuarantineMu.RLock()
	defer menubarQuarantineMu.RUnlock()
	return isMenubarQuarantinedFn
}

// suppressMenubarDown reports whether a not-running menubar describes a
// DELIBERATE quarantine rather than a failure, and so must not raise a
// finding. Same shape as suppressGemmaDown (A35 — scope the check to the
// claim): "menubar not running" claims a failure, but its actual scope is "no
// process on this path" — which is equally what a deliberately
// owner-quarantined menubar looks like (ai.sirsi.pantheon plist
// unloaded/removed by owner request). Firing anyway pages the owner every
// StartInterval about a state they chose.
func suppressMenubarDown(processRunning, plistPresent bool) bool {
	return !processRunning && !plistPresent
}

// MenubarProcessPattern is the pgrep/pkill -f pattern for the installed menu
// bar app, current and earlier bundle. Anchored to the start of the command
// line, so a tool that only names the executable never matches.
const MenubarProcessPattern = `^(/Applications|/Users/[^/]+/Applications)/(Pantheon\.app/Contents/MacOS/sirsi-menubar|Sirsi Menubar\.app/Contents/MacOS/SirsiMenubar)( |$)`

// probeMenubar checks the SwiftUI menubar is alive by its installed executable
// path (never a bare "SirsiMenubar" that could match a build process).
func probeMenubar() Finding {
	return probeMenubarWith(func() bool {
		return exec.Command("pgrep", "-f", MenubarProcessPattern).Run() == nil
	})
}

func probeMenubarWith(isRunning func() bool) Finding {
	f := Finding{Check: "menubar", Fixable: true,
		Title: "liveness-watch: menubar not running",
		Body: "The launchd liveness watch found no running SwiftUI menubar. " +
			"Relaunch it: open the installed Pantheon app."}
	if runtime.GOOS != "darwin" {
		f.OK, f.Fixable, f.Detail = true, false, "not macOS"
		return f
	}
	running := isRunning()
	if running {
		f.OK, f.Detail = true, "running"
		return f
	}
	home, homeErr := os.UserHomeDir()
	if homeErr == nil && getMenubarQuarantinedFn()(home) {
		f.OK = true
		f.Fixable = false
		f.Detail = "no SwiftUI menubar process — owner-quarantined (" + MenubarQuarantineMarkerPath(home) +
			" marker present): deliberately quarantined, nothing to relaunch"
		return f
	}
	if suppressMenubarDown(running, launchAgentPlistPresent(MenubarLabel)) {
		f.OK = true
		f.Fixable = false
		f.Detail = "no SwiftUI menubar process — not installed (no " + MenubarLabel +
			".plist in LaunchAgents): deliberately quarantined, nothing to relaunch"
		return f
	}
	f.Detail = "no SwiftUI menubar process"
	return f
}

// memoryDeathSnapshotBody renders the sampled memory signals without turning
// them into current-state or process-causation claims.
func memoryDeathSnapshotBody(md guard.MemoryDeath, sizing string, sampleStartedAt, sampleFinishedAt time.Time) string {
	body := fmt.Sprintf("Memory alert sample window UTC: %s through %s. Memory signals were collected during this interval; this is not current truth when the alert is read. "+
		"Snapshot values: swap %.0f%% in use (%.2f GiB used), available %.2f GiB (free plus inactive), one-minute load %.1f across %d cores. "+
		"Cause and process ownership are unknown. Refresh readings, confirm the exact workload owner/custody and current demand, then use its supported resolution at its own idle boundary.",
		sampleStartedAt.Format(time.RFC3339Nano), sampleFinishedAt.Format(time.RFC3339Nano),
		md.SwapPct, md.SwapUsedGB, md.AvailableGB, md.Load1, md.Cores)
	if md.Dying {
		body += " In this snapshot, the spiral condition was swap at least 90% and either one-minute load at least twice the core count or available memory below 0.50 GiB."
	}
	if sizing != "" {
		body += " " + sizing
	}
	return body
}

// probeMemoryDeath reads the swap/free-RAM spiral signals via guard (one shared
// definition of the condition). It routes only the live-critical sampled
// spiral; ordinary pressure remains non-actionable under the existing policy.
// Sizing context is descriptive and never issues a process or model command.
func probeMemoryDeath() Finding {
	home, homeErr := os.UserHomeDir()
	sampleStartedAt := time.Now().UTC()
	md := guard.SampleMemoryDeath()
	sizing := ""
	if md.Dying && homeErr == nil {
		sizing = rightSizeAdvice(home, md.AvailableGB)
	}
	sampleFinishedAt := time.Now().UTC()
	body := memoryDeathSnapshotBody(md, sizing, sampleStartedAt, sampleFinishedAt)
	f := Finding{Check: "memory-death", Fixable: true,
		Title: "liveness-watch: memory death spiral",
		Body:  body}
	if !md.Readable {
		f.OK, f.Fixable, f.Detail = true, false, "no signal readable"
		return f
	}
	if md.Dying {
		f.Detail = fmt.Sprintf("snapshot: swap %.0f%% / available %.2f GiB / load %.1f — SPIRAL", md.SwapPct, md.AvailableGB, md.Load1)
		return f
	}
	f.OK = true
	f.Detail = fmt.Sprintf("snapshot: swap %.0f%% / available %.2f GiB / load %.1f/%d", md.SwapPct, md.AvailableGB, md.Load1, md.Cores)
	return f
}

// launchAgentPlistPresent reports whether a loadable .plist still exists for
// label. Retiring a service renames its plist (….plist.retired-*, …
// .plist.superseded-*) rather than deleting it, and launchd's own cleanup then
// parks the orphaned label as "disabled" in the override DB. Such a label is
// intentionally dead: there is nothing to re-enable and nothing to bootstrap,
// so the repair this probe prescribes cannot succeed. Only the exact
// "<label>.plist" counts — a retired suffix must not match.
func launchAgentPlistPresent(label string) bool {
	if home, err := os.UserHomeDir(); err == nil {
		if _, err := os.Stat(filepath.Join(home, "Library", "LaunchAgents", label+".plist")); err == nil {
			return true
		}
	}
	_, err := os.Stat(filepath.Join("/Library/LaunchAgents", label+".plist"))
	return err == nil
}

// probeLaunchdDisabled checks for ai.sirsi.* or actions.runner.* labels that
// are marked disabled in launchd's override DB. A disabled-but-running label
// may appear healthy now but will not restart after reboot. Disabling may be
// intentional: passive recovery preserves it. Surface the override for review;
// only deliberate, confirmed repair should restore the selected services.
// macOS only; fail-open on any exec error.
func probeLaunchdDisabled() Finding {
	f := Finding{
		Check:   "launchd-disabled",
		Fixable: true,
		Title:   "liveness-watch: ai.sirsi/runner labels disabled in launchd override DB",
		Body: "The launchd liveness watch found Sirsi or self-hosted-runner labels marked " +
			"disabled in launchd's override DB (launchctl print-disabled). These labels are " +
			"possibly still running if launched before disabling, but launchd will NOT restart " +
			"them after the next reboot. Disabling may be intentional; passive recovery " +
			"preserves this host's disabled overrides. Review the affected services and leave " +
			"intentional stops unchanged. For deliberate restoration, first run " +
			"`sirsi maat repair launchd-disabled --json` and review its exact eligible targets. " +
			"Then confirm with the returned binding: " +
			"`sirsi maat repair launchd-disabled --preview-binding <binding> --confirm --json`. " +
			"The repair preserves quarantine protections and verifies the result.",
	}
	if runtime.GOOS != "darwin" {
		f.OK, f.Fixable, f.Detail = true, false, "not macOS"
		return f
	}
	uid := os.Getuid()
	out, err := exec.Command("launchctl", "print-disabled", fmt.Sprintf("gui/%d", uid)).Output()
	if err != nil {
		// print-disabled may be unavailable (older macOS, restricted sandbox). Fail-open.
		f.OK, f.Fixable, f.Detail = true, false, "launchctl print-disabled unavailable"
		return f
	}
	// Space-joined keys are split, or five quarantined labels hide inside one
	// key that matches nothing and the whole quarantine reads as clear.
	var disabled, retired []string
	for _, label := range platform.ParseDisabledLabels(string(out)) {
		if !platform.ManagedLabel(label) {
			continue
		}
		if !launchAgentPlistPresent(label) {
			retired = append(retired, label)
			continue
		}
		disabled = append(disabled, label)
	}
	// Report what was filtered — a silently dropped label reads as "all clear".
	retiredNote := ""
	if len(retired) > 0 {
		retiredNote = fmt.Sprintf(" (%d retired label(s) ignored, no live plist to bootstrap: %s)",
			len(retired), strings.Join(retired, ", "))
	}
	if len(disabled) == 0 {
		f.OK = true
		f.Detail = "no Sirsi/runner labels disabled" + retiredNote
		return f
	}
	f.Detail = fmt.Sprintf("%d label(s) disabled (will not start after reboot): %s",
		len(disabled), strings.Join(disabled, ", ")) + retiredNote
	f.Body += "\nDisabled now: " + strings.Join(disabled, ", ")
	return f
}
