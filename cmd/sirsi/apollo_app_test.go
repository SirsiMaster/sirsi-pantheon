package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/apollo"
	"github.com/spf13/cobra"
)

func TestApolloInstalledAppCommandDispatch(t *testing.T) {
	oldDeps := getApolloAppDependencies()
	oldModel, oldMode, oldPrecision, oldPrompt, oldRequest, oldSession := apolloModelID, apolloMode, apolloPrecision, apolloPrompt, apolloRequestID, apolloSessionID
	oldOutput, oldStdin, oldJSON := apolloMaxOutput, apolloReadStdin, JsonOutput
	t.Cleanup(func() {
		setApolloAppDependencies(oldDeps)
		apolloModelID, apolloMode, apolloPrecision, apolloPrompt, apolloRequestID, apolloSessionID = oldModel, oldMode, oldPrecision, oldPrompt, oldRequest, oldSession
		apolloMaxOutput, apolloReadStdin, JsonOutput = oldOutput, oldStdin, oldJSON
	})
	for _, tc := range []struct {
		name, mode, precision, request string
		homeErr, chatErr, humanOutput  bool
		wantErr, guarantee             string
	}{
		{name: "plain", mode: "plain"},
		{name: "flash", mode: "flash", humanOutput: true, guarantee: "exact"},
		{name: "default mode is left to the app list", mode: "", humanOutput: true, guarantee: "exact"},
		{name: "precision is ignored", mode: "plain", precision: "Q8"},
		{name: "native session ID", mode: "plain", request: "native-id", wantErr: "not supported"},
		{name: "home failure", mode: "plain", homeErr: true, wantErr: "fixture home"},
		{name: "app failure", mode: "plain", chatErr: true, wantErr: "fixture app"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := &cobra.Command{}
			var out, stderr bytes.Buffer
			cmd.SetOut(&out)
			cmd.SetErr(&stderr)
			cmd.Flags().String("mode", "plain", "")
			cmd.Flags().String("precision", "Q8", "")
			if tc.mode != "" {
				if err := cmd.Flags().Set("mode", tc.mode); err != nil {
					t.Fatal(err)
				}
			}
			if tc.precision != "" {
				if err := cmd.Flags().Set("precision", tc.precision); err != nil {
					t.Fatal(err)
				}
			}
			wantMode := tc.mode
			apolloModelID, apolloMode, apolloPrecision, apolloPrompt = apollo.InstalledAppModel, tc.mode, tc.precision, "fixture prompt"
			apolloMaxOutput, apolloReadStdin, JsonOutput = 64, false, !tc.humanOutput
			apolloRequestID, apolloSessionID = tc.request, ""
			homeFn := func() (string, error) {
				if tc.homeErr {
					return "", errors.New("fixture home")
				}
				return "/fixture", nil
			}
			calls := 0
			chatFn := func(_ context.Context, home string, in apollo.InstalledAppRequest) (apollo.InstalledAppResult, error) {
				calls++
				if tc.wantErr != "" && !tc.chatErr {
					t.Fatal("refused input reached app")
				}
				if home != "/fixture" || in.Model != apollo.InstalledAppModel || in.Mode != wantMode || in.MaxOutputTokens != 64 {
					t.Fatalf("unbound input %+v", in)
				}
				if tc.chatErr {
					return apollo.InstalledAppResult{}, errors.New("fixture app")
				}
				return apollo.InstalledAppResult{Contract: "sirsi.apollo.installed-loopback.v1", Text: "fixture answer", Tier: wantMode, Guarantee: tc.guarantee}, nil
			}
			setApolloAppDependencies(apolloAppDependencies{home: homeFn, chat: chatFn})
			err := apolloChatCmd.RunE(cmd, nil)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error=%v", err)
				}
				return
			}
			if err != nil || calls != 1 || !strings.Contains(out.String(), "fixture answer") {
				t.Fatalf("err=%v calls=%d output=%s", err, calls, &out)
			}
			if tc.humanOutput {
				want := tc.guarantee
				if want == "" {
					want = "guarantee unavailable"
				}
				if out.String() != "fixture answer\n" || stderr.String() != "[Apollo tier: "+wantMode+"; "+want+"]\n" {
					t.Fatalf("stdout=%q stderr=%q", out.String(), stderr.String())
				}
			} else if stderr.Len() != 0 {
				t.Fatalf("JSON mode wrote a status line: %q", stderr.String())
			}
			if strings.Contains(out.String(), "fences released") {
				t.Fatal("app path claimed native-fence cleanup")
			}
		})
	}
}

// A model the app lists goes to the app; one it does not list stays on the
// native path, and the app's reason is reported with the native refusal.
func TestApolloChatRoutesAppListedModels(t *testing.T) {
	oldDeps := getApolloAppDependencies()
	oldModel, oldMode, oldPrompt, oldOutput, oldJSON := apolloModelID, apolloMode, apolloPrompt, apolloMaxOutput, JsonOutput
	t.Cleanup(func() {
		setApolloAppDependencies(oldDeps)
		apolloModelID, apolloMode, apolloPrompt, apolloMaxOutput, JsonOutput = oldModel, oldMode, oldPrompt, oldOutput, oldJSON
	})
	const listed = "sirsi/Qwen4-35B-A3B-abliterated-4bit-g64"
	var sent []string
	setApolloAppDependencies(apolloAppDependencies{
		home: func() (string, error) { return "/fixture", nil },
		lists: func(_ context.Context, _, model string) error {
			if model != listed {
				return errors.New("fixture not listed")
			}
			return nil
		},
		chat: func(_ context.Context, _ string, in apollo.InstalledAppRequest) (apollo.InstalledAppResult, error) {
			sent = append(sent, in.Model)
			return apollo.InstalledAppResult{Text: "fixture answer"}, nil
		},
	})
	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	cmd.Flags().String("mode", "plain", "")
	apolloPrompt, apolloMaxOutput, JsonOutput = "fixture prompt", 64, false

	apolloModelID = listed
	if err := apolloChatCmd.RunE(cmd, nil); err != nil || len(sent) != 1 || sent[0] != listed {
		t.Fatalf("err=%v sent=%v", err, sent)
	}
	apolloModelID = "unlisted"
	if err := apolloChatCmd.RunE(cmd, nil); err == nil || !strings.Contains(err.Error(), "fixture not listed") || len(sent) != 1 {
		t.Fatalf("err=%v sent=%v", err, sent)
	}
}
