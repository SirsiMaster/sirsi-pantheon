package main

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/dispatch"
	"github.com/SirsiMaster/sirsi-pantheon/internal/machineid"
	"github.com/SirsiMaster/sirsi-pantheon/internal/router"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

// A linked worktree deliberately resolves the production router at its shared
// main checkout. These tests need real declaration validation, not a dependency
// on whatever registry another working session currently has there. Use a
// non-Git fixture and keep the real discovery/validation paths unchanged.
func submitRegistryFixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, ".agents", "idea-router")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	registry := `{"agents":{
		"mercury":{"id":"mercury","type":"claude","repo":"/fixture","workstream":"fixture","wake":{"mechanism":"none"}},
		"claude-pantheon":{"id":"claude-pantheon","type":"claude","repo":"/fixture","workstream":"fixture","wake":{"mechanism":"none"}},
		"codex-apollo":{"id":"codex-apollo","type":"codex","repo":"/fixture","workstream":"fixture","wake":{"mechanism":"none"}},
		"codex-parent":{"id":"codex-parent","type":"codex","repo":"/fixture","workstream":"fixture","wake":{"mechanism":"none"}}
	}}`
	if err := os.WriteFile(filepath.Join(dir, "agents.json"), []byte(registry), 0o600); err != nil {
		t.Fatal(err)
	}
	return root
}

// A child must discover its fixture from cmd.Dir, never inherit Git routing or
// a different provider's live session identity from the invoking shell.
func submitFixtureEnv() []string {
	env := make([]string, 0, len(os.Environ()))
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(key, "GIT_") || key == "CLAUDE_CODE_SESSION_ID" || key == "CODEX_SESSION_ID" || key == "CODEX_THREAD_ID" {
			continue
		}
		env = append(env, entry)
	}
	return env
}

func TestCanonicalRepo(t *testing.T) {
	cases := []struct {
		name    string
		in      string
		want    string
		wantErr bool
	}{
		{"already canonical", "sirsimaster/sirsi-mercury", "sirsimaster/sirsi-mercury", false},
		{"mixed case folds to canonical", "SirsiMaster/SIRSI-MERCURY", "sirsimaster/sirsi-mercury", false},
		{"missing slash", "sirsi-mercury", "", true},
		{"empty owner", "/sirsi-mercury", "", true},
		{"empty name", "sirsimaster/", "", true},
		{"extra slash", "sirsimaster/sirsi/mercury", "", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := canonicalRepo(c.in)
			if c.wantErr {
				if err == nil {
					t.Fatalf("expected error for %q, got nil", c.in)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != c.want {
				t.Errorf("canonicalRepo(%q) = %q, want %q", c.in, got, c.want)
			}
		})
	}
}

func TestSubmitThreadUsesAuthoritativeStoreEnvelope(t *testing.T) {
	for _, tc := range []struct {
		name    string
		mutate  func(*routerstore.ThreadRecord)
		wantErr bool
	}{
		{"consistent", func(*routerstore.ThreadRecord) {}, false},
		{"closed envelope", func(r *routerstore.ThreadRecord) { r.Status = "closed" }, true},
		{"foreign agent", func(r *routerstore.ThreadRecord) { r.Agent = "other" }, true},
		{"different id", func(r *routerstore.ThreadRecord) { r.ThreadID = "thr-other" }, true},
		{"blank host", func(r *routerstore.ThreadRecord) { r.Host = "" }, true},
		{"foreign host", func(r *routerstore.ThreadRecord) { r.Host = "other-host" }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, err := routerstore.OpenPath(filepath.Join(t.TempDir(), "fixture.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = store.Close() }()
			payload, err := json.Marshal(router.Thread{ThreadID: "thr-a", AgentID: "codex-apollo", Status: router.ThreadStatusActive, Host: "fixture-host", MachineID: "fixture-machine", PID: 42, StartTime: "gen-A"})
			if err != nil {
				t.Fatal(err)
			}
			rec := routerstore.ThreadRecord{ThreadID: "thr-a", Agent: "codex-apollo", Status: "active", Host: "fixture-host", LastSeenAt: "2026-12-16T00:00:00Z", Payload: payload, CreateOnly: true}
			tc.mutate(&rec)
			ok, err := store.UpsertThreadCAS(rec)
			if err != nil || !ok {
				t.Fatalf("fixture insert: ok=%v err=%v", ok, err)
			}
			got, err := store.GetThreadRecord(rec.ThreadID)
			if err != nil {
				t.Fatal(err)
			}
			_, err = decodeSubmitThreadRecord(got)
			if (err != nil) != tc.wantErr {
				t.Fatalf("decode err=%v, wantErr=%v", err, tc.wantErr)
			}
		})
	}
}

func TestCheckSubmitPolicy(t *testing.T) {
	cases := []struct {
		name          string
		repo          string
		requester     string
		wantDeterm    string
		wantWhyHasAny string
	}{
		{"policy match", "sirsimaster/sirsi-mercury", "mercury", "grant", "matches repo policy"},
		{"policy mismatch", "sirsimaster/sirsi-mercury", "claude-pantheon", "refuse", "not in repo policy"},
		{"photon policy match", "sirsimaster/sirsi-photon", "mercury", "grant", "matches repo policy"},
		{"mercury repo policy match", "sirsimaster/sirsi-mercury", "mercury", "grant", "matches repo policy"},
		{"mercury refuses other lanes", "sirsimaster/sirsi-mercury", "claude-pantheon", "refuse", "not in repo policy"},
		{"unlisted repo", "sirsimaster/sirsi-pantheon", "claude-pantheon", "grant", "no policy defined"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, why := checkSubmitPolicy(c.repo, c.requester)
			if got != c.wantDeterm {
				t.Errorf("determination = %q, want %q", got, c.wantDeterm)
			}
			if !strings.Contains(why, c.wantWhyHasAny) {
				t.Errorf("why = %q, want substring %q", why, c.wantWhyHasAny)
			}
		})
	}
}

// caseFoldedRepoCannotBypassPolicy is the end-to-end version of
// codex-pantheon finding 2 (item 20260930-231226): mixed-case input for a
// protected repo must land on the same policy row as the canonical form.
func TestCaseFoldedRepoCannotBypassPolicy(t *testing.T) {
	repo, err := canonicalRepo("sirsiMASTER/SIRSI-mercury")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	determ, _ := checkSubmitPolicy(repo, "claude-pantheon")
	if determ != "refuse" {
		t.Fatalf("case-folded protected repo should still refuse a non-mercury requester, got %q", determ)
	}
}

func TestResolveSubmitRequester(t *testing.T) {
	root := submitRegistryFixture(t)
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(key, "GIT_") {
			t.Setenv(key, "")
		}
	}
	t.Chdir(root)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_SESSION_ID", "")
	t.Setenv("CODEX_THREAD_ID", "")
	// This test deliberately exercises the local test ledger.  Production
	// callers must use the configured router service; make that distinction
	// explicit so the test does not inherit whichever service environment the
	// invoking shell happens to have.
	t.Setenv("SIRSI_ROUTER_URL", "")
	t.Setenv("SIRSI_ROUTER_TOKEN", "")
	t.Setenv("SIRSI_ROUTER_DB", filepath.Join(home, "router.db"))
	t.Setenv("SIRSI_AGENT_ID", "")
	t.Setenv("SIRSI_THREAD_ID", "")

	t.Run("no session id refuses", func(t *testing.T) {
		t.Setenv("CLAUDE_CODE_SESSION_ID", "")
		if _, err := resolveSubmitRequester(); err == nil {
			t.Fatal("expected error with no session id, got nil")
		}
	})

	t.Run("unregistered session refuses", func(t *testing.T) {
		t.Setenv("CLAUDE_CODE_SESSION_ID", "sid-unregistered")
		if _, err := resolveSubmitRequester(); err == nil {
			t.Fatal("expected error for unregistered session, got nil")
		}
	})

	writeMarker := func(t *testing.T, sid, agent string) {
		t.Helper()
		dir := filepath.Join(home, ".claude", "run", "agent-by-session")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, sid), []byte(agent+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("registered session resolves", func(t *testing.T) {
		const sid = "sid-registered"
		t.Setenv("CLAUDE_CODE_SESSION_ID", sid)
		writeMarker(t, sid, "mercury")
		got, err := resolveSubmitRequester()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != "mercury" {
			t.Errorf("requester = %q, want %q", got, "mercury")
		}
	})

	t.Run("registered Codex session resolves without spoofing Claude", func(t *testing.T) {
		const sid = "codex-registered"
		t.Setenv("CLAUDE_CODE_SESSION_ID", "")
		t.Setenv("CODEX_SESSION_ID", sid)
		t.Setenv("CODEX_THREAD_ID", sid)
		writeMarker(t, sid, "codex-apollo")
		got, err := resolveSubmitRequester()
		if err != nil || got != "codex-apollo" {
			t.Fatalf("registered Codex requester = %q, %v", got, err)
		}
	})

	t.Run("unregistered Codex session refuses", func(t *testing.T) {
		t.Setenv("CLAUDE_CODE_SESSION_ID", "")
		t.Setenv("CODEX_THREAD_ID", "codex-unregistered")
		if _, err := resolveSubmitRequester(); err == nil {
			t.Fatal("Codex environment alone must not invent a registered agent")
		}
	})

	t.Run("current Codex thread resolves independently of shared root marker", func(t *testing.T) {
		t.Setenv("CLAUDE_CODE_SESSION_ID", "")
		t.Setenv("CODEX_SESSION_ID", "codex-parent-root")
		t.Setenv("CODEX_THREAD_ID", "codex-current-thread")
		writeMarker(t, "codex-parent-root", "codex-parent")
		writeMarker(t, "codex-current-thread", "codex-apollo")
		got, err := resolveSubmitRequester()
		if err != nil || got != "codex-apollo" {
			t.Fatalf("Codex requester = %q, %v; want current-thread marker codex-apollo", got, err)
		}
	})

	// codex-pantheon finding 3 (item 20260930-231226): a marker naming an
	// agent id that isn't in the declared registry must refuse, not be
	// trusted as an arbitrary self-declared string.
	t.Run("marker naming unregistered agent id refuses", func(t *testing.T) {
		const sid = "sid-forged"
		t.Setenv("CLAUDE_CODE_SESSION_ID", sid)
		writeMarker(t, sid, "totally-not-a-real-agent")
		if _, err := resolveSubmitRequester(); err == nil || !strings.Contains(err.Error(), "not a declared agent") {
			t.Fatalf("undeclared marker must reach declaration refusal, got %v", err)
		}
	})

	t.Run("missing fixture registry refuses a registered marker", func(t *testing.T) {
		const sid = "sid-registry-missing"
		t.Setenv("CLAUDE_CODE_SESSION_ID", sid)
		writeMarker(t, sid, "mercury")
		path := filepath.Join(root, ".agents", "idea-router", "agents.json")
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Error(err)
			}
		})
		if _, err := resolveSubmitRequester(); err == nil || !strings.Contains(err.Error(), "read agents.json") || !strings.Contains(err.Error(), path) {
			t.Fatalf("missing owned registry must fail closed, got %v", err)
		}
	})

	// Wrapper-thread fallback: no provider marker, so identity comes from
	// SIRSI_AGENT_ID + SIRSI_THREAD_ID, admitted only after the registration
	// row and the process ancestry verify. Router rows, parents and start times
	// are injected; no real process is inspected.
	t.Run("wrapper thread fallback", func(t *testing.T) {
		const (
			agent  = "codex-apollo"
			thread = "thr-wrapper"
			anchor = 4242
		)
		self := os.Getpid()
		host, err := os.Hostname()
		if err != nil {
			t.Fatal(err)
		}
		oldMachineProbe := machineid.GetProbe()
		machineid.SetProbe(func() string { return "fixture-machine" })
		t.Cleanup(func() { machineid.SetProbe(oldMachineProbe) })
		// self -> 9000 -> anchor -> 1
		parents := map[int]int{self: 9000, 9000: anchor, anchor: 1}
		row := func(mut func(*router.Thread)) router.Thread {
			r := router.Thread{ThreadID: thread, AgentID: agent, Status: router.ThreadStatusActive, PID: anchor, StartTime: "gen-A", Host: host, MachineID: "fixture-machine"}
			if mut != nil {
				mut(&r)
			}
			return r
		}
		cases := []struct {
			name      string
			envAgent  string
			envThread string
			row       router.Thread
			rowErr    error
			parents   map[int]int
			start     string
			want      string // "" = admitted, else error substring
		}{
			{"valid ancestor anchor admitted", agent, thread, row(nil), nil, parents, "gen-A", ""},
			{"idle thread admitted", agent, thread, row(func(r *router.Thread) { r.Status = router.ThreadStatusIdle }), nil, parents, "gen-A", ""},
			{"wrong agent refused", agent, thread, row(func(r *router.Thread) { r.AgentID = "mercury" }), nil, parents, "gen-A", "not an active registration"},
			{"closed thread refused", agent, thread, row(func(r *router.Thread) { r.Status = router.ThreadStatusClosed }), nil, parents, "gen-A", "not an active registration"},
			{"returned row for another thread refused", agent, thread, row(func(r *router.Thread) { r.ThreadID = "thr-other" }), nil, parents, "gen-A", "not an active registration"},
			{"anchor not an ancestor refused", agent, thread, row(func(r *router.Thread) { r.PID = 777 }), nil, parents, "gen-A", "ancestry"},
			{"start time changed refused", agent, thread, row(nil), nil, parents, "gen-B", "start identity changed"},
			{"row without start time refused", agent, thread, row(func(r *router.Thread) { r.StartTime = "" }), nil, parents, "", "process anchor"},
			{"foreign machine refused", agent, thread, row(func(r *router.Thread) { r.MachineID = "foreign-machine" }), nil, parents, "gen-A", "machine"},
			{"blank machine refused", agent, thread, row(func(r *router.Thread) { r.MachineID = "" }), nil, parents, "gen-A", "machine"},
			{"foreign host refused", agent, thread, row(func(r *router.Thread) { r.Host = "foreign-host" }), nil, parents, "gen-A", "machine"},
			{"blank host refused", agent, thread, row(func(r *router.Thread) { r.Host = "" }), nil, parents, "gen-A", "machine"},
			{"ancestry cycle refused", agent, thread, row(func(r *router.Thread) { r.PID = 777 }), nil, map[int]int{self: 9000, 9000: self}, "gen-A", "ancestry"},
			{"only thread id set refused", "", thread, row(nil), nil, parents, "gen-A", "no wrapper thread"},
			{"only agent id set refused", agent, "", row(nil), nil, parents, "gen-A", "no wrapper thread"},
			{"router error refused", agent, thread, router.Thread{}, errors.New("router unreachable"), parents, "gen-A", "router unreachable"},
			{"undeclared wrapper agent refused", "ghost-agent", thread, row(func(r *router.Thread) { r.AgentID = "ghost-agent" }), nil, parents, "gen-A", "not a declared agent"},
		}
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				t.Setenv("CLAUDE_CODE_SESSION_ID", "")
				t.Setenv("CODEX_SESSION_ID", "")
				t.Setenv("CODEX_THREAD_ID", "")
				t.Setenv("SIRSI_AGENT_ID", c.envAgent)
				t.Setenv("SIRSI_THREAD_ID", c.envThread)

				oldRow := getSubmitThreadRow()
				setSubmitThreadRow(func(_ *dispatch.Facade, id string) (router.Thread, error) {
					if id != c.envThread {
						t.Errorf("looked up %q, want %q", id, c.envThread)
					}
					return c.row, c.rowErr
				})
				oldProbe := getAnchorProbe()
				setAnchorProbe(anchorProbe{
					parent: func(pid int) (int, error) {
						p, ok := c.parents[pid]
						if !ok {
							return 0, errors.New("no such process")
						}
						return p, nil
					},
					start: func(int) string { return c.start },
				})
				t.Cleanup(func() { setSubmitThreadRow(oldRow); setAnchorProbe(oldProbe) })

				got, err := resolveSubmitRequester()
				if c.want == "" {
					if err != nil || got != c.envAgent {
						t.Fatalf("got %q, %v; want admitted %q", got, err, c.envAgent)
					}
					return
				}
				if err == nil || !strings.Contains(err.Error(), c.want) {
					t.Fatalf("got %q, %v; want refusal containing %q", got, err, c.want)
				}
			})
		}

		t.Run("registration closes during ancestry check", func(t *testing.T) {
			t.Setenv("CLAUDE_CODE_SESSION_ID", "")
			t.Setenv("CODEX_SESSION_ID", "")
			t.Setenv("CODEX_THREAD_ID", "")
			t.Setenv("SIRSI_AGENT_ID", agent)
			t.Setenv("SIRSI_THREAD_ID", thread)
			oldRow, oldProbe := getSubmitThreadRow(), getAnchorProbe()
			calls := 0
			setSubmitThreadRow(func(_ *dispatch.Facade, _ string) (router.Thread, error) {
				calls++
				if calls == 1 {
					return row(nil), nil
				}
				return row(func(r *router.Thread) { r.Status = router.ThreadStatusClosed }), nil
			})
			setAnchorProbe(anchorProbe{parent: func(pid int) (int, error) {
				p, ok := parents[pid]
				if !ok {
					return 0, errors.New("no such process")
				}
				return p, nil
			}, start: func(int) string { return "gen-A" }})
			t.Cleanup(func() { setSubmitThreadRow(oldRow); setAnchorProbe(oldProbe) })
			if _, err := resolveSubmitRequester(); err == nil {
				t.Fatal("accepted a registration closed during verification")
			}
		})

		t.Run("machine probe failure refuses", func(t *testing.T) {
			prior := machineid.GetProbe()
			machineid.SetProbe(func() string { return "" })
			t.Cleanup(func() { machineid.SetProbe(prior) })
			if err := verifySubmitMachine(row(nil)); err == nil {
				t.Fatal("accepted an unavailable local machine identity")
			}
		})

		t.Run("environment cloud host does not establish local identity", func(t *testing.T) {
			t.Setenv("SIRSI_ROUTER_CLOUD_HOST", "foreign-host")
			foreign := row(func(r *router.Thread) { r.Host = "foreign-host" })
			if err := verifySubmitMachine(foreign); err == nil {
				t.Fatal("accepted an environment-selected host")
			}
		})

		t.Run("provider marker wins over wrapper env", func(t *testing.T) {
			const sid = "sid-marker-first"
			t.Setenv("CLAUDE_CODE_SESSION_ID", sid)
			t.Setenv("SIRSI_AGENT_ID", agent)
			t.Setenv("SIRSI_THREAD_ID", thread)
			writeMarker(t, sid, "mercury")
			oldRow := getSubmitThreadRow()
			setSubmitThreadRow(func(*dispatch.Facade, string) (router.Thread, error) {
				t.Error("thread row consulted although a provider marker resolved")
				return router.Thread{}, errors.New("unexpected")
			})
			t.Cleanup(func() { setSubmitThreadRow(oldRow) })
			if got, err := resolveSubmitRequester(); err != nil || got != "mercury" {
				t.Fatalf("got %q, %v; want mercury", got, err)
			}
		})
	})
}

// TestSubmitCommandExitCode is codex-pantheon finding 1 (item
// 20260930-231226): the maatJSON branch returned before the refusal
// os.Exit(97), so a denied request encoded as --json exited 0. This drives
// the actual command as a subprocess (os.Exit can't be caught in-process)
// in both text and --json mode, for both a granted and a refused caller.
func TestSubmitCommandExitCode(t *testing.T) {
	if os.Getenv("MAAT_SUBMIT_HELPER") == "1" {
		runSubmitHelper()
		return
	}
	root := submitRegistryFixture(t)

	// Manual MkdirTemp + best-effort cleanup, not t.TempDir(): each subtest
	// below spawns this binary as a real OS subprocess, and on this host that
	// occasionally leaves module-cache-adjacent files transiently locked
	// (Gatekeeper/mds on a freshly-exec'd binary), which turns t.TempDir()'s
	// strict RemoveAll-must-succeed cleanup into a spurious fatal failure
	// unrelated to the assertions below.
	home, err := os.MkdirTemp("", "maat-submit-exit-code-test")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(home) }()
	const sid = "sid-exit-code-test"
	dir := filepath.Join(home, ".claude", "run", "agent-by-session")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name         string
		agent        string
		repo         string
		json         bool
		wantExitCode int
	}{
		{"text grant", "mercury", "sirsimaster/sirsi-mercury", false, 0},
		{"text refuse", "claude-pantheon", "sirsimaster/sirsi-mercury", false, admissionRefusedExit},
		{"json grant", "mercury", "sirsimaster/sirsi-mercury", true, 0},
		{"json refuse", "claude-pantheon", "sirsimaster/sirsi-mercury", true, admissionRefusedExit},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if err := os.WriteFile(filepath.Join(dir, sid), []byte(c.agent+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			args := []string{"-test.run=TestSubmitCommandExitCode", "-test.v"}
			cmd := exec.Command(os.Args[0], args...)
			cmd.Dir = root
			cmd.Env = append(submitFixtureEnv(),
				"MAAT_SUBMIT_HELPER=1",
				"HOME="+home,
				"SIRSI_ROUTER_URL=",
				"SIRSI_ROUTER_TOKEN=",
				"SIRSI_ROUTER_DB="+filepath.Join(home, "router.db"),
				"CLAUDE_CODE_SESSION_ID="+sid,
				"MAAT_SUBMIT_HELPER_REPO="+c.repo,
				"MAAT_SUBMIT_HELPER_JSON="+boolToStr(c.json),
				"SIRSI_MAAT_DECISIONS_PATH="+filepath.Join(home, "decisions.jsonl"),
			)
			out, err := cmd.CombinedOutput()
			exitCode := 0
			if err != nil {
				if exitErr, ok := err.(*exec.ExitError); ok {
					exitCode = exitErr.ExitCode()
				} else {
					t.Fatalf("failed to run helper process: %v, output: %s", err, out)
				}
			}
			if exitCode != c.wantExitCode {
				t.Errorf("exit code = %d, want %d (output: %s)", exitCode, c.wantExitCode, out)
			}
			if c.agent == "claude-pantheon" && !strings.Contains(string(out), "not in repo policy") {
				t.Errorf("declared identity must reach policy refusal, not registry failure: %s", out)
			}
		})
	}
}

// TestSubmitCommandLedgerFailureVisibility is codex-pantheon finding (router
// item 20261001-041706): the identity-refusal branch discarded the ledger-
// append error while the policy branch correctly propagated it, so "every
// grant/refusal is written" was false specifically for unregistered-session
// refusals. A denied operation stays denied either way; what must change is
// that the ledger failure becomes VISIBLE rather than silently coexisting
// with a clean-looking refusal. Reproduces codex's exact technique: point
// SIRSI_MAAT_DECISIONS_PATH at an existing DIRECTORY so the ledger write
// fails with a real I/O error, not a mock.
func TestSubmitCommandLedgerFailureVisibility(t *testing.T) {
	root := submitRegistryFixture(t)
	home, err := os.MkdirTemp("", "maat-submit-ledger-failure-test")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(home) }()
	badLedgerPath := filepath.Join(home, "ledger-is-a-directory")
	if err := os.MkdirAll(badLedgerPath, 0o755); err != nil {
		t.Fatal(err)
	}

	runHelper := func(t *testing.T, env ...string) (exitCode int, out string) {
		t.Helper()
		cmd := exec.Command(os.Args[0], "-test.run=TestSubmitCommandExitCode", "-test.v")
		cmd.Dir = root
		cmd.Env = append(submitFixtureEnv(), env...)
		cmd.Env = append(cmd.Env,
			"MAAT_SUBMIT_HELPER=1",
			"SIRSI_ROUTER_URL=",
			"SIRSI_ROUTER_TOKEN=",
			"SIRSI_ROUTER_DB="+filepath.Join(home, "router.db"),
			"SIRSI_MAAT_DECISIONS_PATH="+badLedgerPath,
		)
		raw, runErr := cmd.CombinedOutput()
		exitCode = 0
		if runErr != nil {
			if exitErr, ok := runErr.(*exec.ExitError); ok {
				exitCode = exitErr.ExitCode()
			} else {
				t.Fatalf("failed to run helper process: %v, output: %s", runErr, raw)
			}
		}
		return exitCode, string(raw)
	}

	t.Run("identity refusal with unwritable ledger stays refused and names the problem", func(t *testing.T) {
		const sid = "sid-unregistered-ledger-fail"
		exitCode, out := runHelper(t,
			"HOME="+home,
			"CLAUDE_CODE_SESSION_ID="+sid, // no marker file written → unregistered
			"MAAT_SUBMIT_HELPER_REPO=sirsimaster/sirsi-mercury",
			"MAAT_SUBMIT_HELPER_JSON=0",
		)
		if exitCode != admissionRefusedExit {
			t.Errorf("exit code = %d, want %d (a denied operation must stay denied even when the ledger write also fails): %s", exitCode, admissionRefusedExit, out)
		}
		if !strings.Contains(out, "ledger") {
			t.Errorf("output does not name the ledger failure: %s", out)
		}
	})

	t.Run("identity refusal with unwritable ledger, JSON mode, names the problem", func(t *testing.T) {
		const sid = "sid-unregistered-ledger-fail-json"
		exitCode, out := runHelper(t,
			"HOME="+home,
			"CLAUDE_CODE_SESSION_ID="+sid,
			"MAAT_SUBMIT_HELPER_REPO=sirsimaster/sirsi-mercury",
			"MAAT_SUBMIT_HELPER_JSON=1",
		)
		if exitCode != admissionRefusedExit {
			t.Errorf("exit code = %d, want %d: %s", exitCode, admissionRefusedExit, out)
		}
		if !strings.Contains(out, "ledger_error") {
			t.Errorf("JSON output does not surface ledger_error: %s", out)
		}
	})

	t.Run("policy grant with unwritable ledger refuses to report success and names the problem", func(t *testing.T) {
		const sid = "sid-mercury-ledger-fail"
		dir := filepath.Join(home, ".claude", "run", "agent-by-session")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, sid), []byte("mercury\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		exitCode, out := runHelper(t,
			"HOME="+home,
			"CLAUDE_CODE_SESSION_ID="+sid,
			"MAAT_SUBMIT_HELPER_REPO=sirsimaster/sirsi-mercury",
			"MAAT_SUBMIT_HELPER_JSON=0",
		)
		if exitCode == 0 {
			t.Errorf("exit code = 0, want nonzero — a ledger append failure must never be reported as a clean grant: %s", out)
		}
		if !strings.Contains(out, "append decision ledger") {
			t.Errorf("output does not name the ledger failure: %s", out)
		}
	})
}

func boolToStr(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

// runSubmitHelper re-executes maatSubmitCmd in a subprocess so the real
// os.Exit(97) path can be observed from outside.
func runSubmitHelper() {
	submitRepo = os.Getenv("MAAT_SUBMIT_HELPER_REPO")
	submitKind = "release"
	submitRef = "v1.0.0"
	maatJSON = os.Getenv("MAAT_SUBMIT_HELPER_JSON") == "1"
	if err := maatSubmitCmd.RunE(maatSubmitCmd, nil); err != nil {
		os.Stderr.WriteString(err.Error() + "\n")
		os.Exit(1)
	}
}
