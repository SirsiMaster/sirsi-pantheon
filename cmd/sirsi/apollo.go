package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/SirsiMaster/sirsi-inference/apollo/fleetservice"
	"github.com/SirsiMaster/sirsi-pantheon/internal/apollo"
	"github.com/spf13/cobra"
)

var (
	apolloEngine  string
	apolloMachine string
	apolloCores   int
	apolloMemory  int64
	apolloSwap    int64
	apolloEstates string

	// Cluster commands consume the negotiated Apollo v1 service contract. The
	// endpoint must be HTTPS; credentials live in the installed transport, not
	// in flags, config output, or a request body.
	apolloClusterEndpoint string
	apolloRequestID       string
	apolloIdempotencyKey  string
	apolloSessionID       string
	apolloModelID         string
	apolloMode            string
	apolloPrecision       string
	apolloMaxOutput       uint32
	apolloPrompt          string
	apolloReadStdin       bool
	apolloMachines        string
	apolloJobID           string
	apolloEventAfter      uint64
)

var apolloCmd = &cobra.Command{
	Use:   "apollo",
	Short: "Plan Apollo inference against a selected measured machine",
	Long: `Apollo is Pantheon's inference planning surface. It lists configured SNE
routes and detected chip estates for each typed machine-capacity receipt, then
validates a resource plan without starting a model or reserving device memory.
SNE remains the execution authority.`,
}

var apolloCatalogCmd = &cobra.Command{
	Use:   "catalog",
	Short: "Show selectable Apollo machines, engines, and chip estates",
	RunE: func(cmd *cobra.Command, args []string) error {
		home, err := os.UserHomeDir()
		if err != nil {
			return fmt.Errorf("locate home directory: %w", err)
		}
		catalog, err := apollo.Collect(home)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(catalog)
	},
}

var apolloPlanCmd = &cobra.Command{
	Use:   "plan",
	Short: "Validate an Apollo run plan without starting inference",
	RunE: func(cmd *cobra.Command, args []string) error {
		home, err := os.UserHomeDir()
		if err != nil {
			return fmt.Errorf("locate home directory: %w", err)
		}
		catalog, err := apollo.Collect(home)
		if err != nil {
			return err
		}
		estates := splitApolloEstates(apolloEstates)
		plan, err := apollo.BuildPlanForMachine(catalog, apolloMachine, apolloEngine, apolloCores, apolloMemory*1024*1024*1024, apolloSwap*1024*1024*1024, estates)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(plan)
	},
}

var apolloTelemetryCmd = &cobra.Command{
	Use:   "telemetry",
	Short: "Read the latest SNE-owned Apollo session telemetry",
	RunE: func(cmd *cobra.Command, args []string) error {
		home, err := os.UserHomeDir()
		if err != nil {
			return fmt.Errorf("locate home directory: %w", err)
		}
		read, err := apollo.ReadTelemetry(home)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(read)
	},
}

var apolloOverviewCmd = &cobra.Command{
	Use:   "overview",
	Short: "Is Apollo running here: version, default model, modes, speed and machines",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		home, err := os.UserHomeDir()
		if err != nil {
			return fmt.Errorf("locate home directory: %w", err)
		}
		o := apollo.ReadOverview(home)
		if JsonOutput {
			return json.NewEncoder(cmd.OutOrStdout()).Encode(o)
		}
		w := cmd.OutOrStdout()
		fmt.Fprintln(w, o.Headline)
		if o.Advice != "" {
			fmt.Fprintln(w, "What to do: "+o.Advice)
		}
		if m := o.DefaultModel; m != nil {
			fmt.Fprintf(w, "Default model: %s (%s)\n", m.Name, m.Variant)
		}
		if d := o.Deployment; d != nil {
			fmt.Fprintf(w, "Default setup: %s, %s mode, %s\n", d.Name, d.Mode, d.State)
		}
		if a := o.LastAnswer; a != nil {
			label := a.Model
			if a.Mode != "" {
				label += ", " + a.Mode
			}
			fmt.Fprintf(w, "Speed, last hour: about %.0f tokens/s (median of %d answers; latest %s)\n", a.TokensPerSecond, a.Answers, label)
		} else if o.State == "running" {
			fmt.Fprintln(w, "Speed, last hour: no recent answers long enough to measure")
		}
		for _, m := range o.Machines {
			state := "offline"
			if m.Online {
				state = "online"
			}
			fmt.Fprintf(w, "Machine: %s, %s, Apollo %s, %s\n", m.Name, m.Chip, m.ApolloVersion, state)
		}
		return nil
	},
}

var apolloCapabilitiesCmd = &cobra.Command{
	Use:   "capabilities",
	Short: "Read authenticated Apollo cluster capabilities",
	RunE:  refuseApolloClusterCommand,
}

var apolloChatCmd = &cobra.Command{
	Use:     "chat",
	Aliases: []string{"admit"},
	Short:   "Run profile-bound, Ma'at-admitted Apollo native inference",
	Long: `Runs the installed Apollo profile only: the current macOS user is the
principal, Ma'at provides live all-rank memory fences, and Apollo owns pinned
native workers and teardown. The command accepts no endpoint, token, model path,
or worker-path override. Every model the installed Apollo app lists, and the
shared Gemma, uses that signed app's loopback profile instead; the existing
Apollo service owns admission and teardown there. That route accepts --mode plain
or flash (default flash, or plain where the app lists flash as unavailable);
--precision is ignored. A sent request never falls back to the other mode. Only a person running this command sends a completion.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		messages, err := apolloChatMessages(cmd)
		if err != nil {
			return err
		}
		appErr := installedApolloAppServes(cmd.Context(), apolloModelID)
		if appErr == nil {
			return runInstalledApolloAppChat(cmd, messages)
		}
		requestID, err := apolloOpaqueID(apolloRequestID)
		if err != nil {
			return err
		}
		sessionID, err := apolloOpaqueID(apolloSessionID)
		if err != nil {
			return err
		}
		output := cmd.OutOrStdout()
		var rendered bytes.Buffer
		if JsonOutput {
			output = &rendered
		}
		metrics, err := runInstalledApolloNativeChat(cmd.Context(), messages, requestID, sessionID, output)
		if err != nil {
			return errors.Join(err, appErr)
		}
		if JsonOutput {
			return json.NewEncoder(cmd.OutOrStdout()).Encode(apolloNativeChatResult{Contract: fleetservice.Contract, Text: rendered.String(), Metrics: metrics})
		}
		_, err = fmt.Fprintln(cmd.OutOrStdout(), "\n[completed; Ma'at fences released]")
		return err
	},
}

// apolloNativeChatResult carries measurements from the actual executor. They
// are read after Run but before Release, never inferred from a recipe or plan.
type apolloNativeChatResult struct {
	Contract string                  `json:"contract"`
	Text     string                  `json:"text"`
	Metrics  fleetservice.RunMetrics `json:"metrics"`
}

// runApolloChat owns the command's terminal-state accounting as well as its
// rendering. JSON is a representation choice, never a reason to skip the
// completed/failed state transition that decides the command's exit status.
func runApolloChat(cmd *cobra.Command, client *apollo.ClusterClient) error {
	if client == nil {
		return fmt.Errorf("Apollo cluster client is required")
	}
	messages, err := apolloChatMessages(cmd)
	if err != nil {
		return err
	}
	requestID, err := apolloOpaqueID(apolloRequestID)
	if err != nil {
		return err
	}
	sessionID, err := apolloOpaqueID(apolloSessionID)
	if err != nil {
		return err
	}
	idempotencyKey, err := apolloOpaqueID(apolloIdempotencyKey)
	if err != nil {
		return err
	}
	prepared, err := client.Prepare(cmd.Context(), apollo.PrepareRequest{
		Contract: apollo.ClusterContractV1, RequestID: requestID, SessionID: sessionID,
		ModelID: apolloModelID, Machines: splitApolloMachines(apolloMachines), Mode: apolloMode,
		Precision: apolloPrecision, Messages: messages, MaxOutputTokens: apolloMaxOutput,
	})
	if err != nil {
		return err
	}
	job, err := client.CreateJob(cmd.Context(), prepared, idempotencyKey)
	if err != nil {
		return err
	}
	completed := false
	failed := ""
	err = client.Events(cmd.Context(), job, 0, func(event apollo.Event) error {
		switch event.Type {
		case "completed":
			completed = true
		case "failed", "cancelled", "orphan_unknown": //nolint:misspell // Preserve the existing Apollo wire-state spelling.
			failed = event.Type
			if event.ErrorCode != "" {
				failed += ": " + event.ErrorCode
			}
		}
		if JsonOutput {
			return json.NewEncoder(cmd.OutOrStdout()).Encode(event)
		}
		if event.Type == "token" {
			_, err := fmt.Fprint(cmd.OutOrStdout(), event.Text)
			return err
		}
		return nil
	})
	if err != nil {
		return err
	}
	if failed != "" || !completed {
		if failed == "" {
			failed = "completed event was not observed"
		}
		return fmt.Errorf("Apollo job %s did not complete successfully: %s", job.JobID, failed)
	}
	if !JsonOutput {
		_, err = fmt.Fprintln(cmd.OutOrStdout(), "\n[completed; all rank resources released]")
	}
	return err
}

var apolloStatusCmd = &cobra.Command{
	Use:   "status",
	Short: "Read the authenticated state of an Apollo cluster job",
	RunE:  refuseApolloClusterCommand,
}

var apolloCancelCmd = &cobra.Command{
	Use:   "cancel",
	Short: "Request bounded cancellation and rank release for an Apollo job",
	RunE:  refuseApolloClusterCommand,
}

var apolloEventsCmd = &cobra.Command{
	Use:   "events",
	Short: "Replay ordered Apollo cluster job events",
	RunE:  refuseApolloClusterCommand,
}

func refuseApolloClusterCommand(cmd *cobra.Command, args []string) error {
	return fmt.Errorf("Apollo cluster commands are unavailable: enrolled authentication transport and verified endpoint/session binding are not installed")
}

func configuredApolloClusterClient() (*apollo.ClusterClient, error) {
	return nil, fmt.Errorf("Apollo cluster commands are unavailable: enrolled authentication transport and verified endpoint/session binding are not installed")
}

func apolloChatMessages(cmd *cobra.Command) ([]apollo.ChatMessage, error) {
	if apolloReadStdin && strings.TrimSpace(apolloPrompt) != "" {
		return nil, fmt.Errorf("choose either --prompt or --stdin")
	}
	prompt := apolloPrompt
	if apolloReadStdin {
		content, err := io.ReadAll(io.LimitReader(cmd.InOrStdin(), 32769))
		if err != nil {
			return nil, fmt.Errorf("read Apollo prompt: %w", err)
		}
		if len(content) > 32768 {
			return nil, fmt.Errorf("Apollo prompt exceeds the 32 KiB service limit")
		}
		prompt = string(content)
	}
	if strings.TrimSpace(prompt) == "" {
		return nil, fmt.Errorf("provide chat text with --prompt or --stdin")
	}
	return []apollo.ChatMessage{{Role: "user", Content: prompt}}, nil
}

func apolloOpaqueID(value string) (string, error) {
	if value = strings.TrimSpace(value); value != "" {
		if !apolloSafeID(value) {
			return "", fmt.Errorf("Apollo request and session ids must use only letters, numbers, hyphens, or underscores")
		}
		return value, nil
	}
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate Apollo request identity: %w", err)
	}
	return hex.EncodeToString(raw[:]), nil
}

func apolloSafeID(value string) bool {
	if len(value) == 0 || len(value) > 128 {
		return false
	}
	for _, r := range value {
		if !(r >= 'a' && r <= 'z') && !(r >= 'A' && r <= 'Z') && !(r >= '0' && r <= '9') && r != '-' && r != '_' {
			return false
		}
	}
	return true
}

func splitApolloMachines(raw string) []string {
	machines := splitApolloEstates(raw)
	if len(machines) == 0 {
		return []string{"auto"}
	}
	return machines
}

func splitApolloEstates(raw string) []string {
	var out []string
	for _, value := range strings.Split(raw, ",") {
		if value = strings.TrimSpace(value); value != "" {
			out = append(out, value)
		}
	}
	return out
}

func init() {
	apolloPlanCmd.Flags().StringVar(&apolloEngine, "engine", "", "Configured Apollo engine id")
	apolloPlanCmd.Flags().StringVar(&apolloMachine, "machine", "this-mac", "Machine id from the typed Apollo capacity catalog")
	apolloPlanCmd.Flags().IntVar(&apolloCores, "cores", 0, "Requested logical CPU cores")
	apolloPlanCmd.Flags().Int64Var(&apolloMemory, "memory-gib", 0, "Requested unified-memory envelope in GiB")
	apolloPlanCmd.Flags().Int64Var(&apolloSwap, "swap-gib", 0, "Requested swap ceiling in GiB (admission checks live pressure separately)")
	apolloPlanCmd.Flags().StringVar(&apolloEstates, "estates", "", "Comma-separated detected chip estate ids")

	apolloChatCmd.Flags().StringVar(&apolloRequestID, "request-id", "", "Opaque request id bound to the authenticated session")
	apolloChatCmd.Flags().StringVar(&apolloSessionID, "session-id", "", "Opaque authenticated conversation session id")
	apolloChatCmd.Flags().StringVar(&apolloModelID, "model", "", "Exact registered model id")
	apolloChatCmd.Flags().StringVar(&apolloMode, "mode", "plain", "Inference mode: plain or flash (the installed Apollo app route defaults to flash)")
	apolloChatCmd.Flags().StringVar(&apolloPrecision, "precision", "Q8", "Exact admitted precision (native profile only; ignored by the installed Apollo app route)")
	apolloChatCmd.Flags().Uint32Var(&apolloMaxOutput, "max-output-tokens", 0, "Maximum output token count")
	apolloChatCmd.Flags().StringVar(&apolloPrompt, "prompt", "", "One user chat message")
	apolloChatCmd.Flags().BoolVar(&apolloReadStdin, "stdin", false, "Read one user chat message from standard input")
	for _, command := range []*cobra.Command{apolloStatusCmd, apolloCancelCmd, apolloEventsCmd} {
		command.Flags().StringVar(&apolloJobID, "job-id", "", "Authoritative Apollo job id")
	}
	apolloEventsCmd.Flags().Uint64Var(&apolloEventAfter, "after", 0, "Last persisted event sequence; replay starts after it")
	apolloCmd.AddCommand(apolloOverviewCmd, apolloCatalogCmd, apolloPlanCmd, apolloTelemetryCmd, apolloCapabilitiesCmd, apolloChatCmd, apolloStatusCmd, apolloEventsCmd, apolloCancelCmd)
}
