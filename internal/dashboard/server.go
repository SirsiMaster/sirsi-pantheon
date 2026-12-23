package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/apollo"
	"github.com/SirsiMaster/sirsi-pantheon/internal/ledger"
	"github.com/SirsiMaster/sirsi-pantheon/internal/maat"
	"github.com/SirsiMaster/sirsi-pantheon/internal/maat/casebook"
	"github.com/SirsiMaster/sirsi-pantheon/internal/maat/knowledge"
	"github.com/SirsiMaster/sirsi-pantheon/internal/mercury"
	"github.com/SirsiMaster/sirsi-pantheon/internal/notify"
	"github.com/SirsiMaster/sirsi-pantheon/internal/platform"
)

// Config holds the dependencies for the dashboard server.
// All data sources are nil-safe — the server degrades gracefully.
type Config struct {
	// MercuryFn supplies the same bounded read-only dashboard projection as CLI/native.
	MercuryFn func(context.Context) mercury.Read
	Port      int
	// ListenHost is the bind address. Empty means 127.0.0.1: the workstation
	// dashboard never listens beyond the loopback interface.
	ListenHost string
	// CloudBoard serves only the read-only router surface (cloudBoardPaths)
	// and 404s everything else, so a hosted board can never reach the
	// workstation's run/clean/slay/vault endpoints. It also skips the
	// single-dashboard host lock, which belongs to a workstation.
	CloudBoard bool
	// TailnetPort, when set, adds a second loopback listener that serves the
	// same console only to signed-in tailnet users in TailnetDomains (default
	// sirsi.ai). It is the sole target of `tailscale serve`; the keyboard port
	// never faces the tailnet.
	TailnetPort int
	// TailnetSocket serves the same entrance on a Unix socket (0600, private
	// directory) instead of a port, so only this user and tailscaled can reach
	// the handler that trusts the identity header. Exclusive with TailnetPort.
	TailnetSocket  string
	TailnetDomains []string
	// Macs lists the Mac consoles a hosted board links to (name → https URL),
	// for the Mac picker and the offline fallback. The board never calls them.
	Macs     map[string]string
	NotifyDB *notify.Store
	// StatsFn returns the current system stats as JSON bytes.
	// The menubar marshals its own StatsSnapshot; we pass it through.
	StatsFn func() ([]byte, error)
	// VitalsFn returns the existing ranked CLI vitals contract on explicit reads.
	// It is never called by periodic stats collection.
	VitalsFn func() ([]byte, error)
	// StelePath is the path to the Stele JSONL ledger.
	// If empty, defaults to ~/.config/ra/stele.jsonl.
	StelePath string
	// Events is the shared ring buffer for SSE streaming.
	// If nil, /api/events returns 503.
	Events *EventBuffer
	// SirsiBin is the path to the sirsi binary for command execution.
	// If empty, the runner is disabled.
	SirsiBin string
	// NodeStatusFn is the producer for GET /api/node-status (ADR-026 read
	// contract). Typically wired to a closure over router.CollectNodeStatus.
	// If nil, /api/node-status returns 503 (graceful degrade — same pattern as
	// StatsFn / NotifyDB).
	NodeStatusFn NodeStatusCollector
	// LedgerFn is the producer for GET /api/ledger (A26 Nexus seam).
	// Typically wired to a closure over ledger.Build + ledger.Summarize.
	// If nil, /api/ledger returns 503 (graceful degrade).
	LedgerFn LedgerSummarizer
	// FleetFn is the producer for GET /api/fleet (A32 owner-reporting board).
	// Typically wired to a closure over ledger.Build. If nil, /api/fleet
	// returns 503 (graceful degrade) rather than an empty board, which would
	// read as "the fleet has no work".
	FleetFn FleetProducer
	// Unroutable is the set of agent ids with no automated wake path, read from
	// the registry by the caller (which owns registry access; the dashboard
	// deliberately does not import it). Empty or nil means every lane is
	// treated as routable — honest only when routability is genuinely unknown.
	Unroutable map[string]bool
	// RoutabilityFn refreshes canonical live readiness on every fleet read.
	// Failures return an unavailable response, never a fabricated healthy map.
	// Unroutable remains the compatibility input for embedded static consumers.
	RoutabilityFn func() (map[string]bool, error)
	// AltPorts are ADDITIONAL ports served by the SAME process and the SAME
	// handler. Not a second dashboard: a second door onto one producer.
	//
	// 8734 is here because it was a separate Python board computing its own
	// lane states, and on 2026-08-05 it reported nine lanes WORKING while every
	// one of them had zero live processes. Two producers cannot agree by
	// discipline — only by being one producer. Retiring the port would have
	// broken the owner's habit; sharing the handler keeps the address and makes
	// the disagreement structurally impossible.
	AltPorts []int
	// FabricFn is the canonical producer for GET /api/fabric — the single
	// cross-surface work/message/lane contract (dashboard + menubar derive
	// their state from this producer). If nil, the endpoint returns 503
	// rather than a misleading zero-valued payload.
	FabricFn FabricProducer
	// FabricReadFn is the existing authority join before rendering. The server
	// wraps it in an instance-owned immutable generation producer, not a second read.
	FabricReadFn func() (ledger.FabricRead, error)
	FabricSource ledger.FabricGenerationSource
	FabricBuild  string
	// RouterFn produces GET /api/router: lane verdicts, queue, consumer cap,
	// registry pin, known-failure catalog, swap-hygiene receipt and what each
	// release added. Wired by the caller, which owns registry/store access.
	// If nil the endpoint returns 503 rather than an empty panel.
	RouterFn RouterProducer
	// LedgerAgentFn produces GET /api/router/v1/ledger?agent=<id> in-process
	// (ledger.Build). If nil the endpoint returns 503, never an empty ledger.
	LedgerAgentFn LedgerAgentProducer
	// SurfaceOrigins is the explicit browser-origin allowlist for the canonical
	// router surface consumed by Nexus. Empty uses the local development and
	// Sirsi production defaults; wildcard CORS is never used.
	SurfaceOrigins []string
	// MaatDecisionsFn supplies the shared, read-only decision projection. The
	// dashboard never recalculates a Ma'at determination from reservations or
	// host facts; it renders the producer's recorded assessment verbatim.
	MaatDecisionsFn MaatDecisionProducer
	// MaatCasebookFn provides a local System One projection over the shared
	// decision journal. It remains read-only: the dashboard cannot treat a
	// case as a new decision or authorization.
	MaatCasebookFn MaatCasebookProducer
	MaatHistoryFn  func(context.Context, casebook.HistoryQuery) (casebook.HistorySearchResult, error)
	// MaatReceiptFn reads only the exact receipt bound to the supplied case.
	// It returns a privacy-limited historical projection, never an action grant.
	MaatReceiptFn func(context.Context, casebook.Case) (maat.HistoricalReceiptProjection, error)
	// MaatKnowledgeFn provides the same sensitivity-filtered local knowledge
	// view used by the CLI, native app, and MCP. The dashboard never reads the
	// compatibility cache itself.
	MaatKnowledgeFn     MaatKnowledgeProducer
	MaatKnowledgeReadFn func(context.Context, MaatKnowledgeReadRequest) (any, error)
	// ApolloTelemetryFn is the sole producer for the latest SNE-owned local
	// session sample. The dashboard does not inspect SNE endpoints or calculate
	// derived throughput; it presents this typed read verbatim.
	ApolloTelemetryFn ApolloTelemetryProducer
	// BoardActFn enables the hosted board's ledger-edit API (boardActPrefix); nil leaves it unmounted.
	// BoardIAPAudience is the IAP JWT audience it requires; empty refuses every edit (fail closed).
	BoardActFn       BoardActFn
	BoardIAPAudience string
}

// MaatDecisionProducer supplies the most recent recorded Ma'at decisions.
type MaatDecisionProducer func(limit int) ([]maat.Decision, error)

// MaatCasebookProducer supplies a classified and evidence-linked decision
// projection for the Ma'at dashboard view.
type MaatCasebookProducer func(casebook.Query) (casebook.View, error)

// MaatKnowledgeProducer supplies Ma'at's read-only local knowledge view.
type MaatKnowledgeProducer func(query string) (knowledge.View, error)

// ApolloTelemetryProducer supplies the strict local Apollo telemetry read.
type ApolloTelemetryProducer func() (apollo.TelemetryRead, error)

// FleetProducer supplies the raw ledger snapshot the fleet board diffs into a
// transition feed.
type FleetProducer func() (ledger.Snapshot, error)

// Server is the Pantheon local dashboard HTTP server.
type Server struct {
	cfg             Config
	handler         http.Handler
	alt             []*http.Server
	srv             *http.Server
	unlock          func()
	mu              sync.RWMutex
	running         bool
	runner          *Runner
	confirm         *ConfirmGuard
	fleet           *FleetTracker
	surfaceOrigins  map[string]struct{}
	iap             *iapVerifier
	receiptReadGate chan struct{}
}

// New creates a dashboard server with all routes registered.
func New(cfg Config) *Server {
	if cfg.FabricSource == nil && cfg.FabricReadFn != nil {
		cfg.FabricSource = ledger.NewFabricGenerationProducer(cfg.FabricReadFn, cfg.FabricBuild)
	}
	if cfg.Port == 0 {
		cfg.Port = DashboardPort
	}

	origins := cfg.SurfaceOrigins
	if origins == nil {
		origins = []string{"http://127.0.0.1:5173", "http://localhost:5173", "https://sirsi.ai"}
	}
	allowed := make(map[string]struct{}, len(origins))
	for _, origin := range origins {
		origin = strings.TrimRight(strings.TrimSpace(origin), "/")
		if origin != "" {
			allowed[origin] = struct{}{}
		}
	}
	s := &Server{cfg: cfg, confirm: NewConfirmGuard(), fleet: NewFleetTracker(cfg.Unroutable), surfaceOrigins: allowed, receiptReadGate: make(chan struct{}, 1)}

	// Initialize runner if we have both an event buffer and a binary path.
	if cfg.Events != nil && cfg.SirsiBin != "" {
		s.runner = NewRunner(cfg.Events, cfg.SirsiBin, cfg.NotifyDB)
	}

	mux := http.NewServeMux()

	// HTML pages
	mux.HandleFunc("/", s.handleHome)
	mux.HandleFunc("/assets/", s.handleUIAsset)
	mux.HandleFunc("/classic", s.handleOverview)
	mux.HandleFunc("/scan", s.handleScan)
	mux.HandleFunc("/ghosts", s.handleGhosts)
	mux.HandleFunc("/guard", s.handleGuard)
	mux.HandleFunc("/notifications", s.handleNotifications)
	mux.HandleFunc("/horus", s.handleHorus)
	mux.HandleFunc("/vault", s.handleVault)
	mux.HandleFunc("/router", s.handleRouterSurface)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	mux.HandleFunc("/api/macs", s.apiMacs)
	mux.HandleFunc("/offline.html", func(w http.ResponseWriter, _ *http.Request) {
		s.serveEmbedded(w, "ui/offline.html", "text/html; charset=utf-8")
	})
	mux.HandleFunc("/consoleprobe.js", func(w http.ResponseWriter, _ *http.Request) {
		s.serveEmbedded(w, "ui/consoleprobe.js", "application/javascript; charset=utf-8")
	})
	mux.HandleFunc("/sw.js", func(w http.ResponseWriter, _ *http.Request) {
		s.serveEmbedded(w, "ui/sw.js", "application/javascript; charset=utf-8")
	})
	mux.HandleFunc("/manifest.webmanifest", func(w http.ResponseWriter, _ *http.Request) {
		s.serveEmbedded(w, "ui/manifest.webmanifest", "application/manifest+json")
	})

	// JSON API endpoints
	mux.HandleFunc("/api/stats", s.apiStats)
	mux.HandleFunc("/api/vitals", s.apiVitals)
	mux.HandleFunc("/api/mercury", s.apiMercury)
	mux.HandleFunc("/api/notifications", s.apiNotifications)
	mux.HandleFunc("/api/stele", s.apiStele)
	mux.HandleFunc("/api/events", s.apiEvents)
	mux.HandleFunc("/api/run", s.apiRun)
	mux.HandleFunc("/api/run/status", s.apiRunStatus)
	mux.HandleFunc("/api/actions", s.apiActions)
	mux.HandleFunc("/api/findings", s.apiFindings)
	mux.HandleFunc("/api/clean", s.apiClean)

	// Module APIs
	mux.HandleFunc("/api/ghosts", s.apiGhosts)
	mux.HandleFunc("/api/ghosts/clean", s.apiGhostClean)
	mux.HandleFunc("/api/doctor", s.apiDoctor)
	mux.HandleFunc("/api/ask", s.apiAsk)
	mux.HandleFunc("/api/slay", s.apiSlay)
	mux.HandleFunc("/api/guard/stats", s.apiGuardStats)
	mux.HandleFunc("/api/guard/renice", s.apiRenice)
	mux.HandleFunc("/api/horus/report", s.apiWorkstationReport)
	mux.HandleFunc("/api/horus/scan", s.apiHorusScan)
	mux.HandleFunc("/api/horus/query", s.apiHorusQuery)
	mux.HandleFunc("/api/vault/search", s.apiVaultSearch)
	mux.HandleFunc("/api/vault/stats", s.apiVaultStats)
	mux.HandleFunc("/api/vault/prune", s.apiVaultPrune)
	mux.HandleFunc("/api/ra/status", s.apiRaStatus)
	mux.HandleFunc("/api/ra/scopes", s.apiRaScopes)
	mux.HandleFunc("/api/node-status", s.apiNodeStatus) // ADR-026 Horus ops-view read endpoint
	mux.HandleFunc("/api/fleet", s.apiFleet)            // A32 owner-reporting board (replaces server.py)
	mux.HandleFunc("/api/ledger", s.apiLedger)          // A26 Nexus board seam — ledger.BoardSummary
	mux.HandleFunc("/api/router", s.apiRouter)          // router panel: lanes, queue, known failures, swap, releases
	mux.HandleFunc("/api/router/v1/manifest", s.apiRouterSurfaceManifest)
	mux.HandleFunc("/api/router/v1/snapshot", s.apiRouterSurfaceSnapshot)
	mux.HandleFunc("/api/router/v1/ledger", s.apiRouterLedger)
	mux.HandleFunc("/api/router/v1/jobs", s.apiRouterJobs)
	mux.HandleFunc("/api/fabric", s.apiFabric) // unified work/message/lane contract
	mux.HandleFunc(maatDecisionsPath, s.apiMaatDecisions)
	mux.HandleFunc(maatCasebookPath, s.apiMaatCasebook)
	mux.HandleFunc("/api/maat/historical-receipt", s.apiMaatHistoricalReceipt)
	mux.HandleFunc("/api/maat/knowledge", s.apiMaatKnowledge)
	mux.HandleFunc("/api/apollo/telemetry", s.apiApolloTelemetry)
	if cfg.BoardActFn != nil {
		s.iap = newIAPVerifier(cfg.BoardIAPAudience, "sirsi.ai")
		mux.HandleFunc(boardActPrefix, s.apiBoardAct)
	}

	s.handler = mux
	if cfg.CloudBoard {
		s.handler = cloudBoardOnly(mux)
	}
	if cfg.ListenHost == "" {
		cfg.ListenHost = "127.0.0.1"
		s.cfg.ListenHost = cfg.ListenHost
	}
	s.srv = &http.Server{
		Addr:         net.JoinHostPort(cfg.ListenHost, strconv.Itoa(cfg.Port)),
		Handler:      s.handler,
		ReadTimeout:  10 * time.Second,
		WriteTimeout: 0, // SSE connections are long-lived
	}

	return s
}

// Start begins serving the dashboard in a background goroutine.
// Acquires a singleton lock so only one dashboard runs at a time.
// Non-blocking — returns immediately.
func (s *Server) Start() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.running {
		return nil
	}

	tailnet := !s.cfg.CloudBoard && (s.cfg.TailnetPort != 0 || s.cfg.TailnetSocket != "")
	if tailnet {
		if err := tailnetConfigErr(s.cfg); err != nil {
			return fmt.Errorf("dashboard: %w", err)
		}
	}

	unlock := func() {}
	if !s.cfg.CloudBoard {
		var err error
		if unlock, err = platform.TryLock("dashboard"); err != nil {
			return fmt.Errorf("dashboard: %w", err)
		}
	}
	listener, err := net.Listen("tcp", s.srv.Addr)
	if err != nil {
		unlock()
		return fmt.Errorf("dashboard: bind %s: %w", s.srv.Addr, err)
	}
	// The tailnet entrance is bound here, before anything serves: unlike the
	// alias ports, a console asked to face the tailnet must not start without it.
	var tl net.Listener
	if tailnet {
		if tl, err = listenTailnet(s.cfg); err != nil {
			_ = listener.Close()
			unlock()
			return fmt.Errorf("dashboard: tailnet entrance: %w", err)
		}
	}
	s.unlock = unlock

	go func() {
		if err := s.srv.Serve(listener); err != nil && err != http.ErrServerClosed {
			fmt.Printf("dashboard: server error: %v\n", err)
		}
	}()

	// Additional doors onto the same handler. A failure here is reported, never
	// fatal: losing the alias port must not take down the primary board.
	for _, p := range s.cfg.AltPorts {
		if p == 0 || p == s.cfg.Port {
			continue
		}
		s.serveAlt(p, s.handler)
	}
	if tl != nil {
		t := &http.Server{Handler: tailnetOnly(s.handler, s.cfg.TailnetDomains, s.cfg.TailnetSocket == ""), ReadTimeout: 10 * time.Second}
		s.alt = append(s.alt, t)
		go func() {
			if err := t.Serve(tl); err != nil && err != http.ErrServerClosed {
				fmt.Printf("dashboard: tailnet entrance: %v\n", err)
			}
		}()
	}

	s.running = true
	return nil
}

func (s *Server) serveAlt(port int, h http.Handler) {
	alt := &http.Server{
		Addr:         fmt.Sprintf("127.0.0.1:%d", port),
		Handler:      h,
		ReadTimeout:  10 * time.Second,
		WriteTimeout: 0,
	}
	s.alt = append(s.alt, alt)
	go func(a *http.Server) {
		if err := a.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			fmt.Printf("dashboard: alt listener %s: %v\n", a.Addr, err)
		}
	}(alt)
}

// Stop gracefully shuts down the dashboard server.
func (s *Server) Stop() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if source, ok := s.cfg.FabricSource.(interface{ Close() }); ok {
		source.Close()
	}
	if !s.running {
		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	for _, a := range s.alt {
		_ = a.Shutdown(ctx)
	}
	s.alt = nil
	err := s.srv.Shutdown(ctx)
	if s.unlock != nil {
		s.unlock()
	}
	s.running = false
	return err
}

// ActionRunning reports whether a command started from the dashboard is still running.
func (s *Server) ActionRunning() bool { return s.runner != nil && s.runner.IsRunning() }

// URL returns the dashboard base URL.
func (s *Server) URL() string {
	return fmt.Sprintf("http://127.0.0.1:%d", s.cfg.Port)
}

// IsRunning reports whether the server is active.
func (s *Server) IsRunning() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.running
}

// openBrowserMu and openBrowserFn implement injectable side effects (Rule A16/A21).
var (
	openBrowserMu sync.RWMutex
	openBrowserFn = defaultOpenBrowser
)

func getOpenBrowserFn() func(string) error {
	openBrowserMu.RLock()
	defer openBrowserMu.RUnlock()
	return openBrowserFn
}

// SetOpenBrowserFn allows tests to inject a mock browser opener.
func SetOpenBrowserFn(fn func(string) error) {
	openBrowserMu.Lock()
	defer openBrowserMu.Unlock()
	openBrowserFn = fn
}

func defaultOpenBrowser(url string) error {
	return exec.Command("open", url).Start()
}

// OpenPage opens the given dashboard page in the default browser.
func (s *Server) OpenPage(path string) error {
	if !s.IsRunning() {
		if err := s.Start(); err != nil {
			return err
		}
		// Give the server a moment to bind.
		time.Sleep(50 * time.Millisecond)
	}
	return getOpenBrowserFn()(s.URL() + path)
}

// writeJSON is a helper for API handlers.
func writeJSON(w http.ResponseWriter, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		http.Error(w, `{"error":"encode failed"}`, http.StatusInternalServerError)
	}
}

// writeError sends a JSON error response.
func writeError(w http.ResponseWriter, msg string, code int) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}
