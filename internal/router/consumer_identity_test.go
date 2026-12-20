//go:build unix

package router

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A worker of lane X runs as X, whoever started it: the parent here is the informer's
// `ra`, with a thread of its own.
func parentIdentity(t *testing.T) {
	t.Helper()
	t.Setenv("SIRSI_AGENT_ID", "ra")
	t.Setenv("SIRSI_THREAD_ID", "thr-parent")
}

func envEntries(env []string, key string) (vals []string) {
	for _, kv := range env {
		if strings.HasPrefix(kv, key+"=") {
			vals = append(vals, strings.TrimPrefix(kv, key+"="))
		}
	}
	return vals
}

func nexusCfg(script string, args ...string) AgentConfig {
	return AgentConfig{ID: "claude-nexus", Type: "worker",
		Consumer: ConsumerConfig{Command: append([]string{script, consumerAgentPlaceholder}, args...)}}
}

// identityScript records "<SIRSI_AGENT_ID>|<SIRSI_THREAD_ID>" per run.
func identityScript(t *testing.T) (script, out string) {
	t.Helper()
	dir := t.TempDir()
	script, out = filepath.Join(dir, "worker.sh"), filepath.Join(dir, "out.log")
	body := "#!/bin/sh\necho \"$SIRSI_AGENT_ID|$SIRSI_THREAD_ID\" >> " + out + "\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return script, out
}

func awaitIdentity(t *testing.T, out string) string {
	t.Helper()
	var got string
	if !waitFor(func() bool {
		b, _ := os.ReadFile(out)
		got = strings.TrimSpace(string(b))
		return got != ""
	}) {
		t.Fatal("worker never ran")
	}
	return got
}

func TestConsumerEnv_OwnAgentIDAndNoInheritedThread(t *testing.T) {
	parentIdentity(t)
	env := consumerBaseEnv(AgentConfig{ID: "claude-nexus"}, "/root")
	if v := envEntries(env, "SIRSI_AGENT_ID"); len(v) != 1 || v[0] != "claude-nexus" {
		t.Fatalf("SIRSI_AGENT_ID = %v, want exactly [claude-nexus]", v)
	}
	if v := envEntries(env, "SIRSI_THREAD_ID"); len(v) != 0 {
		t.Fatalf("inherited SIRSI_THREAD_ID passed on: %v", v)
	}
	for _, k := range []string{"SIRSI_ROUTER_AGENT", "SIRSI_ROUTER_ROOT"} {
		if v := envEntries(env, k); len(v) != 1 {
			t.Fatalf("%s entries = %v, want one", k, v)
		}
	}
}

func TestConsumerEnv_DeclaredAgentIDSurvivesAndNoDuplicates(t *testing.T) {
	parentIdentity(t)
	script, _ := identityScript(t)
	cfg := nexusCfg(script)
	cfg.Env = map[string]string{"SIRSI_AGENT_ID": "declared-id", "SIRSI_THREAD_ID": "thr-declared"}
	rc, why := ResolveConsumer(cfg, t.TempDir())
	if rc == nil {
		t.Fatalf("not resolved: %s", why)
	}
	for k, want := range map[string]string{"SIRSI_AGENT_ID": "declared-id", "SIRSI_THREAD_ID": "thr-declared"} {
		if v := envEntries(rc.Env, k); len(v) != 1 || v[0] != want {
			t.Fatalf("%s = %v, want exactly [%s]", k, v, want)
		}
	}
	// A bound thread replaces whatever was declared, still as a single entry.
	bindConsumerThread(rc, "thr-bound")
	if v := envEntries(rc.Env, "SIRSI_THREAD_ID"); len(v) != 1 || v[0] != "thr-bound" {
		t.Fatalf("after bind SIRSI_THREAD_ID = %v", v)
	}
}

// Informer path: a worker of claude-nexus sees its own agent id and the bound thread.
func TestInformerWorker_OwnAgentIDAndBoundThread(t *testing.T) {
	root := informerEnv(t)
	parentIdentity(t)
	script, out := identityScript(t)
	rc, why := ResolveConsumer(nexusCfg(script, consumerThreadPlaceholder), root)
	if rc == nil {
		t.Fatalf("not resolved: %s", why)
	}
	fakeThread(t, "thr-bound", nil)
	writeItem(t, root, "20261220-000101-a", "owner", "claude-nexus", "open", "open", time.Now().UTC(), time.Time{})
	newInformerLane(root, "claude-nexus", rc).pass(time.Now())
	if got := awaitIdentity(t, out); got != "claude-nexus|thr-bound" {
		t.Fatalf("worker saw %q, want claude-nexus|thr-bound", got)
	}
}

// Informer path, no placeholder and no thread: no SIRSI_THREAD_ID at all, not the parent's.
func TestInformerWorker_NoThreadMeansNoThreadID(t *testing.T) {
	root := informerEnv(t)
	parentIdentity(t)
	script, out := identityScript(t)
	rc, why := ResolveConsumer(nexusCfg(script), root)
	if rc == nil {
		t.Fatalf("not resolved: %s", why)
	}
	fakeThread(t, "", nil)
	writeItem(t, root, "20261220-000102-a", "owner", "claude-nexus", "open", "open", time.Now().UTC(), time.Time{})
	newInformerLane(root, "claude-nexus", rc).pass(time.Now())
	if got := awaitIdentity(t, out); got != "claude-nexus|" {
		t.Fatalf("worker saw %q, want claude-nexus| (no thread id)", got)
	}
}

// Wake-loop path: loadWakeConsumer (the loop's resolve + bind) then the loop's spawn.
func TestWakeLoopWorker_OwnAgentIDAndBoundThread(t *testing.T) {
	parentIdentity(t)
	script, out := identityScript(t)
	cfg := nexusCfg(script, consumerThreadPlaceholder)
	root := wakeTestRoot(t, cfg)
	rc, _, err := loadWakeConsumer(root, cfg.ID, "thr-loop")
	if err != nil || rc == nil {
		t.Fatalf("loadWakeConsumer: %v", err)
	}
	run, err := dispatchConsumer(rc)
	if err != nil {
		t.Fatal(err)
	}
	<-run.done
	if got := awaitIdentity(t, out); got != "claude-nexus|thr-loop" {
		t.Fatalf("worker saw %q, want claude-nexus|thr-loop", got)
	}
}

// Wake-loop path with a parent thread but nothing bound: the parent's thread is not passed on.
func TestWakeLoopWorker_UnboundDropsParentThread(t *testing.T) {
	parentIdentity(t)
	script, out := identityScript(t)
	rc, why := ResolveConsumer(nexusCfg(script), t.TempDir())
	if rc == nil {
		t.Fatalf("not resolved: %s", why)
	}
	run, err := dispatchConsumer(rc)
	if err != nil {
		t.Fatal(err)
	}
	<-run.done
	if got := awaitIdentity(t, out); got != "claude-nexus|" {
		t.Fatalf("worker saw %q, want claude-nexus|", got)
	}
}
