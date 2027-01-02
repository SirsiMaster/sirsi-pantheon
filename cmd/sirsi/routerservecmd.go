package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/dispatch"
	"github.com/SirsiMaster/sirsi-pantheon/internal/router"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
	"github.com/spf13/cobra"
)

// ADR-062 §2 (rs-08): `sirsi router serve` is the Ra ledger service. It is the
// ONLY process that opens the database; every node reaches it through
// SIRSI_ROUTER_URL (routerstore.Resolve → RemoteStore). Cloud Run terminates
// TLS in front of it; --tls-cert/--tls-key exist for a self-hosted Ra.

var (
	routerServeListen                    string
	routerServeStore                     string
	routerServeTokenEnv                  string
	routerServeTLSCert                   string
	routerServeTLSKey                    string
	routerServeMaxWait                   time.Duration
	routerServeRequireFencedThreadWrites bool
	routerServePrepareRetirementIndex    bool
)

var routerServeCmd = &cobra.Command{
	Use:   "serve",
	Short: "Serve the router ledger over HTTP for every node in the fleet (ADR-062)",
	Long: `Serve the router ledger over HTTP (ADR-062 §2).

Backends (--store):
  postgres://user@host:port/db   the Ra ledger (Cloud SQL, or any Postgres)
  /path/to/router.db             a SQLite file — for a single-host service or tests

The bearer token is read from the environment variable named by --token-env
(default SIRSI_ROUTER_SERVE_TOKEN), never from a flag, so it does not appear in
process listings. Nodes present it as SIRSI_ROUTER_TOKEN.`,
	RunE: runRouterServe,
}

func init() {
	routerServeCmd.Flags().StringVar(&routerServeListen, "listen", ":8080", "address to listen on ($PORT overrides, for Cloud Run)")
	routerServeCmd.Flags().StringVar(&routerServeStore, "store", os.Getenv("SIRSI_ROUTER_STORE"), "postgres:// DSN or SQLite path (required; default $SIRSI_ROUTER_STORE — Cloud Run does not expand $(VAR) in args for secret-backed env vars)")
	routerServeCmd.Flags().StringVar(&routerServeTokenEnv, "token-env", "SIRSI_ROUTER_SERVE_TOKEN", "env var holding the bearer token")
	routerServeCmd.Flags().StringVar(&routerServeTLSCert, "tls-cert", "", "TLS certificate file (self-hosted; Cloud Run terminates TLS)")
	routerServeCmd.Flags().StringVar(&routerServeTLSKey, "tls-key", "", "TLS key file")
	routerServeCmd.Flags().DurationVar(&routerServeMaxWait, "max-wait", 60*time.Second, "ceiling for a Wait long-poll")
	routerServeCmd.Flags().BoolVar(&routerServeRequireFencedThreadWrites, "require-fenced-thread-writes", false, "after all writers migrate, refuse legacy thread upserts, resumes and imports")
	routerServeCmd.Flags().BoolVar(&routerServePrepareRetirementIndex, "prepare-retirement-index", false, "explicitly prepare the receipt recovery index before serving; SQLite may block writers")
	routerCmd.AddCommand(routerServeCmd)
}

// openServeStore is the one place the service opens its backend. It is a
// serve-only path: the direct-open gate (scripts/check-router-store-open.sh)
// allowlists exactly this file for OpenPostgres/OpenPath.
func openServeStore(spec string) (routerstore.Store, error) {
	switch {
	case spec == "":
		return nil, errors.New("--store is required (postgres:// DSN or a SQLite path)")
	case strings.HasPrefix(spec, "postgres://") || strings.HasPrefix(spec, "postgresql://"):
		return routerstore.OpenPostgres(spec)
	default:
		return routerstore.OpenPath(spec)
	}
}

// Boot-time store open is retried: on Cloud Run the first connect to the private-IP
// Cloud SQL instance from a cold sandbox can exceed the 5 s query budget, and a
// process that exits on that one miss costs the first request a 503 while a second
// instance starts (observed 2026-09-09T17:14:49Z, revision 00006). Six tries over
// ~30 s stay well inside the startup probe; a wrong DSN or schema still fails loudly.
const (
	serveOpenAttempts = 6
	serveOpenWait     = 5 * time.Second
)

func openWithRetry(w io.Writer, attempts int, wait time.Duration, open func() (routerstore.Store, error)) (routerstore.Store, error) {
	var err error
	for i := 1; ; i++ {
		var s routerstore.Store
		if s, err = open(); err == nil {
			return s, nil
		}
		if i >= attempts {
			return nil, err
		}
		fmt.Fprintf(w, "router serve: open store attempt %d/%d: %v — retrying in %s\n", i, attempts, err, wait)
		time.Sleep(wait)
	}
}

func runRouterServe(cmd *cobra.Command, _ []string) error {
	token := strings.TrimSpace(os.Getenv(routerServeTokenEnv))
	if token == "" {
		return fmt.Errorf("router serve: %s is empty; refusing to serve an unauthenticated ledger (ADR-062 §3)", routerServeTokenEnv)
	}
	store, err := openWithRetry(cmd.ErrOrStderr(), serveOpenAttempts, serveOpenWait, func() (routerstore.Store, error) { return openServeStore(routerServeStore) })
	if err != nil {
		return fmt.Errorf("router serve: open store: %w", err)
	}
	defer func() { _ = store.Close() }()
	if routerServePrepareRetirementIndex {
		if err := routerstore.PrepareRetirementDiscoveryIndex(store); err != nil {
			return fmt.Errorf("router serve: prepare receipt recovery index: %w", err)
		}
	}
	if err := provisionManagedDesktopSleep(store, os.Getenv("SIRSI_MANAGED_SLEEP_DELEGATION")); err != nil {
		return fmt.Errorf("router serve: finite management sleep policy refused: %w", err)
	}
	if err := revokeManagedDesktopSleep(store, os.Getenv("SIRSI_MANAGED_SLEEP_REVOCATION")); err != nil {
		return fmt.Errorf("router serve: management sleep revocation refused: %w", err)
	}

	opts := routerstore.ServerOptions{Token: token, MaxWait: routerServeMaxWait, RuleOfRa: strings.TrimSpace(os.Getenv("SIRSI_ROUTER_RULE_OF_RA")), RequireFencedThreadWrites: routerServeRequireFencedThreadWrites}
	// Lane-pin enforcement is an owner decision: off unless explicitly turned on; a typo is a startup failure.
	if v := strings.TrimSpace(os.Getenv("SIRSI_ROUTER_LANE_PIN_ENFORCE")); v != "" {
		on, perr := strconv.ParseBool(v)
		if perr != nil {
			return fmt.Errorf("router serve: SIRSI_ROUTER_LANE_PIN_ENFORCE=%q is not a boolean", v)
		}
		opts.LanePinEnforce = on
	}
	// Use the same declared registry as CLI dispatch. No local metadata is created.
	repoRoot, err := router.FindRepoRoot()
	if err == nil {
		opts.RecipientRegistry = dispatch.RegistryPath(filepath.Join(repoRoot, ".agents", "idea-router"))
	} else {
		fmt.Fprintln(cmd.ErrOrStderr(), "router serve: no declared recipient registry; preserving legacy inbox admission (actor-only guard not configured)")
	}
	// Handler validates the mode: "" is the documented default (log), and a
	// misspelling is a startup failure, never a gate that fails open.
	if d, derr := time.ParseDuration(strings.TrimSpace(os.Getenv("SIRSI_ROUTER_SERVE_TEST_DELAY"))); derr == nil && d > 0 {
		opts.TestDelay = d
		fmt.Fprintf(cmd.ErrOrStderr(), "router serve: TEST DELAY %s injected on every call (SIRSI_ROUTER_SERVE_TEST_DELAY) — evidence runs only\n", d)
	}
	h, err := routerstore.Handler(store, opts)
	if err != nil {
		return err
	}
	addr := routerServeListen
	if p := os.Getenv("PORT"); p != "" { // Cloud Run contract
		addr = ":" + p
	}
	srv := &http.Server{
		Addr:              addr,
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		// Wait long-polls may legitimately hold a request for --max-wait.
		WriteTimeout: routerServeMaxWait + 15*time.Second,
		IdleTimeout:  120 * time.Second,
	}

	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	errCh := make(chan error, 1)
	go func() {
		fmt.Fprintf(cmd.OutOrStdout(), "router serve: listening on %s (store: %s)\n", addr, redactDSN(routerServeStore))
		if routerServeTLSCert != "" {
			errCh <- srv.ListenAndServeTLS(routerServeTLSCert, routerServeTLSKey)
			return
		}
		errCh <- srv.ListenAndServe()
	}()
	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), routerServeMaxWait+5*time.Second)
		defer cancel()
		return srv.Shutdown(shutdownCtx)
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}

// redactDSN hides credentials in a postgres:// DSN for logs.
func redactDSN(s string) string {
	if i := strings.Index(s, "://"); i >= 0 {
		if at := strings.LastIndex(s, "@"); at > i {
			return s[:i+3] + "…@" + s[at+1:]
		}
	}
	return s
}

// ── per-host tokens (ADR-062 §3/§4, rs-11) ────────────────────────────────
// Run ON THE SERVICE HOST against the service's own backend (--store); these
// verbs are never served over the wire. Plaintext is printed exactly once.

var routerTokenStore string

var routerTokenCmd = &cobra.Command{
	Use:   "token",
	Short: "Mint, list or revoke per-host bearer tokens for the router service (run on the service host)",
}

var routerTokenMintCmd = &cobra.Command{
	Use:   "mint <host>",
	Short: "Mint a bearer token for one host; prints the plaintext once",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		store, err := openServeStore(routerTokenStore)
		if err != nil {
			return err
		}
		defer func() { _ = store.Close() }()
		label, _ := cmd.Flags().GetString("label")
		agents, _ := cmd.Flags().GetStringSlice("agents")
		secret, _ := cmd.Flags().GetString("secret-resource")
		hostWide, _ := cmd.Flags().GetBool("host-wide")
		switch {
		case hostWide && (secret == "" || len(agents) > 0):
			return errors.New("--host-wide requires --secret-resource and cannot be combined with --agents")
		case secret != "" && !routerSecretResourcePattern.MatchString(secret):
			return errors.New("--secret-resource requires projects/<project>/secrets/<secret>")
		case secret != "" && len(agents) == 0 && !hostWide:
			return errors.New("--secret-resource requires a nonempty --agents scope (or --host-wide for a Mac host token)")
		}
		mint := func() (string, routerstore.HostToken, error) { return store.MintHostToken(args[0], label) }
		if len(agents) > 0 {
			mint = func() (string, routerstore.HostToken, error) {
				return store.MintScopedHostToken(args[0], label, agents)
			}
		}
		plain, rec, err := mint()
		if err != nil {
			return err
		}
		// Publish-failure cleanup is DiscardMintedToken, not RevokeHostToken: a failed same-host replacement
		// revokes only the fresh token and the sessions it issued, never every session on the host.
		if secret != "" && hostWide {
			return publishMintedHostWideToken(cmd.Context(), cmd.OutOrStdout(), plain, rec, secret, publishScopedRouterSecret, store.DiscardMintedToken)
		}
		if secret != "" {
			return publishMintedRouterToken(cmd.Context(), cmd.OutOrStdout(), plain, rec, secret, publishScopedRouterSecret, store.DiscardMintedToken)
		}
		fmt.Fprintf(cmd.OutOrStdout(), "token id: %s  host: %s  created: %s\n", rec.ID, rec.Host, rec.Created)
		if len(rec.Agents) > 0 {
			fmt.Fprintf(cmd.OutOrStdout(), "scope: lane-scoped to %s (may act only as these agents; deny-by-default lane API)\n", strings.Join(rec.Agents, ", "))
		}
		fmt.Fprintf(cmd.OutOrStdout(), "SIRSI_ROUTER_TOKEN=%s\n", plain)
		fmt.Fprintln(cmd.ErrOrStderr(), "  (shown once; only its hash is stored)")
		return nil
	},
}

var routerTokenRevokeCmd = &cobra.Command{
	Use:   "revoke <token-id>",
	Short: "Revoke a host token and every session minted under its host",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		store, err := openServeStore(routerTokenStore)
		if err != nil {
			return err
		}
		defer func() { _ = store.Close() }()
		if err := store.RevokeHostToken(args[0]); err != nil {
			return err
		}
		fmt.Fprintf(cmd.OutOrStdout(), "revoked %s (effective on that host's next request)\n", args[0])
		return nil
	},
}

var routerTokenListCmd = &cobra.Command{
	Use:   "list",
	Short: "List host tokens (ids, hosts, labels; never plaintext)",
	RunE: func(cmd *cobra.Command, _ []string) error {
		store, err := openServeStore(routerTokenStore)
		if err != nil {
			return err
		}
		defer func() { _ = store.Close() }()
		list, err := store.ListHostTokens()
		if err != nil {
			return err
		}
		for _, t := range list {
			state := "active"
			if t.Revoked != "" {
				state = "revoked " + t.Revoked
			}
			scope := "scope=unscoped(host-wide)"
			if len(t.Agents) > 0 {
				scope = "scope=" + strings.Join(t.Agents, ",")
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s  %-16s %-24s %s  %s  %s\n", t.ID, t.Host, t.Label, t.Created, state, scope)
		}
		return nil
	},
}

func init() {
	routerTokenCmd.PersistentFlags().StringVar(&routerTokenStore, "store", os.Getenv("SIRSI_ROUTER_STORE"), "postgres:// DSN or SQLite path of the SERVICE's backend (required; default $SIRSI_ROUTER_STORE so a Cloud Run job can mint/revoke)")
	routerTokenMintCmd.Flags().String("label", "", "free-text label (e.g. the machine's name)")
	routerTokenMintCmd.Flags().String("secret-resource", "", "publish a scoped token directly to this Google Secret Manager resource; never print plaintext (Cloud Run identity must be allowed to add versions)")
	routerTokenMintCmd.Flags().Bool("host-wide", false, "with --secret-resource: publish an UNSCOPED host token (a Mac) the same secure way; refused together with --agents")
	routerTokenMintCmd.Flags().StringSlice("agents", nil, "confine the token to these agents (lane scope, e.g. a cloud sandbox); omit for an unscoped host token")
	routerTokenCmd.AddCommand(routerTokenMintCmd, routerTokenRevokeCmd, routerTokenListCmd)
	routerCmd.AddCommand(routerTokenCmd)
}

// ── migrate-store (ADR-062 rs-12) ─────────────────────────────────────────
// Copy a ledger into the service's backend with proof: quiesce (fabric
// quarantine marker held for the whole run, released only by this command's
// exit path), canonical dump hashes on both sides, dry-run, full diff,
// idempotent re-import. Run ON THE SERVICE HOST.

var (
	migrateStoreFrom   string
	migrateStoreTo     string
	migrateStoreDryRun bool
	migrateStoreJSON   bool
	migrateStoreScrub  bool
)

// migrateMarkerMaxAge bounds how long a marker left by a previous migrate-store
// run still counts as a live quiesce; beyond it the run that set it is gone.
const migrateMarkerMaxAge = time.Hour

// migrateMarkerAllowed accepts only a marker in migrate-store's own format and
// younger than migrateMarkerMaxAge; anything else (an operator quarantine, a
// stale run, a hand-written file) is refused so the migration never rides an
// unrelated marker. It is a format-and-age check, not proof that THIS process
// wrote the marker and not proof that writers are stopped: actual quiescence is
// the operator's prerequisite, and the source re-dump is the runtime detector.
func migrateMarkerAllowed(content string, now time.Time) error {
	ts, ok := strings.CutPrefix(strings.TrimSpace(content), "migrate-store ")
	if !ok {
		return fmt.Errorf("fabric quarantine marker is not a migrate-store quiesce (content %q)", strings.TrimSpace(content))
	}
	set, err := time.Parse(time.RFC3339, ts)
	if err != nil {
		return fmt.Errorf("fabric quarantine marker has no parseable migrate-store timestamp (%q)", ts)
	}
	if age := now.Sub(set); age > migrateMarkerMaxAge || age < 0 {
		return fmt.Errorf("migrate-store marker is stale (set %s, %s ago)", ts, age.Round(time.Second))
	}
	return nil
}

var routerMigrateStoreCmd = &cobra.Command{
	Use:   "migrate-store",
	Short: "Copy a SQLite ledger into the service backend with hash proof (ADR-062 rs-12; run on the service host)",
	RunE: func(cmd *cobra.Command, _ []string) error {
		if migrateStoreFrom == "" || migrateStoreTo == "" {
			return errors.New("--from <sqlite path> and --to <postgres:// DSN | sqlite path> are required")
		}
		home, _ := os.UserHomeDir()
		marker := router.FabricQuarantineMarkerPath(home)
		created := false
		if _, err := os.Stat(marker); os.IsNotExist(err) {
			if err := os.MkdirAll(filepath.Dir(marker), 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(marker, []byte("migrate-store "+time.Now().UTC().Format(time.RFC3339)+"\n"), 0o644); err != nil {
				return fmt.Errorf("set fabric quarantine marker: %w", err)
			}
			created = true
			fmt.Fprintf(cmd.ErrOrStderr(), "quiesce: fabric quarantine marker set (%s)\n", marker)
		} else {
			// An existing marker is only a quiesce if THIS command set it recently
			// (SSA finding 5, 2026-09-08): an operator quarantine or a stale marker
			// from a crashed run says nothing about whether writers are stopped.
			b, rerr := os.ReadFile(marker)
			if rerr != nil {
				return fmt.Errorf("read fabric quarantine marker: %w", rerr)
			}
			if merr := migrateMarkerAllowed(string(b), time.Now().UTC()); merr != nil {
				return fmt.Errorf("quiesce: %w (%s) — clear it with `sirsi router unquarantine` once you have confirmed no writer is running", merr, marker)
			}
			fmt.Fprintf(cmd.ErrOrStderr(), "quiesce: fabric quarantine marker already held by migrate-store (%s); left in place\n", marker)
		}
		// Released ONLY here, success or failure, and only if we set it.
		defer func() {
			if created {
				_ = os.Remove(marker)
				fmt.Fprintf(cmd.ErrOrStderr(), "quiesce: marker released by migrate-store exit path\n")
			}
		}()

		src, err := routerstore.OpenPath(migrateStoreFrom)
		if err != nil {
			return fmt.Errorf("open source: %w", err)
		}
		defer func() { _ = src.Close() }()
		dstStore, err := openServeStore(migrateStoreTo)
		if err != nil {
			return fmt.Errorf("open destination: %w", err)
		}
		defer func() { _ = dstStore.Close() }()
		dst, ok := dstStore.(*routerstore.SQLiteStore)
		if !ok {
			return errors.New("destination must be a direct backend (postgres:// or a SQLite path), not a service URL")
		}

		rep, err := routerstore.MigrateStore(src, dst, routerstore.MigrateOptions{DryRun: migrateStoreDryRun, ScrubNUL: migrateStoreScrub})
		// A run that wrote nothing against a populated destination is the idempotence receipt (rs-12 claim).
		rep.Idempotent = err == nil && !migrateStoreDryRun && len(rep.Wrote) == 0
		if migrateStoreJSON {
			enc := json.NewEncoder(cmd.OutOrStdout())
			enc.SetIndent("", "  ")
			_ = enc.Encode(rep)
		} else {
			mode := "IMPORT"
			if migrateStoreDryRun {
				mode = "DRY RUN"
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s  source %s  (%d tables)\n", mode, rep.Source.SHA256, len(rep.Source.Tables))
			for _, t := range rep.Source.Tables {
				fmt.Fprintf(cmd.OutOrStdout(), "  %-16s rows=%-6d would_write=%-6d wrote=%-6d %s\n", t.Table, t.Rows, rep.WouldWrite[t.Table], rep.Wrote[t.Table], t.SHA256[:12])
			}
			if !migrateStoreDryRun {
				fmt.Fprintf(cmd.OutOrStdout(), "destination %s\n", rep.Destination.SHA256)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "source after %s\n", rep.SourceAfter)
			if len(rep.NULCells) > 0 {
				fmt.Fprintf(cmd.OutOrStdout(), "NUL cells in source: %d (first: %s)%s\n", len(rep.NULCells), rep.NULCells[0], map[bool]string{true: " — scrubbed", false: " — REFUSED; pass --scrub-nul to strip them"}[migrateStoreScrub])
			}
			if rep.TriggerExtrasRemoved > 0 {
				fmt.Fprintf(cmd.OutOrStdout(), "trigger-minted wake events removed from destination: %d\n", rep.TriggerExtrasRemoved)
			}
		}
		if err != nil {
			return err
		}
		if !migrateStoreDryRun {
			fmt.Fprintln(cmd.OutOrStdout(), "OK: destination dump hash equals source dump hash; run again to prove idempotence (expect wrote=0 everywhere)")
		}
		return nil
	},
}

func init() {
	routerMigrateStoreCmd.Flags().StringVar(&migrateStoreFrom, "from", "", "source SQLite ledger path")
	routerMigrateStoreCmd.Flags().StringVar(&migrateStoreTo, "to", os.Getenv("SIRSI_ROUTER_STORE"), "destination: postgres:// DSN or SQLite path (default $SIRSI_ROUTER_STORE so a Cloud Run job on the VPC can run it)")
	routerMigrateStoreCmd.Flags().BoolVar(&migrateStoreDryRun, "dry-run", false, "report what would be written; write nothing")
	routerMigrateStoreCmd.Flags().BoolVar(&migrateStoreJSON, "json", false, "machine-readable report")
	routerMigrateStoreCmd.Flags().BoolVar(&migrateStoreScrub, "scrub-nul", false, "strip 0x00 bytes from text cells (Postgres cannot store them); the report lists every cell touched")
	routerCmd.AddCommand(routerMigrateStoreCmd)
}
