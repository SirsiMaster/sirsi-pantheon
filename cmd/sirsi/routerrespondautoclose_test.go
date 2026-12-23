package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/completionproof/entryfixture"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

// respond on an item the router auto-closed delivers once and replaces the
// note, and a second respond is refused. An item a person closed still takes a
// reply and keeps its first Result (TestRouterRespondAfterClose). "local" is
// the CLI on the store, "service" the CLI on the router service, "old-service"
// a service that still refuses to replace the note.
func TestRespondAfterAutoClose(t *testing.T) {
	const asker = "bystander"
	for _, mode := range []string{"local", "service", "old-service"} {
		t.Run(mode, func(t *testing.T) {
			f := entryfixture.New(t, entryfixture.Cases()[0])
			reg := filepath.Join(os.Getenv("SIRSI_ROUTER_REPO"), ".agents", "idea-router", "agents.json")
			entry := func(id string) string {
				return `"` + id + `":{"id":"` + id + `","type":"codex","repo":"/owned-fixture","workstream":"fixture","wake":{"mechanism":"none"}}`
			}
			if err := os.WriteFile(reg, []byte(`{"agents":{`+entry(entryfixture.Agent)+`,`+entry(asker)+`}}`), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("SIRSI_AGENT_ID", entryfixture.Agent)

			// A typed request, auto-closed by a message that only mentions it.
			ask := func(title, typ string) string {
				id, _, err := f.Store.SendGuarded(routerstore.SendReq{From: asker, To: entryfixture.Agent, Title: title, Type: typ, Instructions: "please answer"})
				if err != nil {
					t.Fatal(err)
				}
				return id
			}
			// The person-closed one is untyped, so the citation cannot auto-close it.
			id, byPerson := ask("first question", "proposal"), ask("second question", "")
			if _, _, err := f.Store.SendGuarded(routerstore.SendReq{From: entryfixture.Agent, To: asker, Title: "note", Type: "review", Instructions: "see my answer to " + id}); err != nil {
				t.Fatal(err)
			}
			if err := f.Store.CloseItem(byPerson, "closed by hand"); err != nil {
				t.Fatal(err)
			}
			row := func(id string) routerstore.Item {
				it, err := f.Store.Get(id)
				if err != nil {
					t.Fatal(err)
				}
				return it
			}
			note := row(id).Result
			if !routerstore.AutoClosed(note) {
				t.Fatalf("setup: not auto-closed: %q", note)
			}
			count := func() int {
				all, err := f.Store.ListAll(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				return len(all)
			}

			if mode != "local" {
				h, err := routerstore.Handler(f.Store, routerstore.ServerOptions{Token: "fixture-token", RuleOfRa: "off"})
				if err != nil {
					t.Fatal(err)
				}
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if mode == "old-service" && r.URL.Path == "/v1/call/CloseItem" {
						w.WriteHeader(http.StatusConflict)
						_, _ = w.Write([]byte(`{"error":{"name":"ErrAlreadyClosed","message":"routerstore: item already closed"}}`))
						return
					}
					h.ServeHTTP(w, r)
				}))
				t.Cleanup(srv.Close)
				t.Setenv("SIRSI_ROUTER_URL", srv.URL)
				t.Setenv("SIRSI_ROUTER_TOKEN", "fixture-token")
			}
			respond := func(agent, id string) (string, error) {
				t.Setenv("SIRSI_AGENT_ID", agent)
				var err error
				stdout, stderr := captureStdStreams(t, func() {
					err = runRouterCmd(t, routerRespondCmd, "--agent", agent, "--result", "the real answer", id)
				})
				return stdout + stderr, err
			}
			refused := func(what, agent, id string) {
				before, result := count(), row(id).Result
				out, err := respond(agent, id)
				if err == nil || !strings.Contains(err.Error(), "nothing sent") {
					t.Fatalf("%s: want refusal, got %v %q", what, err, out)
				}
				if count() != before || row(id).Result != result {
					t.Fatalf("%s: a refused respond changed the store", what)
				}
			}

			refused("wrong agent", asker, id)

			before := count()
			if out, err := respond(entryfixture.Agent, byPerson); err != nil || count() != before+1 ||
				row(byPerson).Result != "closed by hand" || !strings.Contains(out, "first Result is kept") {
				t.Fatalf("closed by a person: err=%v result=%q %q", err, row(byPerson).Result, out)
			}

			before = count()
			out, err := respond(entryfixture.Agent, id)
			if err != nil || count() != before+1 {
				t.Fatalf("want one delivery: err=%v items %d -> %d %q", err, before, count(), out)
			}
			if mode == "old-service" {
				if !strings.Contains(out, "Do not resend") || strings.Contains(out, "Result recorded") || row(id).Result != note {
					t.Fatalf("old service must be visible: result=%q out=%q", row(id).Result, out)
				}
				return
			}
			got := row(id).Result
			if !strings.HasPrefix(got, "the real answer\n\nBefore this answer: auto-closed: answered by ") || !strings.Contains(out, "Result recorded") {
				t.Fatalf("result=%q out=%q", got, out)
			}
			refused("respond twice", entryfixture.Agent, id)

			// On an open typed item respond own reply cites it and auto-closes it
			// before the close step; the real Result must still be recorded.
			open := ask("third question", "proposal")
			if out, err := respond(entryfixture.Agent, open); err != nil || !strings.HasPrefix(row(open).Result, "the real answer") {
				t.Fatalf("open typed item: err=%v result=%q %q", err, row(open).Result, out)
			}
		})
	}
}
