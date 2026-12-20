package router

import (
	"testing"
	"time"
)

// A Ma'at executor is a worker, not the model CLI named by its agent ID.
// A live supervisor and a live resident may legitimately share that surface.
func TestReapersKeepLiveMaatWorker(t *testing.T) {
	for _, which := range []string{"stray", "dead"} {
		t.Run(which, func(t *testing.T) {
			t.Setenv("SIRSI_ROUTER_STORE_WAKE", "0")
			t.Setenv("SIRSI_ROUTER_URL", "")
			t.Setenv("HOME", t.TempDir())
			const machine = "fixture-machine"
			oldMID := getMachineIDFn()
			setMachineIDFn(func() string { return machine })
			defer setMachineIDFn(oldMID)
			defer perPIDProbe(t, 60000, 60001)()
			setPIDCommandFn(func(pid int) string {
				if pid == 60000 {
					return "/usr/bin/python3 /Users/test/.local/bin/sirsi-maat-run --register-executor"
				}
				return "/usr/local/bin/sirsi router wake-consumer --agent codex-pantheon"
			})
			root := t.TempDir()
			reg := &ThreadRegistry{Threads: map[string]*Thread{
				"worker":  {ThreadID: "worker", AgentID: "codex-pantheon", Surface: "worker", PID: 60000, StartTime: "sig", MachineID: machine, Status: ThreadStatusActive},
				"watcher": {ThreadID: "watcher", AgentID: "codex-pantheon", Surface: "worker", PID: 60001, StartTime: "sig", MachineID: machine, Status: ThreadStatusActive},
			}}
			if err := SaveThreadRegistry(root, reg); err != nil {
				t.Fatal(err)
			}
			var retired []ReapedThread
			var err error
			if which == "stray" {
				retired, err = ReapStrayThreads(root)
			} else {
				retired, err = ReapDeadThreads(root)
			}
			if err != nil || len(retired) != 0 {
				t.Fatalf("live worker retired: retired=%+v err=%v", retired, err)
			}
			out, err := LoadThreadRegistry(root)
			if err != nil {
				t.Fatal(err)
			}
			for _, id := range []string{"worker", "watcher"} {
				if got := out.Threads[id].Status; got != ThreadStatusActive {
					t.Fatalf("%s status=%s; want active", id, got)
				}
			}
		})
	}
}

func TestWorkerLivenessPreservesPIDGenerationAndInteractiveChecks(t *testing.T) {
	oldState, oldStart, oldCommand := getPIDStateFn(), getPIDStartFn(), getPIDCommandFn()
	defer func() { setPIDStateFn(oldState); setPIDStartFn(oldStart); setPIDCommandFn(oldCommand) }()
	cases := []struct {
		name, surface, agent, liveStart, recorded, command string
		state, want                                        PIDState
	}{
		{"codex worker supervisor", "worker", "codex-pantheon", "current", "current", "/usr/bin/python3 /x/sirsi-maat-run", PIDAlive, PIDAlive},
		{"claude worker supervisor", "worker", "claude-pantheon", "current", "current", "/usr/bin/python3 /x/sirsi-maat-run", PIDAlive, PIDAlive},
		{"missing recorded generation", "worker", "codex-pantheon", "current", "", "/usr/bin/python3 /x/sirsi-maat-run", PIDAlive, PIDUnknown},
		{"unreadable live generation", "worker", "codex-pantheon", "", "current", "/usr/bin/python3 /x/sirsi-maat-run", PIDAlive, PIDUnknown},
		{"ambiguous zone offset", "worker", "codex-pantheon", "Mon Jan  2 10:00:00 2006", "Mon Jan  2 11:00:00 2006", "/usr/bin/python3 /x/sirsi-maat-run", PIDAlive, PIDUnknown},
		{"recycled worker PID", "worker", "codex-pantheon", "new", "old", "/usr/bin/python3 /x/sirsi-maat-run", PIDAlive, PIDRecycled},
		{"gone worker PID", "worker", "codex-pantheon", "", "old", "", PIDGone, PIDGone},
		{"defunct worker PID", "worker", "codex-pantheon", "", "old", "", PIDDefunct, PIDDefunct},
		{"interactive mismatch", "codex", "codex-pantheon", "current", "current", "/bin/zsh", PIDAlive, PIDMismatched},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setPIDStateFn(func(int) PIDState { return tc.state })
			setPIDStartFn(func(int) string { return tc.liveStart })
			setPIDCommandFn(func(int) string { return tc.command })
			got := PIDStateOfThread(&Thread{PID: 60000, Surface: tc.surface, AgentID: tc.agent, StartTime: tc.recorded})
			if got != tc.want {
				t.Fatalf("PIDStateOfThread = %q; want %q", got, tc.want)
			}
		})
	}
}

func TestUncertainWorkerCannotSupersedeSuspendedSibling(t *testing.T) {
	for _, tc := range []struct{ name, recorded, live string }{
		{"missing", "", "sig"}, {"unreadable", "sig", ""},
		{"zone ambiguity", "Mon Jan  2 11:00:00 2006", "Mon Jan  2 10:00:00 2006"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("SIRSI_ROUTER_STORE_WAKE", "0")
			t.Setenv("SIRSI_ROUTER_URL", "")
			t.Setenv("HOME", t.TempDir())
			const machine = "fixture-machine"
			oldMID := getMachineIDFn()
			setMachineIDFn(func() string { return machine })
			defer setMachineIDFn(oldMID)
			defer perPIDProbe(t, 60000)()
			setPIDStartFn(func(int) string { return tc.live })
			setPIDCommandFn(func(int) string { return "/usr/bin/python3 /x/sirsi-maat-run" })
			root := t.TempDir()
			reg := &ThreadRegistry{Threads: map[string]*Thread{
				"uncertain": {ThreadID: "uncertain", AgentID: "codex-pantheon", Surface: "worker", PID: 60000, StartTime: tc.recorded, MachineID: machine, Status: ThreadStatusActive},
				"parked":    {ThreadID: "parked", AgentID: "codex-pantheon", Surface: "worker", MachineID: machine, Status: ThreadStatusSuspended},
			}}
			if err := SaveThreadRegistry(root, reg); err != nil {
				t.Fatal(err)
			}
			if retired, err := ReapStrayThreads(root); err != nil || len(retired) != 0 {
				t.Fatalf("uncertain worker used as successor: %+v, %v", retired, err)
			}
			out, err := LoadThreadRegistry(root)
			if err != nil {
				t.Fatal(err)
			}
			if out.Threads["parked"].Status != ThreadStatusSuspended || out.Threads["uncertain"].Status != ThreadStatusActive {
				t.Fatalf("unexpected registry: %+v", out.Threads)
			}
		})
	}
}

func TestWorkerReaperMachineScopeGuard(t *testing.T) {
	for _, tc := range []struct {
		record, local string
		shared, want  bool
	}{
		{"fixture", "fixture", true, true}, {"foreign", "fixture", true, false},
		{"", "fixture", true, false}, {"fixture", "", true, false},
	} {
		if got := threadReapMachineMatches(tc.record, tc.local, tc.shared); got != tc.want {
			t.Fatalf("scope(%q,%q,%v) = %v, want %v", tc.record, tc.local, tc.shared, got, tc.want)
		}
	}
}

func TestWorkerReapersRespectDeathAndForeignHost(t *testing.T) {
	for _, which := range []string{"stray", "dead"} {
		for _, state := range []PIDState{PIDDefunct, PIDRecycled} {
			for _, foreign := range []bool{false, true} {
				name := which + "/" + string(state)
				if foreign {
					name += "/foreign"
				} else {
					name += "/local"
				}
				t.Run(name, func(t *testing.T) {
					t.Setenv("SIRSI_ROUTER_STORE_WAKE", "0")
					t.Setenv("SIRSI_ROUTER_URL", "")
					t.Setenv("HOME", t.TempDir())
					const machine = "fixture-machine"
					oldMID := getMachineIDFn()
					setMachineIDFn(func() string { return machine })
					defer setMachineIDFn(oldMID)
					defer perPIDProbe(t, 60000, 60001)()
					setPIDStateFn(func(pid int) PIDState {
						if pid == 60000 && state == PIDDefunct {
							return PIDDefunct
						}
						return PIDAlive
					})
					setPIDStartFn(func(pid int) string {
						if pid == 60000 && state == PIDRecycled {
							return "new"
						}
						return "sig"
					})
					setPIDCommandFn(func(int) string { return "/usr/bin/python3 /x/sirsi-maat-run" })
					root := t.TempDir()
					workerMachine := machine
					if foreign {
						workerMachine = "other-machine"
					}
					reg := &ThreadRegistry{Threads: map[string]*Thread{
						"worker":  {ThreadID: "worker", AgentID: "codex-pantheon", Surface: "worker", PID: 60000, StartTime: "sig", MachineID: workerMachine, Status: ThreadStatusActive},
						"watcher": {ThreadID: "watcher", AgentID: "codex-pantheon", Surface: "worker", PID: 60001, StartTime: "sig", MachineID: machine, Status: ThreadStatusActive},
					}}
					if err := SaveThreadRegistry(root, reg); err != nil {
						t.Fatal(err)
					}
					var retired []ReapedThread
					var err error
					if which == "stray" {
						retired, err = ReapStrayThreads(root)
					} else {
						retired, err = ReapDeadThreads(root)
					}
					if err != nil {
						t.Fatal(err)
					}
					out, err := LoadThreadRegistry(root)
					if err != nil {
						t.Fatal(err)
					}
					if foreign {
						if len(retired) != 0 || out.Threads["worker"].Status != ThreadStatusActive {
							t.Fatalf("foreign worker changed: %+v", retired)
						}
					} else if len(retired) != 1 || retired[0].ThreadID != "worker" || retired[0].State != state {
						t.Fatalf("expected %s worker retired; got %+v", state, retired)
					}
					if out.Threads["watcher"].Status != ThreadStatusActive {
						t.Fatal("live watcher changed")
					}
				})
			}
		}
	}
}

// Stale is a process/liveness signal, not proof of a worker's progress.
func TestWorkerLivenessStaleReporting(t *testing.T) {
	defer perPIDProbe(t, 60000)()
	setPIDCommandFn(func(int) string { return "/usr/bin/python3 /x/sirsi-maat-run" })
	oldPID := pidStateOfThreadFn
	pidStateOfThreadFn = PIDStateOfThread
	defer func() { pidStateOfThreadFn = oldPID; setWatcherAliveFn(nil); setWatcherAliveByAgentFn(nil) }()
	setWatcherAliveFn(func(string) bool { return false })
	setWatcherAliveByAgentFn(func(string) bool { return false })
	now := time.Now().UTC()
	worker := &Thread{ThreadID: "worker", AgentID: "codex-pantheon", Surface: "worker", PID: 60000, StartTime: "sig", Status: ThreadStatusActive, LastSeenAt: now.Add(-time.Hour)}
	if EffectiveStaleForNewest(worker, now, 5*time.Minute, false) {
		t.Fatal("matching live worker incorrectly stale")
	}
	worker.StartTime = ""
	if !EffectiveStaleForNewest(worker, now, 5*time.Minute, false) {
		t.Fatal("unknown worker generation incorrectly cleared stale")
	}
	worker.LastSeenAt = now
	if EffectiveStaleForNewest(worker, now, 5*time.Minute, false) {
		t.Fatal("fresh heartbeat incorrectly stale")
	}
}
