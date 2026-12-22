package router

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routercfg"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

func TestWakeLaneBindingsInterleaveWithScopedServerSessions(t *testing.T) {
	t.Setenv(routercfg.StoreWakeEnv, "1")
	t.Setenv("SIRSI_AGENT_ID", "unrelated")
	t.Setenv("SIRSI_THREAD_ID", "unrelated-thread")
	t.Setenv("SIRSI_ROUTER_TOKEN", "unrelated-token")
	t.Setenv(routerstore.EnvCloudHost, "")
	t.Setenv(routerstore.EnvUseMachineIDHost, "")

	fixtureAgent := func(id string) AgentConfig {
		return AgentConfig{ID: id, Type: "gemma", Repo: t.TempDir(), Workstream: "pantheon", Wake: WakeConfig{Mechanism: WakeLaunchAgent},
			Consumer: ConsumerConfig{Mode: ConsumerModeCommand, Command: []string{
				"/bin/sh", "-c", `test "$SIRSI_AGENT_ID" = "$1" && test "$SIRSI_THREAD_ID" = "$2" && test "$SIRSI_ROUTER_TOKEN" != unrelated-token`,
				"fixture", consumerAgentPlaceholder, consumerThreadPlaceholder,
			}}}
	}
	root := wakeTestRoot(t, fixtureAgent("loop-a"), fixtureAgent("loop-b"))
	backend, err := routerstore.OpenPath(filepath.Join(t.TempDir(), "router.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()
	handler, err := routerstore.Handler(backend, routerstore.ServerOptions{Token: "fixture-admin-token", RuleOfRa: "enforce"})
	if err != nil {
		t.Fatal(err)
	}
	type observation struct {
		agent, thread string
		err           error
	}
	inboxes := make(chan observation, 2)
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/Inbox") {
			session, err := backend.GetSession(r.Header.Get("X-Sirsi-Session"))
			inboxes <- observation{session.Agent, session.ThreadID, err}
			<-release
		}
		handler.ServeHTTP(w, r)
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()

	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	reg := &ThreadRegistry{Threads: make(map[string]*Thread)}
	bindings := make([]wakeLaneBinding, 0, 2)
	want := map[string]string{"loop-a": "thr-loop-a", "loop-b": "thr-loop-b"}
	for agent, id := range want {
		token, _, err := backend.MintScopedHostToken(host, "test "+agent, []string{agent})
		if err != nil {
			t.Fatal(err)
		}
		store, err := routerstore.NewMemoryOnlyRemoteStoreForCaller(server.URL, token, agent, id, "")
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		thread := Thread{AgentID: agent, ThreadID: id, Host: host, MachineID: MachineID(),
			PID: os.Getpid(), StartTime: PIDStartTimeOf(os.Getpid()), LastSeenAt: time.Now().UTC(),
			Status: ThreadStatusActive, Surface: surfaceWorker, WakeMechanism: WakeLaunchAgent}
		reg.Threads[id] = &thread
		bindings = append(bindings, wakeLaneBinding{root: root, thread: thread, store: store,
			childStoreEnv: []string{"SIRSI_ROUTER_URL=" + server.URL, "SIRSI_ROUTER_TOKEN=" + token}})
	}
	records, err := threadRecords(reg)
	if err != nil {
		t.Fatal(err)
	}
	if err := backend.UpsertThreads(records); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, len(bindings))
	for _, binding := range bindings {
		go func() {
			controllerCtx, stop := context.WithCancel(ctx)
			defer stop()
			controllerCtxWithHook := context.WithValue(controllerCtx, adoptedExitHeartbeatKey{}, func(HeartbeatUpdate) error {
				stop() // One full heartbeat and idle exit per controller.
				return nil
			})
			done <- runWakeController(controllerCtxWithHook, binding, time.Hour)
		}()
	}
	for range bindings {
		select {
		case call := <-inboxes:
			if call.err != nil || want[call.agent] == "" || want[call.agent] != call.thread {
				t.Fatalf("server session = %+v, want registered lane and thread", call)
			}
			delete(want, call.agent)
		case <-ctx.Done():
			t.Fatal("both lanes did not reach the server concurrently")
		}
	}
	close(release)
	for range bindings {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	for _, binding := range bindings {
		reg, err := loadThreadRegistryOneStore(backend, binding.thread.ThreadID)
		if err != nil {
			t.Fatal(err)
		}
		consumer, _, err := binding.loadConsumer()
		if err != nil {
			t.Fatal(err)
		}
		child, err := dispatchConsumer(consumer)
		if err != nil {
			t.Fatal(err)
		}
		select {
		case <-child.done:
			if child.err != nil {
				t.Errorf("child lost its scoped identity for %s: %v", binding.thread.AgentID, child.err)
			}
		case <-ctx.Done():
			t.Fatal("scoped child did not finish")
		}
		thread := reg.Threads[binding.thread.ThreadID]
		if thread == nil || thread.Status != ThreadStatusClosed || thread.Lane == nil {
			t.Fatalf("lane %s did not publish its own heartbeat and close", binding.thread.AgentID)
		}
	}
}
