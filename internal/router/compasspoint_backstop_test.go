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
				for _, want := range []string{"acknowledge <id>", "close <id> --ack --result", "task claim {{agent}} --worker {{agent}} --thread {{thread}}", "task yield", "task release", "task complete", "Never close an item just to show progress"} {
					if !strings.Contains(cfg.Consumer.Prompt, want) {
						t.Fatalf("builder prompt omits the verb %q", want)
					}
				}
				// Unacknowledged-first start, works on a CLI without --unacked, no ledger dump.
				for _, want := range []string{"oldest addressed item you have not yet acknowledged", "`router show <id>` prints acked_at", "skip ahead about ten places in the listing", "step back only to find the first one without acked_at", "pull {{agent}} --unacked", "Do not reopen an item you already acknowledged", "Never run `router ledger {{agent}}`"} {
					if !strings.Contains(cfg.Consumer.Prompt, want) {
						t.Fatalf("builder prompt omits the unacknowledged-first rule %q", want)
					}
				}
				// A --print consumer cannot register a thread (ephemeralWorkerSkip); its session
				// is bound to {{thread}} by bindConsumerThread, so the one-shot claim uses it and
				// the dispatcher binding is never given to sirsi-maat-run.
				p := cfg.Consumer.Prompt
				if strings.Contains(p, "Never pass the dispatcher binding as --thread") || !strings.Contains(p, "Never pass the dispatcher binding to sirsi-maat-run") {
					t.Fatal("prompt must carry the narrowed dispatcher-binding rule")
				}
				i, j := strings.Index(p, "BOUNDED UNIT"), strings.Index(p, "Stop before your budget runs low")
				if i < 0 || j < i {
					t.Fatal("bounded section not found")
				}
				bounded := p[i:j]
				if !strings.Contains(bounded, "task claim {{agent}} --worker {{agent}} --thread {{thread}}") || strings.Contains(bounded, "claim-id") {
					t.Fatal("bounded section must use the short `task claim` with the bound thread, never the ledger dump or claim-id")
				}
				if strings.Contains(bounded, "--thread <") || strings.Contains(bounded, "Never run `router ledger {{agent}}`") == false {
					t.Fatal("bounded section names a foreign thread or lost the no-ledger-dump rule")
				}
				if !strings.Contains(bounded, "acknowledge it, leave it open, and move on to the next item") || strings.Contains(bounded, "checking at most five") {
					t.Fatal("bounded section lacks the leave-open rule or keeps the five-item cap")
				}
				if strings.Contains(cfg.Consumer.Prompt, "acknowledge <id>; ledger {{agent}}") {
					t.Fatal("builder prompt still offers the full ledger dump as a step")
				}
				if strings.Contains(cfg.Consumer.Prompt, "router ack ") {
					t.Fatal("builder prompt names the guard-refused legacy `router ack`")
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
			} else if !strings.Contains(joined, "--max-budget-usd\n1") {
				t.Fatal("Claude backstop must retain its bounded invocation budget")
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
			c, reason := ResolveConsumer(cfg, root)
			if c == nil {
				t.Fatalf("backstop cannot resolve: %s", reason)
			}
			if cfg.Type == "codex" && !strings.Contains(strings.Join(c.Argv, "\n"), legacyLaneDomains) {
				t.Fatal("resolved argv must carry the registry-rendered allowlist")
			}
			cfg.Consumer = ConsumerConfig{}
			if c, _ := ResolveConsumer(cfg, t.TempDir()); c != nil {
				t.Fatal("old attended-only declaration must not pass as a consumer")
			}
		})
	}
}
