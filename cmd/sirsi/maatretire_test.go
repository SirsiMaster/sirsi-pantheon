package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/maat"
	"github.com/SirsiMaster/sirsi-pantheon/internal/router"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
	"github.com/SirsiMaster/sirsi-pantheon/internal/setup"
)

func TestRetireAuthorizationIsTheListedOwnerOnly(t *testing.T) {
	const label = "com.example.probe"
	for _, kind := range []string{"owner", "not_listed", "listed_by_another", "maintained", "unpinned", "foreign_runtime"} {
		t.Run(kind, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Chdir(home)
			t.Setenv("SIRSI_AGENT_ID", "owner")
			t.Setenv("SIRSI_THREAD_ID", "owned-thread")
			t.Setenv("SIRSI_ROUTER_AGENT", "")
			owner := router.AgentConfig{ID: "owner", RetireServices: []string{label}}
			other := router.AgentConfig{ID: "other"}
			switch kind {
			case "not_listed":
				owner.RetireServices = nil
			case "listed_by_another":
				owner.RetireServices, other.RetireServices = nil, []string{label}
			case "maintained":
				other.LifecycleServices = []string{label}
			}
			root := filepath.Join(home, ".agents", "idea-router")
			if err := os.MkdirAll(root, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := router.SaveRegistry(root, &router.Registry{Agents: map[string]router.AgentConfig{"owner": owner, "other": other}}); err != nil {
				t.Fatal(err)
			}
			thread := router.Thread{ThreadID: "owned-thread", AgentID: "owner", Status: router.ThreadStatusActive, MachineID: router.MachineID(), PID: os.Getpid(), StartTime: router.PIDStartTimeOf(os.Getpid())}
			if kind == "foreign_runtime" {
				thread.StartTime = "not-current"
			}
			payload, err := json.Marshal(thread)
			if err != nil {
				t.Fatal(err)
			}
			got, err := authorizeRetireWith(context.Background(), label,
				func(string) bool { return kind != "unpinned" },
				func(_ context.Context, _, actor, tid string) (routerstore.ThreadRecord, error) {
					return routerstore.ThreadRecord{ThreadID: tid, Agent: actor, Status: "active", Payload: payload}, nil
				})
			if (err == nil) != (kind == "owner") || (kind == "owner" && got != "owner") {
				t.Fatalf("%q: %v", got, err)
			}
		})
	}
}

// The reviewed registry may never list a fabric, CI or maintained service.
func TestRegistryListsNoUnretirableService(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", ".agents", "idea-router", "agents.json"))
	if err != nil {
		t.Fatal(err)
	}
	var reg router.Registry
	if err := json.Unmarshal(data, &reg); err != nil {
		t.Fatal(err)
	}
	if len(reg.Agents) == 0 {
		t.Fatal("registry not read")
	}
	for actor, cfg := range reg.Agents {
		for _, label := range cfg.RetireServices {
			if err := retireGrant(&reg, actor, label); err != nil {
				t.Errorf("%s: %v", actor, err)
			}
		}
	}
}

func TestRetireCommandPreviewsByDefaultAndRecordsWhatItDid(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var calls []string
	var records []maat.DiagnosticRepair
	authorized := 0
	cmd := func(args ...string) error {
		c := newRetireServiceCmd(
			func(context.Context, string) (string, error) { authorized++; return "owner", nil },
			func(string) (setup.ServiceRetirer, error) {
				return setup.ServiceRetirer{LaunchAgents: root, Evidence: filepath.Join(root, "kept"), UID: 501,
					Launchctl: func(a ...string) ([]byte, error) {
						calls = append(calls, a[0])
						return nil, exec.Command("/bin/sh", "-c", "exit 113").Run() // job not loaded
					}}, nil
			},
			func(r maat.DiagnosticRepair) error { records = append(records, r); return nil })
		c.SetArgs(args)
		c.SilenceUsage, c.SilenceErrors = true, true
		return c.Execute()
	}
	for _, bad := range [][]string{{}, {"a", "b"}, {"*"}, {"com.example.probe", "--confirm"}, {"com.example.probe", "--binding", "x"}, {"ai.sirsi.router.relay"}} {
		if cmd(bad...) == nil {
			t.Errorf("%v accepted", bad)
		}
	}
	if authorized != 0 || len(calls) != 0 || len(records) != 0 {
		t.Fatalf("refused input reached the machine: %d %v", authorized, calls)
	}
	// No plist and no record: nothing to report, nothing to record.
	if cmd("com.example.probe") == nil || len(records) != 0 || slices.Contains(calls, "bootout") {
		t.Fatalf("preview acted: %v", calls)
	}
}
