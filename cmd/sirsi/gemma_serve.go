package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/SirsiMaster/sirsi-pantheon/internal/guard"
	"github.com/SirsiMaster/sirsi-pantheon/internal/liveness"
	"github.com/SirsiMaster/sirsi-pantheon/internal/localrouter"
	"github.com/SirsiMaster/sirsi-pantheon/internal/provider"
	"github.com/SirsiMaster/sirsi-pantheon/internal/setup"
)

// SNE owns local inference on the portfolio-standard OpenAI-compatible socket.
// The retired Python mlx_lm broker used 8765.
const gemmaServerDefaultPort = 8477

var (
	gemmaServeStop        bool
	gemmaServeStatusFlag  bool
	gemmaServeQuarantine  bool
	gemmaServeRestore     bool
	gemmaServeForeground  bool
	gemmaServePort        int
	gemmaServeConcurrency int
)

var gemmaServeCmd = &cobra.Command{
	Use:   "serve",
	Short: "Start or inspect the native SNE local-inference service",
	Long: `Uses launchd to run one reboot-durable SNE process on the local machine.
Every Pantheon client shares that Go service; this command never starts a Python
inference process or a second model broker.

  sirsi gemma serve
  sirsi gemma serve --status
  sirsi gemma serve --stop
  sirsi gemma serve --quarantine
  sirsi gemma serve --restore`,
	RunE: runGemmaServe,
}

func init() {
	gemmaServeCmd.Flags().BoolVar(&gemmaServeStop, "stop", false, "Stop the local SNE service")
	gemmaServeCmd.Flags().BoolVar(&gemmaServeStatusFlag, "status", false, "Show whether SNE is ready")
	gemmaServeCmd.Flags().BoolVar(&gemmaServeQuarantine, "quarantine", false, "Hold SNE offline across Pantheon self-healing")
	gemmaServeCmd.Flags().BoolVar(&gemmaServeRestore, "restore", false, "Restore an accepted SNE service from quarantine")
	// Retained for CLI compatibility while launchd owns these choices.
	gemmaServeCmd.Flags().BoolVar(&gemmaServeForeground, "foreground", false, "Deprecated: launchd owns the SNE process")
	gemmaServeCmd.Flags().IntVar(&gemmaServePort, "port", gemmaServerDefaultPort, "Local SNE port")
	gemmaServeCmd.Flags().IntVar(&gemmaServeConcurrency, "concurrency", 0, "Deprecated: SNE profile owns concurrency")
	gemmaCmd.AddCommand(gemmaServeCmd)
	gemmaCmd.AddCommand(newGemmaStatusCmd(func(cmd *cobra.Command) error {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return fmt.Errorf("gemma status: home directory unavailable")
		}
		return gemmaServeStatus(cmd.OutOrStdout(), home, JsonOutput, false)
	}))
}

// A distinct subcommand prevents the documented status request from being sent
// as a prompt to the selected inference backend.
func newGemmaStatusCmd(status func(*cobra.Command) error) *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Inspect the native SNE service status",
		Args:  cobra.NoArgs,
		RunE:  func(cmd *cobra.Command, _ []string) error { return status(cmd) },
	}
}

func gemmaPidPath(home string) string       { return filepath.Join(home, ".sirsi/gemma-server.pid") }
func gemmaPortPath(home string) string      { return filepath.Join(home, ".sirsi/gemma-server.port") }
func gemmaServerLogPath(home string) string { return filepath.Join(home, ".sirsi/sne-server.log") }

func runGemmaServe(cmd *cobra.Command, args []string) error {
	home, _ := os.UserHomeDir()
	actions := 0
	for _, selected := range []bool{gemmaServeStop, gemmaServeStatusFlag, gemmaServeQuarantine, gemmaServeRestore} {
		if selected {
			actions++
		}
	}
	if actions > 1 {
		return fmt.Errorf("choose exactly one of --stop, --status, --quarantine, or --restore")
	}
	switch {
	case gemmaServeQuarantine:
		return gemmaServerQuarantine(home)
	case gemmaServeRestore:
		return gemmaServerRestore(home)
	case gemmaServeStop:
		return gemmaServerStop(home)
	case gemmaServeStatusFlag:
		return gemmaServeStatus(cmd.OutOrStdout(), home, JsonOutput, true)
	default:
		if setup.GemmaBrokerQuarantined() {
			return fmt.Errorf("SNE is intentionally quarantined — use `sirsi gemma serve --restore` only after candidate acceptance")
		}
		if !setup.GemmaBrokerInstalled() {
			return fmt.Errorf("SNE is not installed — run `sirsi setup`; Python inference fallback is retired")
		}
		kickCtx, cancelKick := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancelKick()
		label := fmt.Sprintf("gui/%d/%s", os.Getuid(), setup.GemmaBrokerLabel)
		if err := exec.CommandContext(kickCtx, "launchctl", "kickstart", label).Run(); err != nil {
			return fmt.Errorf("starting SNE through launchd: %w", err)
		}
		return gemmaAwaitWarm(home)
	}
}

type gemmaServiceStatus struct {
	State          string `json:"state"`
	Endpoint       string `json:"endpoint,omitempty"`
	QuarantinePath string `json:"quarantine_path,omitempty"`
	PIDSync        string `json:"pid_sync,omitempty"`
	CandidateScope string `json:"candidate_scope,omitempty"`
}

func gemmaServeStatus(w io.Writer, home string, asJSON, syncPID bool) error {
	present, path, err := gemmaStatusMarker(home)
	return gemmaServeStatusWith(w, home, asJSON, syncPID, present, path, err, gemmaStatusServerBase, liveness.SyncGemmaPidFile)
}

func gemmaStatusMarker(home string) (bool, string, error) {
	path := filepath.Join(home, "Library", "LaunchAgents", setup.GemmaBrokerLabel+".plist.quarantined")
	st, err := os.Lstat(path)
	present := err == nil
	if err == nil && !st.Mode().IsRegular() {
		err = errors.New("quarantine marker is not a regular file")
	}
	if errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	return present, path, err
}

func gemmaServeStatusWith(w io.Writer, home string, asJSON, syncPID, quarantined bool, quarantinePath string, markerErr error, findBase func(string) string, sync func(string)) error {
	status := gemmaServiceStatus{State: "no_http_200", CandidateScope: "saved_broker_port_if_valid_then_default_v1_models"}
	if markerErr != nil {
		status.State, status.QuarantinePath, status.CandidateScope = "quarantine_marker_unknown", quarantinePath, ""
	} else if quarantined {
		status.State, status.QuarantinePath = "quarantine_marker_present", quarantinePath
		status.CandidateScope = ""
	} else if base := findBase(home); base != "" {
		status.State, status.Endpoint = "endpoint_responding", base
		if syncPID {
			sync(home)
			status.PIDSync = "attempted_best_effort"
		}
	}
	if asJSON {
		return json.NewEncoder(w).Encode(status)
	}
	switch status.State {
	case "quarantine_marker_unknown":
		_, err := fmt.Fprintf(w, "Could not inspect the SNE quarantine marker at %s; endpoint was not checked.\n", status.QuarantinePath)
		return err
	case "quarantine_marker_present":
		_, err := fmt.Fprintf(w, "SNE quarantine marker present at %s; process state was not checked. Restore only an accepted candidate with `sirsi gemma serve --restore`.\n", status.QuarantinePath)
		return err
	case "endpoint_responding":
		_, err := fmt.Fprintf(w, "Local endpoint %s returned HTTP 200 from /v1/models; process identity, model and inference readiness were not verified.\n", status.Endpoint)
		return err
	default:
		_, err := fmt.Fprintln(w, "No HTTP 200 from /v1/models on the checked local broker candidates (saved port if valid, then default).")
		return err
	}
}

// Status probes only loopback and never follows redirects, so a response from a
// different host or path cannot be attributed to the selected local endpoint.
func gemmaStatusServerBase(home string) string {
	return gemmaStatusServerBaseWith(home, gemmaStatusPing)
}

func gemmaStatusPing(base string) bool {
	client := &http.Client{Transport: &http.Transport{Proxy: nil}, Timeout: 2 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Get(base + "/v1/models")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

func gemmaStatusServerBaseWith(home string, ping func(string) bool) string {
	if b, err := os.ReadFile(gemmaPortPath(home)); err == nil {
		if port, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && port > 0 && port <= 65535 {
			if base := fmt.Sprintf("http://127.0.0.1:%d", port); ping(base) {
				return base
			}
		}
	}
	base := fmt.Sprintf("http://127.0.0.1:%d", gemmaServerDefaultPort)
	if ping(base) {
		return base
	}
	return ""
}

var gemmaLaunchctl = func(args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "launchctl", args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("launchctl %s: %w (%s)", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

var gemmaLaunchdLoaded = func(target string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, "launchctl", "print", target).Run() == nil
}

var gemmaAwaitWarmFn = gemmaAwaitWarm

func gemmaServerQuarantine(home string) error {
	if err := setup.QuarantineGemmaBrokerPlist(); err != nil {
		return err
	}
	domain := fmt.Sprintf("gui/%d", os.Getuid())
	label := setup.GemmaBrokerLabel
	// Durable intent first: even if bootout reports an already-unloaded job,
	// both self-healers now lack a canonical .plist to restore.
	_ = gemmaLaunchctl("disable", domain+"/"+label)
	_ = gemmaLaunchctl("bootout", domain+"/"+label)
	target := domain + "/" + label
	deadline := time.Now().Add(10 * time.Second)
	for gemmaLaunchdLoaded(target) && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
	}
	if gemmaLaunchdLoaded(target) {
		return fmt.Errorf("broker plist is quarantined but launchd target %s is still loaded", target)
	}
	_ = os.Remove(gemmaPidPath(home))
	_ = os.Remove(gemmaPortPath(home))
	fmt.Printf("SNE local inference: QUARANTINED at %s. Pantheon self-healing will not restore it.\n", setup.GemmaBrokerQuarantinePath())
	return nil
}

func gemmaServerRestore(home string) error {
	domain := fmt.Sprintf("gui/%d", os.Getuid())
	label := setup.GemmaBrokerLabel
	if err := gemmaLaunchctl("enable", domain+"/"+label); err != nil {
		return err
	}
	if err := setup.RestoreGemmaBrokerPlist(); err != nil {
		return err
	}
	if err := gemmaLaunchctl("bootstrap", domain, setup.GemmaBrokerPlistPath()); err != nil {
		// Fail closed: a candidate that cannot bootstrap returns to quarantine.
		_ = setup.QuarantineGemmaBrokerPlist()
		_ = gemmaLaunchctl("disable", domain+"/"+label)
		return err
	}
	if err := gemmaAwaitWarmFn(home); err != nil {
		_ = gemmaServerQuarantine(home)
		return fmt.Errorf("restored broker failed readiness and was re-quarantined: %w", err)
	}
	return nil
}

func gemmaAwaitWarm(home string) error {
	base := fmt.Sprintf("http://127.0.0.1:%d", gemmaServePort)
	for i := 0; i < 45; i++ {
		time.Sleep(2 * time.Second)
		if gemmaServerPing(base) {
			fmt.Printf("✓ SNE is WARM at %s.\n", base)
			liveness.SyncGemmaPidFile(home)
			return nil
		}
	}
	return fmt.Errorf("SNE didn't become healthy in ~90s — check %s", gemmaServerLogPath(home))
}

func gemmaServerStop(home string) error {
	b, err := os.ReadFile(gemmaPidPath(home))
	if err != nil {
		fmt.Println("No local inference process recorded.")
		return nil
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	if pid > 0 {
		_ = guard.HapiUnregisterGoverned(pid)
		_ = syscall.Kill(-pid, syscall.SIGTERM)
		_ = syscall.Kill(pid, syscall.SIGTERM)
	}
	_ = os.Remove(gemmaPidPath(home))
	_ = os.Remove(gemmaPortPath(home))
	fmt.Printf("Stopped SNE local inference (pid %d).\n", pid)
	if setup.GemmaBrokerInstalled() {
		fmt.Println("Note: launchd will restore it. To keep it safely off: sirsi gemma serve --quarantine")
	}
	return nil
}

func gemmaServerBase(home string) string {
	// The launchd-owned SNE (ADR-040 successor) does not write the old broker's
	// port file, so a missing or stale file falls through to the default port.
	if b, err := os.ReadFile(gemmaPortPath(home)); err == nil {
		if port, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && port != 0 {
			if base := fmt.Sprintf("http://127.0.0.1:%d", port); gemmaServerPingFn(base) {
				return base
			}
		}
	}
	if base := fmt.Sprintf("http://127.0.0.1:%d", gemmaServerDefaultPort); gemmaServerPingFn(base) {
		return base
	}
	return ""
}

// gemmaServerPingFn is the injectable liveness probe (Rule A16).
var gemmaServerPingFn = gemmaServerPing

func gemmaServerPing(base string) bool {
	cl := &http.Client{Timeout: 2 * time.Second}
	resp, err := cl.Get(base + "/v1/models")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

func gemmaWarmComplete(base, model, prompt string, maxTokens int) (string, error) {
	return gemmaWarmCompleteContext(context.Background(), base, model, prompt, maxTokens)
}

func gemmaWarmCompleteContext(ctx context.Context, base, model, prompt string, maxTokens int) (string, error) {
	home, e := os.UserHomeDir()
	if e != nil {
		return "", e
	}
	path := provider.SelectedLocalProfilePath(home, provider.LoadConf(home))
	if path != "" {
		p, e := provider.ReadLocalProfile(path)
		if e != nil {
			return "", e
		}
		selectedBase := strings.TrimSuffix(strings.TrimRight(p.Endpoint, "/"), "/v1")
		if strings.TrimRight(base, "/") != selectedBase || model != p.Model {
			return "", fmt.Errorf("request differs from selected broker endpoint/model identity")
		}
		if maxTokens <= 0 || maxTokens > p.OutputTokens {
			maxTokens = p.OutputTokens
		}
		return gemmaWarmCompleteProfile(ctx, base, model, prompt, maxTokens, p.AccessTokenFile, provider.ProfileRequestTimeoutSeconds(p))
	}
	return gemmaWarmCompleteProfile(ctx, base, model, prompt, maxTokens, "")
}

func gemmaWarmCompleteProfile(ctx context.Context, base, model, prompt string, maxTokens int, tokenFile string, requestTimeoutSeconds ...int) (string, error) {
	bearer, err := gemmaBrokerBearer(tokenFile)
	if err != nil {
		return "", err
	}
	body, _ := json.Marshal(map[string]any{
		"model": model,
		"messages": []map[string]string{
			{"role": "system", "content": localrouter.SystemPrompt()},
			{"role": "user", "content": prompt},
		},
		"max_tokens":  maxTokens,
		"temperature": 0,
		"stream":      false,
	})
	requestTimeout := 5 * time.Minute
	if len(requestTimeoutSeconds) > 0 && requestTimeoutSeconds[0] != 0 {
		if requestTimeoutSeconds[0] < 1 || requestTimeoutSeconds[0] > 600 {
			return "", fmt.Errorf("request_timeout_seconds must be 1..600")
		}
		requestTimeout = time.Duration(requestTimeoutSeconds[0]) * time.Second
	}
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < requestTimeout {
		requestTimeout = time.Until(deadline)
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if requestTimeout <= 0 {
		return "", context.DeadlineExceeded
	}
	cl := &http.Client{Timeout: requestTimeout}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/v1/chat/completions", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := cl.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", gemmaBrokerError(resp, bearer)
	}
	var out struct {
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", err
	}
	if len(out.Choices) == 0 {
		return "", fmt.Errorf("SNE returned no choices")
	}
	if out.Choices[0].FinishReason == "length" {
		return "", fmt.Errorf("native inference draft truncated at token limit")
	}
	return gemmaClean(out.Choices[0].Message.Content), nil
}
