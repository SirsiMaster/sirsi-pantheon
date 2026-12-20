package main_test

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// closeNoteEnv builds an isolated router (temp root + temp db, never the live
// one) and returns a runner plus a send helper that returns the new item id.
func closeNoteEnv(t *testing.T) (run func(args ...string) (string, string, error), send func(from, to, title string) string) {
	t.Helper()
	tmp := t.TempDir()
	if err := os.MkdirAll(filepath.Join(tmp, ".agents", "idea-router"), 0o755); err != nil {
		t.Fatal(err)
	}
	// The completion-proof gate resolves a git caller boundary before close.
	if out, err := exec.Command("git", "-C", tmp, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	writeRouterTestAgents(t, tmp, "claude-fw", "claude-home")
	db := filepath.Join(tmp, "router.db")
	run = func(args ...string) (string, string, error) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, testBinary, args...)
		cmd.Dir, cmd.Env = tmp, sirsiTestEnv(tmp, db, "SIRSI_ROUTER_STORE_WAKE=1")
		var o, e bytes.Buffer
		cmd.Stdout, cmd.Stderr = &o, &e
		err := cmd.Run()
		return o.String(), e.String(), err
	}
	send = func(from, to, title string) string {
		t.Helper()
		out, errOut, err := run("router", "send", "--from", from, "--to", to,
			"--type", "review", "--title", title, "--instructions", "question")
		if err != nil {
			t.Fatalf("send failed: %v\n%s\n%s", err, out, errOut)
		}
		i := strings.LastIndex(out, ": ")
		if i < 0 {
			t.Fatalf("could not parse sent id from: %s", out)
		}
		return strings.TrimSpace(out[i+2:])
	}
	return run, send
}

func TestRouterCloseNote(t *testing.T) {
	t.Parallel()
	const note = "Note: claude-fw was not told. To answer them, send: sirsi router respond "

	cases := []struct {
		name     string
		from     string // item sender
		title    string
		args     []string // extra close args
		wantNote bool
	}{
		{"result from another sender", "claude-fw", "q1", []string{"--result", "answer"}, true},
		{"no result", "claude-fw", "q2", nil, false},
		{"quiet", "claude-fw", "q3", []string{"--result", "answer", "--quiet"}, false},
		{"json", "claude-fw", "q4", []string{"--result", "answer", "--json"}, false},
		{"sender is the acting agent", "claude-home", "q5", []string{"--result", "answer"}, false},
		{"item is itself a response", "claude-fw", "RESPONSE: q6", []string{"--result", "answer"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			run, send := closeNoteEnv(t)
			id := send(tc.from, "claude-home", tc.title)
			args := append([]string{"router", "close", id, "--agent", "claude-home"}, tc.args...)
			out, errOut, err := run(args...)
			if err != nil {
				t.Fatalf("close failed: %v\n%s\n%s", err, out, errOut)
			}
			if !strings.Contains(out, "Closed "+id) {
				t.Fatalf("stdout lost the Closed line:\n%s", out)
			}
			if strings.Contains(out, "Note:") {
				t.Fatalf("note leaked to stdout:\n%s", out)
			}
			if got := strings.Contains(errOut, note+id); got != tc.wantNote {
				t.Fatalf("note on stderr = %v, want %v:\n%s", got, tc.wantNote, errOut)
			}
		})
	}
}

// The note's advice must be true: respond works on an item already closed by
// close, notifies the sender once, and keeps the first recorded result.
func TestRouterRespondAfterClose(t *testing.T) {
	t.Parallel()
	run, send := closeNoteEnv(t)
	id := send("claude-fw", "claude-home", "ask")
	if out, errOut, err := run("router", "close", id, "--agent", "claude-home", "--result", "FIRST-ANSWER"); err != nil {
		t.Fatalf("close failed: %v\n%s\n%s", err, out, errOut)
	}
	out, errOut, err := run("router", "respond", id, "--agent", "claude-home", "--result", "SECOND-ANSWER")
	if err != nil {
		t.Fatalf("respond after close failed: %v\n%s\n%s", err, out, errOut)
	}
	if !strings.Contains(out, "Notified claude-fw") {
		t.Fatalf("respond did not notify:\n%s", out)
	}
	out, _, err = run("router", "pull", "claude-fw")
	if err != nil || !strings.Contains(out, "1 open items for claude-fw") || !strings.Contains(out, "RESPONSE: ask") {
		t.Fatalf("sender should have exactly one response: %v\n%s", err, out)
	}
	out, _, err = run("router", "show", id)
	if err != nil || !strings.Contains(out, "FIRST-ANSWER") || strings.Contains(out, "SECOND-ANSWER") {
		t.Fatalf("recorded result must stay the first one: %v\n%s", err, out)
	}
}
