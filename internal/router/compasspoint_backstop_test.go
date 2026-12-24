package router

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestCompassPointBackstopsDeclareWorkingOwnQueueConsumers(t *testing.T) {
	b, err := os.ReadFile("../../.agents/idea-router/agents.json")
	if err != nil {
		t.Fatal(err)
	}
	var reg Registry
	if err := json.Unmarshal(b, &reg); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"claude-m5-compasspoint", "codex-compasspoint-contract"} {
		t.Run(id, func(t *testing.T) {
			cfg := reg.Agents[id]
			if cfg.ID != id || cfg.Wake.Mechanism != WakeLaunchAgent {
				t.Fatalf("missing durable wake contract: %+v", cfg.Wake)
			}
			if !strings.HasSuffix(cfg.Repo, "/Development/compasspoint") || cfg.Cwd != cfg.Repo {
				t.Fatalf("backstop must use the current verified project, not an ancestor/retired checkout: %s %s", cfg.Cwd, cfg.Repo)
			}
			joined := strings.Join(cfg.Consumer.Command, "\n")
			if !strings.Contains(joined, "SIRSI_AGENT_ID="+id) || !strings.Contains(joined, "spool:///private/var/sirsipantheon/relay") {
				t.Fatal("consumer must bind its own identity and canonical physical relay")
			}
			if strings.Contains(joined, "--dangerously") || strings.Contains(joined, "SIRSI_ROUTER_TOKEN=") {
				t.Fatal("no permission bypass or bearer credential in consumer argv")
			}
			if !strings.Contains(cfg.Consumer.Prompt, "{{thread}}") || !strings.Contains(cfg.Consumer.Prompt, "sirsi router pull {{agent}}") {
				t.Fatal("missing correlated own-thread/queue protocol")
			}
			if id == "claude-m5-compasspoint" {
				// The Ma'at guard refuses legacy `router ack`; the worker must be told the allowed verbs.
				for _, want := range []string{"acknowledge <id>", "close <id> --ack --result", "task yield", "task release", "task complete", "Never close an item just to show progress"} {
					if !strings.Contains(cfg.Consumer.Prompt, want) {
						t.Fatalf("builder prompt omits the verb %q", want)
					}
				}
				// The owner-directed builder reads exact task bodies and claims the selected task;
				// coordination no longer consumes the entire implementation invocation.
				for _, want := range []string{"OWNER-DIRECTED IMPLEMENTATION MODE", "Read project Thoth/canon first", "Use one standalone installed CLI command per control call", "task show {{agent}} <exact-task-id>", "task claim-id {{agent}} <exact-task-id> --worker {{agent}} --thread {{thread}}", "--timeout 7200", "Never pass the dispatcher binding to sirsi-maat-run", "Never run `router ledger {{agent}}`", "Contract independently decides per-ID acceptance"} {
					if !strings.Contains(cfg.Consumer.Prompt, want) {
						t.Fatalf("implementation contract missing %q", want)
					}
				}
				for _, stale := range []string{"do at most three durable steps", "inspect your own task ledger only through a task id", "--timeout 300"} {
					if strings.Contains(cfg.Consumer.Prompt, stale) {
						t.Fatalf("stale housekeeping constraint %q", stale)
					}
				}
			}
			if cfg.Type == "codex" {
				for _, arg := range cfg.Consumer.Command {
					if strings.Contains(arg, "permissions.") && strings.IndexByte(arg, 92) >= 0 {
						t.Fatal("literal shell escaping breaks TOML argv parsing")
					}
				}
				if !strings.Contains(joined, "permissions.sirsi-router.network.enabled=true") || !strings.Contains(joined, "features.network_proxy.enabled=true") || !strings.Contains(joined, "permissions.sirsi-router.network.allow_local_binding=false") {
					t.Fatal("Codex backstop must use the closed enrolled-host proxy, never unrestricted networking")
				}
			} else {
				wantBudget := "1"
				if id == "claude-m5-compasspoint" {
					wantBudget = "10"
				} // owner-directed implementation, not global backstop relaxation
				if !strings.Contains(joined, "--max-budget-usd\n"+wantBudget) {
					t.Fatal("Claude consumer lost its exact finite per-lane budget")
				}
			}
			// Resolve without starting a model, using a real isolated cwd.
			// The router root carries the checked-in machine registry its allowlist renders from.
			cfg.Cwd = t.TempDir()
			root := t.TempDir()
			mb, err := os.ReadFile("../../.agents/idea-router/machines.json")
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(root+"/machines.json", mb, 0o600); err != nil {
				t.Fatal(err)
			}
			ms, err := parseMachines(mb)
			if err != nil {
				t.Fatal(err)
			}
			usePeerFixture(t, ms)
			fillPrivateAddresses(ms)
			domains, err := machineTailnetDomains(ms)
			if err != nil {
				t.Fatal(err)
			}
			c, reason := ResolveConsumer(cfg, root)
			if c == nil {
				t.Fatalf("backstop cannot resolve: %s", reason)
			}
			if cfg.Type == "codex" && !strings.Contains(strings.Join(c.Argv, "\n"), domains) {
				t.Fatal("resolved argv must carry the registry-rendered allowlist")
			}
			cfg.Consumer = ConsumerConfig{}
			if c, _ := ResolveConsumer(cfg, t.TempDir()); c != nil {
				t.Fatal("old attended-only declaration must not pass as a consumer")
			}
		})
	}
}

// Exercise the actual resolver, not only prompt wording. No model is spawned.
func TestCompassPointImplementationConsumerResolution(t *testing.T) {
	b, err := os.ReadFile("../../.agents/idea-router/agents.json")
	if err != nil {
		t.Fatal(err)
	}
	var reg Registry
	if err = json.Unmarshal(b, &reg); err != nil {
		t.Fatal(err)
	}
	cfg := reg.Agents["claude-m5-compasspoint"]
	cfg.Cwd = t.TempDir()
	root := t.TempDir()
	c, reason := ResolveConsumer(cfg, root)
	if c == nil {
		t.Fatal(reason)
	}
	budgetCount := 0
	for i, arg := range c.Argv {
		if arg == "--max-budget-usd" {
			budgetCount++
			if i+1 >= len(c.Argv) || c.Argv[i+1] != "10" {
				t.Fatal("resolved builder budget must be finite10")
			}
		}
		if strings.Contains(arg, "--dangerously") || strings.HasPrefix(arg, "SIRSI_ROUTER_TOKEN=") {
			t.Fatal("unsafe resolved argv")
		}
	}
	if budgetCount != 1 || c.Resident || c.Cwd != cfg.Cwd {
		t.Fatal("changed normal single-consumer contract")
	}
	if c.Argv[0] != "env" || c.Argv[len(c.Argv)-1] == "" || strings.Contains(c.Argv[len(c.Argv)-1], "{{agent}}") {
		t.Fatal("resolution did not bind implementation lane")
	}
	if !strings.Contains(c.Argv[len(c.Argv)-1], "task show claude-m5-compasspoint <exact-task-id>") {
		t.Fatal("actual resolved own-task read missing")
	}
	if !strings.Contains(c.Argv[len(c.Argv)-1], "task resume-claim claude-m5-compasspoint <exact-task-id>") {
		t.Fatal("exhausted-task recovery step missing")
	}
	if !strings.Contains(c.Argv[len(c.Argv)-1], "--thread {{thread}}") {
		t.Fatal("resolver must retain dispatcher placeholder for existing bindConsumerThread")
	}
	bindConsumerThread(c, "thr-test-synthetic-controller")
	if strings.Contains(strings.Join(c.Argv, "\n"), "{{thread}}") || !strings.Contains(c.Argv[len(c.Argv)-1], "--thread thr-test-synthetic-controller") {
		t.Fatal("dispatcher did not bind the exact supported task-call controller")
	}
	bound := false
	for _, value := range c.Env {
		if value == "SIRSI_THREAD_ID=thr-test-synthetic-controller" {
			bound = true
		}
	}
	if !bound {
		t.Fatal("router session binding missing from resolved environment")
	}
	cfg.Consumer.Interactive = true
	if v, _ := ResolveConsumer(cfg, root); v != nil {
		t.Fatal("implementation budget must not permit an interactive duplicate")
	}
	cfg.Consumer.Interactive = false
	cfg.Consumer.Command = nil
	if v, _ := ResolveConsumer(cfg, root); v != nil {
		t.Fatal("missing consumer command still must fail closed")
	}
}
