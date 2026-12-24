package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routercfg"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

func TestRouterTaskRenewInboxNotice(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".agents", "idea-router"), 0o755); err != nil {
		t.Fatal(err)
	}
	registry := `{"agents":{"worker-a":{"id":"worker-a","type":"claude","repo":"r","workstream":"w","wake":{"mechanism":"none"}},"sender-b":{"id":"sender-b","type":"claude","repo":"r","workstream":"w","wake":{"mechanism":"none"}}}}`
	if err := os.WriteFile(filepath.Join(root, ".agents", "idea-router", "agents.json"), []byte(registry), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	db := filepath.Join(t.TempDir(), "router.db")
	t.Setenv("SIRSI_ROUTER_DB", db)
	t.Setenv(routercfg.StoreWakeEnv, "1") // the store is the inbox, whatever this host is

	// "ghost" is not declared, so reading its inbox fails while its lease renews.
	tokens := map[string]string{}
	s, err := routerstore.OpenPath(db)
	if err != nil {
		t.Fatal(err)
	}
	for _, agent := range []string{"worker-a", "ghost"} {
		if err := s.AddTask(routerstore.Task{Agent: agent, TaskID: "job", Subject: "job"}); err != nil {
			t.Fatal(err)
		}
		lease, err := s.ClaimTask(agent, "job", "worker", "thread", time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		tokens[agent] = lease.Token
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	oldToken, oldTTL, oldJSON := taskLeaseToken, taskLeaseTTL, JsonOutput
	t.Cleanup(func() {
		taskLeaseToken, taskLeaseTTL, JsonOutput = oldToken, oldTTL, oldJSON
		routerTaskRenewCmd.SetOut(nil)
	})
	renew := func(agent string) string {
		t.Helper()
		var out bytes.Buffer
		routerTaskRenewCmd.SetOut(&out)
		taskLeaseToken, taskLeaseTTL = tokens[agent], time.Minute
		if err := routerTaskRenewCmd.RunE(routerTaskRenewCmd, []string{agent, "job"}); err != nil {
			t.Fatalf("renew %s: %v", agent, err)
		}
		if strings.Contains(out.String(), tokens[agent]) {
			t.Fatal("notice printed the lease token")
		}
		return out.String()
	}

	JsonOutput = false
	if got := renew("worker-a"); got != "" {
		t.Fatalf("empty inbox printed %q", got)
	}
	f, err := openTaskFacade()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Inbox("ghost"); err == nil {
		t.Fatal("fixture: the ghost inbox read must fail")
	}
	_ = f.Close()
	if got := renew("ghost"); got != "" {
		t.Fatalf("unreadable inbox printed %q", got)
	}

	f, err = openTaskFacade()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Send("sender-b", "worker-a", "the answer you wait for", "", "body"); err != nil {
		t.Fatal(err)
	}
	items, err := f.Inbox("worker-a")
	if err != nil || len(items) != 1 {
		t.Fatalf("fixture inbox = %v, %v", items, err)
	}
	id := items[0].ID
	_ = f.Close()
	want := "Inbox: 1 open. Newest: " + id + " from sender-b: the answer you wait for. Read it now: sirsi router pull worker-a\n"
	if got := renew("worker-a"); got != want {
		t.Fatalf("notice = %q, want %q", got, want)
	}

	JsonOutput = true
	var got struct {
		Inbox struct {
			Open   int
			Newest struct{ ID, From, Title string }
		}
	}
	if err := json.Unmarshal([]byte(renew("worker-a")), &got); err != nil {
		t.Fatal(err)
	}
	if got.Inbox.Open != 1 || got.Inbox.Newest.ID != id || got.Inbox.Newest.From != "sender-b" {
		t.Fatalf("json notice = %+v", got)
	}
}
