package routerstore

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A pr receipt also counts on the one release line set for its repo.
func TestReceiptReleaseLine(t *testing.T) {
	var lineStatus int
	var seen []string
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.EscapedPath()
		seen = append(seen, path)
		body := map[string]string{
			"/repos/acme/widget":                             `{"default_branch":"main"}`,
			"/repos/acme/widget/pulls/1":                     `{"merged":true,"merge_commit_sha":"m1"}`,
			"/repos/acme/widget/pulls/2":                     `{"merged":true,"merge_commit_sha":"m2"}`,
			"/repos/acme/widget/pulls/3":                     `{"merged":true,"merge_commit_sha":"m3"}`,
			"/repos/acme/widget/pulls/4":                     `{"merged":false}`,
			"/repos/acme/widget/compare/main...m1":           `{"status":"behind"}`,
			"/repos/acme/widget/compare/main...m2":           `{"status":"diverged"}`,
			"/repos/acme/widget/compare/main...m3":           `{"status":"diverged"}`,
			"/repos/acme/widget/compare/release%2Fblue...m2": `{"status":"identical"}`,
			"/repos/acme/widget/compare/release%2Fblue...m3": `{"status":"ahead"}`,
		}[path]
		switch {
		case strings.Contains(path, "compare/release") && lineStatus != 0:
			w.WriteHeader(lineStatus)
		case body == "":
			http.NotFound(w, r)
		default:
			_, _ = w.Write([]byte(body))
		}
	}))
	defer gh.Close()
	const set = "acme/widget=release/blue"
	for _, tc := range []struct {
		name, lines, pr string
		lineStatus      int
		want            error
		notFound        bool
		says            []string
	}{
		{name: "on default", lines: set, pr: "1"},
		{name: "only on the line", lines: set, pr: "2"},
		{name: "repo name case", lines: "AcMe/WIDGET=release/blue", pr: "2"},
		{name: "good entry beside a bad one", lines: "nonsense, " + set, pr: "2"},
		{name: "on neither", lines: set, pr: "3", want: ErrReceiptInvalid, says: []string{"widget/main", "release line release/blue"}},
		{name: "no line for the repo", lines: "acme/gadget=release/blue", pr: "2", want: ErrReceiptInvalid},
		{name: "not merged", lines: set, pr: "4", want: ErrReceiptInvalid, says: []string{"not merged"}},
		{name: "line branch missing", lines: set, pr: "2", lineStatus: 404, want: ErrReceiptInvalid, notFound: true,
			says: []string{"widget/main", `"release/blue"`, "SIRSI_ROUTER_RELEASE_LINES"}},
		{name: "5xx on the line", lines: set, pr: "2", lineStatus: 502, want: ErrReceiptUnverifiable},
		{name: "branch case is exact", lines: "acme/widget=Release/blue", pr: "2", want: ErrReceiptInvalid, notFound: true},
		{name: "malformed: no branch", lines: "acme/widget=", pr: "2", want: ErrReceiptInvalid},
		{name: "malformed: dots", lines: "acme/widget=main...release/blue", pr: "2", want: ErrReceiptInvalid},
		{name: "malformed: two equals", lines: set + "=x", pr: "2", want: ErrReceiptInvalid},
		{name: "two branches for one repo", lines: set + ",acme/Widget=other", pr: "2", want: ErrReceiptInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("SIRSI_ROUTER_RELEASE_LINES", tc.lines)
			lineStatus, seen = tc.lineStatus, nil
			g := newGitHubVerifier("tok") // the constructor the service uses
			g.base = gh.URL
			err := g.Verify(context.Background(), "pr", "acme/widget#"+tc.pr)
			if (tc.want == nil) != (err == nil) || (tc.want != nil && !errors.Is(err, tc.want)) {
				t.Fatalf("err = %v, want %v (asked %v)", err, tc.want, seen)
			}
			if errors.Is(err, errReceiptNotFound) != tc.notFound {
				t.Errorf("notFound = %v, want %v: %v", !tc.notFound, tc.notFound, err)
			}
			for _, s := range tc.says {
				if !strings.Contains(err.Error(), s) {
					t.Errorf("%v does not say %q", err, s)
				}
			}
		})
	}
}
