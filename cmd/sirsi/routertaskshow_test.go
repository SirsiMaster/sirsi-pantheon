package main

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

// taskShowFixture: one claimed task with a long subject on lane "codex-home".
func taskShowFixture(t *testing.T) (subject, token string) {
	t.Helper()
	chdirRegistryFixture(t)
	db := filepath.Join(t.TempDir(), "router.db")
	t.Setenv("SIRSI_ROUTER_DB", db)
	s, err := routerstore.OpenPath(db)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	subject = strings.Repeat("long subject ", 30) + "END"
	if err := s.AddTask(routerstore.Task{Agent: "codex-home", TaskID: "one", Subject: subject, Phase: "Build"}); err != nil {
		t.Fatal(err)
	}
	lease, err := s.ClaimTask("codex-home", "one", "worker", "thread", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	return subject, lease.Token
}

func runTaskShow(args ...string) (string, error) {
	cmd := newTaskShowCommand()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return out.String(), err
}

func TestRouterTaskShowPrintsOneFullRecord(t *testing.T) {
	subject, token := taskShowFixture(t)
	text, err := runTaskShow("codex-home", "one")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"id: one\n", "status: in-progress\n", "phase: Build\n", "blocked_by: -\n", "subject: " + subject + "\n"} {
		if !strings.Contains(text, want) {
			t.Errorf("text record lacks %q: %q", want, text)
		}
	}
	raw, err := runTaskShow("codex-home", "one", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var got routerstore.Task
	if err := json.Unmarshal([]byte(raw), &got); err != nil || got.TaskID != "one" || got.Subject != subject {
		t.Fatalf("json record = %q, %v", raw, err)
	}
	if strings.Contains(text+raw, token) {
		t.Fatal("task show printed the lease token")
	}
}

func TestRouterTaskShowUnknownTaskFails(t *testing.T) {
	taskShowFixture(t)
	// An unknown id, and a real id asked under another agent.
	for _, args := range [][]string{{"codex-home", "absent"}, {"codex-parent", "one"}} {
		cmd := newTaskShowCommand()
		cmd.SilenceUsage, cmd.SilenceErrors = true, true
		cmd.SetArgs(args)
		err := cmd.Execute()
		if err == nil || !strings.Contains(err.Error(), "no task") {
			t.Errorf("%v: err = %v, want a no-task error", args, err)
		}
	}
}
