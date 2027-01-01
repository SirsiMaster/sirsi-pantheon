package main

import (
	"bytes"
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/SirsiMaster/sirsi-pantheon/internal/completionproof/entryfixture"
	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

// A claimed item is refused to a second opener and leaves the inbox, and the
// holder renews and finishes it with its token from separate commands.
// Failure messages never print the token or the claim output.
func TestRouterClaimStopsSecondOpener(t *testing.T) {
	const asker = "bystander"
	for _, mode := range []string{"local", "service"} {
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
			id, _, err := f.Store.SendGuarded(routerstore.SendReq{From: asker, To: entryfixture.Agent, Title: "question", Type: "proposal", Instructions: "please answer"})
			if err != nil {
				t.Fatal(err)
			}
			// A file mirror of the open item: a refused close or respond must leave it alone.
			mirror, err := f.Store.ExportItem(filepath.Join(os.Getenv("SIRSI_ROUTER_REPO"), ".agents", "idea-router", "items"), id)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "service" {
				h, err := routerstore.Handler(f.Store, routerstore.ServerOptions{Token: "fixture-token", RuleOfRa: "off"})
				if err != nil {
					t.Fatal(err)
				}
				srv := httptest.NewServer(h)
				t.Cleanup(srv.Close)
				t.Setenv("SIRSI_ROUTER_URL", srv.URL)
				t.Setenv("SIRSI_ROUTER_TOKEN", "fixture-token")
			}

			var out bytes.Buffer
			routerClaimCmd.SetOut(&out)
			t.Cleanup(func() { routerClaimCmd.SetOut(nil) })
			if err := runRouterCmd(t, routerClaimCmd, id); err != nil {
				t.Fatalf("claim: %v", err)
			}
			m := regexp.MustCompile(`lease: (\S+)`).FindStringSubmatch(out.String())
			if m == nil {
				t.Fatal("claim printed no lease")
			}
			token := m[1]
			if err := runRouterCmd(t, routerClaimCmd, id); err == nil {
				t.Fatal("a second claim of a leased item succeeded")
			}
			open, err := f.Store.Inbox(entryfixture.Agent)
			if err != nil {
				t.Fatal(err)
			}
			for _, it := range open {
				if it.ID == id {
					t.Fatal("a leased item is still handed out")
				}
			}
			if err := runRouterCmd(t, routerClaimCmd, "--renew", token, id); err != nil {
				t.Fatalf("renew: %v", err)
			}
			// Without --lease both verbs refuse up front: nothing written, nothing sent.
			before, err := os.ReadFile(mirror)
			if err != nil {
				t.Fatal(err)
			}
			count := func() int {
				all, err := f.Store.ListAll(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				return len(all)
			}
			items := count()
			unleased := func(what string, cmd *cobra.Command, args ...string) {
				var err error
				captureStdStreams(t, func() { err = runRouterCmd(t, cmd, args...) })
				if err == nil || !strings.Contains(err.Error(), "--lease") {
					t.Errorf("%s without a lease: want a refusal naming --lease, got %v", what, err)
				}
				if after, rerr := os.ReadFile(mirror); rerr != nil || !bytes.Equal(before, after) {
					t.Errorf("%s without a lease wrote the file mirror: %v", what, rerr)
				}
				if n := count(); n != items {
					t.Errorf("%s without a lease sent something: %d items, had %d", what, n, items)
				}
				if it, gerr := f.Store.Get(id); gerr != nil || it.Status != routerstore.StatusClaimed {
					t.Errorf("%s without a lease changed the item: %q %v", what, it.Status, gerr)
				}
			}
			unleased("close", routerCloseCmd, "--ack", "--result", "done", id)
			if err := os.WriteFile(mirror, before, 0o644); err != nil {
				t.Fatal(err)
			}
			unleased("respond", routerRespondCmd, "--result", "answer", id)

			var respondErr error
			captureStdStreams(t, func() {
				respondErr = runRouterCmd(t, routerRespondCmd, "--lease", "stale", "--result", "answer", id)
			})
			if respondErr == nil {
				t.Fatal("respond with a wrong lease succeeded")
			}
			captureStdStreams(t, func() {
				respondErr = runRouterCmd(t, routerRespondCmd, "--lease", token, "--result", "the answer", id)
			})
			if respondErr != nil {
				t.Fatalf("respond: %v", respondErr)
			}
			if it, err := f.Store.Get(id); err != nil || it.Status != routerstore.StatusCompleted || it.Result != "the answer" {
				t.Fatalf("after respond: %q %q %v", it.Status, it.Result, err)
			}

			// close takes the same token.
			second, _, err := f.Store.SendGuarded(routerstore.SendReq{From: asker, To: entryfixture.Agent, Title: "note", Instructions: "for information"})
			if err != nil {
				t.Fatal(err)
			}
			out.Reset()
			if err := runRouterCmd(t, routerClaimCmd, "--renew", "", second); err != nil {
				t.Fatalf("second claim: %v", err)
			}
			m = regexp.MustCompile(`lease: (\S+)`).FindStringSubmatch(out.String())
			if m == nil {
				t.Fatal("claim printed no lease")
			}
			captureStdStreams(t, func() {
				respondErr = runRouterCmd(t, routerCloseCmd, "--lease", m[1], "--ack", "--result", "noted", second)
			})
			if respondErr != nil {
				t.Fatalf("close: %v", respondErr)
			}
			if it, err := f.Store.Get(second); err != nil || it.Status != routerstore.StatusCompleted {
				t.Fatalf("after close: %q %v", it.Status, err)
			}
		})
	}
}
