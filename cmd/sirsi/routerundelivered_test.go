package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
	"github.com/SirsiMaster/sirsi-pantheon/internal/work"
)

// The warning goes to stderr only; --json stdout is byte-for-byte the same.
func TestRouterPullUndeliveredWarningIsStderrOnly(t *testing.T) {
	items := []work.Item{{ID: "i1", From: "f", To: "lane", Status: "open", Title: "t", Opened: "2026-10-25T00:00:00Z"}}
	run := func(notice bool) (string, string) {
		routerstore.TakeUndeliveredNotices()
		var out, warn bytes.Buffer
		cmd := routerPullFixtureCommand(t, func(string) ([]work.Item, error) {
			if notice {
				routerstore.NoteUndelivered([]routerstore.UndeliveredNotice{{ID: "n-" + t.Name(), Method: "SendGuarded", At: time.Now(), Status: 401, To: "codex", Title: "ship it"}})
			}
			return items, nil
		}, &out, &warn)
		cmd.SetArgs([]string{"pull", "lane", "--json"})
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}
		return out.String(), warn.String()
	}
	cleanOut, cleanWarn := run(false)
	out, warn := run(true)
	if out != cleanOut || cleanWarn != "" {
		t.Fatalf("stdout changed or noisy without notice:\n%q\n%q", out, cleanOut)
	}
	for _, want := range []string{"1 message(s) from this lane were NOT delivered", "SendGuarded to codex \"ship it\"", "(id n-", "Check, then send again."} {
		if !strings.Contains(warn, want) {
			t.Fatalf("stderr missing %q: %q", want, warn)
		}
	}
	if strings.Contains(out, "NOT delivered") {
		t.Fatal("warning leaked into stdout")
	}
}

func seedUndelivered(id string) {
	routerstore.TakeUndeliveredNotices()
	routerstore.NoteUndelivered([]routerstore.UndeliveredNotice{{ID: id, Method: "SendGuarded", At: time.Now(), Status: 401, To: "codex", Title: "ship it"}})
}

// Lanes are agents whose shell tools capture stderr through a pipe: the warning
// must reach a piped stderr.
func TestUndeliveredWarningPrintsToPipedStderr(t *testing.T) {
	t.Setenv(undeliveredNoticeEnv, "")
	seedUndelivered("pipe-1")
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd := &cobra.Command{Use: "x"}
	cmd.SetErr(w)
	warnUndelivered(cmd)
	_ = w.Close()
	b, _ := io.ReadAll(r)
	if !strings.Contains(string(b), "NOT delivered") || !strings.Contains(string(b), "(id pipe-1)") {
		t.Fatalf("piped stderr did not get the warning: %q", b)
	}
}

func TestUndeliveredWarningOptOutPrintsNothing(t *testing.T) {
	t.Setenv(undeliveredNoticeEnv, "0")
	seedUndelivered("quiet-1")
	var warn bytes.Buffer
	cmd := &cobra.Command{Use: "x"}
	cmd.SetErr(&warn)
	warnUndelivered(cmd)
	if warn.Len() != 0 {
		t.Fatalf("opt-out still printed: %q", warn.String())
	}
}

// The wake paths parse `router pull` output: their child must carry the opt-out
// and keep the rest of the inherited environment.
func TestWakePullChildCarriesTheOptOut(t *testing.T) {
	t.Setenv("SIRSI_TEST_INHERITED", "yes")
	c := newQuietPullCmd(context.Background(), "/bin/sirsi", "lane-a")
	if got := strings.Join(c.Args, " "); got != "/bin/sirsi router pull lane-a" {
		t.Fatalf("args=%q", got)
	}
	env := strings.Join(c.Env, "\n")
	for _, want := range []string{undeliveredNoticeEnv + "=0", "SIRSI_TEST_INHERITED=yes"} {
		if !strings.Contains(env, want) {
			t.Fatalf("child env missing %q", want)
		}
	}
}

// A late re-send is reported on stderr in place of the warning; stdout and the
// exit status of the command that triggered it do not change.
func TestLateResendLeavesStdoutAndExitCodeUnchanged(t *testing.T) {
	old := resendHeldFn
	t.Cleanup(func() { resendHeldFn = old })
	items := []work.Item{{ID: "i1", From: "f", To: "lane", Status: "open", Title: "t", Opened: "2026-10-25T00:00:00Z"}}
	run := func(notice bool) (string, string) {
		routerstore.TakeUndeliveredNotices()
		var out, warn bytes.Buffer
		cmd := routerPullFixtureCommand(t, func(string) ([]work.Item, error) {
			if notice {
				seedUndelivered("late-" + t.Name())
			}
			return items, nil
		}, &out, &warn)
		cmd.SetArgs([]string{"pull", "lane", "--json"})
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}
		return out.String(), warn.String()
	}
	resendHeldFn = func(ns []routerstore.UndeliveredNotice) ([]routerstore.UndeliveredNotice, []string) {
		return nil, []string{"delivered late: to codex \"ship it\" (new item X)"}
	}
	cleanOut, _ := run(false)
	out, warn := run(true)
	if out != cleanOut {
		t.Fatalf("stdout changed:\n%q\n%q", out, cleanOut)
	}
	if !strings.Contains(warn, "delivered late") || strings.Contains(warn, "NOT delivered") {
		t.Fatalf("stderr = %q", warn)
	}
}

// SIRSI_UNDELIVERED_NOTICE=0 also disables the re-send: those callers cannot see its report.
func TestUndeliveredOptOutAlsoDisablesResend(t *testing.T) {
	old := resendHeldFn
	t.Cleanup(func() { resendHeldFn = old })
	called := false
	resendHeldFn = func(ns []routerstore.UndeliveredNotice) ([]routerstore.UndeliveredNotice, []string) {
		called = true
		return ns, nil
	}
	t.Setenv(undeliveredNoticeEnv, "0")
	seedUndelivered("quiet-2")
	cmd := &cobra.Command{Use: "x"}
	cmd.SetErr(&bytes.Buffer{})
	warnUndelivered(cmd)
	if called {
		t.Fatal("opt-out must not re-send")
	}
}
