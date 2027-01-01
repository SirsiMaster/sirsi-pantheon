package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sync"

	"github.com/SirsiMaster/sirsi-pantheon/internal/apollo"
	"github.com/spf13/cobra"
)

type apolloAppDependencies struct {
	home  func() (string, error)
	chat  func(context.Context, string, apollo.InstalledAppRequest) (apollo.InstalledAppResult, error)
	lists func(context.Context, string, string) error
}

var apolloAppMu sync.RWMutex
var apolloAppDeps = apolloAppDependencies{home: os.UserHomeDir, chat: apollo.ChatInstalledApp, lists: apollo.InstalledAppLists}

func getApolloAppDependencies() apolloAppDependencies {
	apolloAppMu.RLock()
	defer apolloAppMu.RUnlock()
	return apolloAppDeps
}

func setApolloAppDependencies(deps apolloAppDependencies) {
	apolloAppMu.Lock()
	defer apolloAppMu.Unlock()
	apolloAppDeps = deps
}

// installedApolloAppServes is nil when the chat belongs to the installed app:
// the shared Gemma always, any other model when the app lists it.
func installedApolloAppServes(ctx context.Context, model string) error {
	if apollo.IsInstalledAppModel(model) {
		return nil
	}
	deps := getApolloAppDependencies()
	home, err := deps.home()
	if err != nil {
		return fmt.Errorf("locate installed Apollo app: %w", err)
	}
	return deps.lists(ctx, home, model)
}

func runInstalledApolloAppChat(cmd *cobra.Command, messages []apollo.ChatMessage) error {
	mode := apolloMode
	if !cmd.Flags().Changed("mode") {
		mode = "" // the app model list decides: flash unless unavailable
	}
	// Native conversation IDs do not apply to the app's OpenAI text request.
	// Refuse rather than silently imply authenticated native-session binding.
	if apolloRequestID != "" || apolloSessionID != "" {
		return fmt.Errorf("native --request-id/--session-id are not supported by the installed Apollo app text route")
	}
	deps := getApolloAppDependencies()
	home, err := deps.home()
	if err != nil {
		return fmt.Errorf("locate installed Apollo app: %w", err)
	}
	result, err := deps.chat(cmd.Context(), home, apollo.InstalledAppRequest{
		Model: apolloModelID, Mode: mode,
		Messages: messages, MaxOutputTokens: apolloMaxOutput,
	})
	if err != nil {
		return err
	}
	if JsonOutput {
		return json.NewEncoder(cmd.OutOrStdout()).Encode(result)
	}
	if result.Guarantee == "" {
		_, err = fmt.Fprintf(cmd.ErrOrStderr(), "[Apollo tier: %s; guarantee unavailable]\n", result.Tier)
	} else {
		_, err = fmt.Fprintf(cmd.ErrOrStderr(), "[Apollo tier: %s; %s]\n", result.Tier, result.Guarantee)
	}
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(cmd.OutOrStdout(), result.Text)
	return err
}
