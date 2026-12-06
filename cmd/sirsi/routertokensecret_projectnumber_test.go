package main

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestPublishScopedRouterSecretConfirmsProjectNumberReply(t *testing.T) {
	resource := "projects/sirsi-nexus-live/secrets/router-x"
	cases := []struct {
		name, reply string
		ok          bool
	}{
		{"id request, number reply", "projects/210890802638/secrets/router-x/versions/3", true},
		{"same-form reply", resource + "/versions/3", true},
		{"different secret", "projects/210890802638/secrets/other/versions/3", false},
		{"different non-numeric project", "projects/other-project/secrets/router-x/versions/3", false},
		{"missing version", "projects/210890802638/secrets/router-x", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			client := &http.Client{Transport: secretRoundTrip(func(r *http.Request) (*http.Response, error) {
				calls++
				header := make(http.Header)
				body := `{"name":"` + tc.reply + `"}`
				if calls == 1 {
					header.Set("Metadata-Flavor", "Google")
					body = `{"access_token":"identity-sentinel","token_type":"Bearer","expires_in":300}`
				}
				return &http.Response{StatusCode: 200, Header: header, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
			})}
			name, err := publishScopedRouterSecretWithClient(context.Background(), resource, "credential-sentinel", client)
			if tc.ok && (err != nil || name != tc.reply) {
				t.Fatalf("want success with %q, got %q, %v", tc.reply, name, err)
			}
			if !tc.ok && (err == nil || err.Error() != "secret publication not confirmed") {
				t.Fatalf("want not confirmed, got %q, %v", name, err)
			}
		})
	}
}
