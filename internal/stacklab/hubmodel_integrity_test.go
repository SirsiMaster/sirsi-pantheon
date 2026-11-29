package stacklab

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestHubListingRejectsUnsafeEntries(t *testing.T) {
	file := func(name, size string) string {
		return fmt.Sprintf(`{"name":%q,%s"sha256":%q}`, name, size, testSum)
	}
	cases := map[string]string{
		"parent traversal":  file("../outside", `"size":1,`),
		"absolute path":     file("/outside", `"size":1,`),
		"missing size":      file("model.bin", ""),
		"negative size":     file("model.bin", `"size":-1,`),
		"duplicate path":    file("model.bin", `"size":1,`) + "," + file("model.bin", `"size":1,`),
		"file as parent":    file("weights", `"size":1,`) + "," + file("weights/part", `"size":1,`),
		"dot path":          file(".", `"size":1,`),
		"parent path":       file("..", `"size":1,`),
		"backslash":         file(`dir\file`, `"size":1,`),
		"null size":         file("model.bin", `"size":null,`),
		"total overflow":    file("a", `"size":9223372036854775807,`) + "," + file("b", `"size":1,`),
		"case collision":    file("Weights", `"size":1,`) + "," + file("weights", `"size":1,`),
		"unicode collision": file("café", `"size":1,`) + "," + file("cafe\u0301", `"size":1,`),
		"folded parent":     file("Weights", `"size":1,`) + "," + file("weights/part", `"size":1,`),
		"deep path":         file(strings.Repeat("a/", 256)+"file", `"size":1,`),
		"long path":         file(strings.Repeat("a", 4097), `"size":1,`),
		"ambiguous size":    fmt.Sprintf(`{"name":"file","size":1,"SIZE":2,"sha256":%q}`, testSum),
		"duplicate name":    fmt.Sprintf(`{"name":"file","name":"other","size":1,"sha256":%q}`, testSum),
		"invalid surrogate": fmt.Sprintf(`{"name":"\ud800","size":1,"sha256":%q}`, testSum),
	}
	for name, files := range cases {
		t.Run(name, func(t *testing.T) {
			body := fmt.Sprintf(`{"repo":"org/model","revision":%q,"files":[%s]}`, testRev, files)
			resp := &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}
			if _, err := decodeHubListing(resp, "org/model", testRev); err == nil {
				t.Fatal("unsafe listing accepted")
			}
		})
	}
}

func TestHubListingAllowsZeroSize(t *testing.T) {
	body := fmt.Sprintf(`{"repo":"org/model","revision":%q,"evidence_scope":"qualified","files":[{"name":"nested/empty","size":0,"sha256":%q}]}`, testRev, testSum)
	resp := &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}
	m, err := decodeHubListing(resp, "org/model", testRev)
	if err != nil {
		t.Fatal(err)
	}
	if m.EvidenceScope != "hub_listing_only" {
		t.Fatalf("hub-controlled evidence scope: %q", m.EvidenceScope)
	}
}

func TestHubListingRejectsMalformedJSON(t *testing.T) {
	valid := fmt.Sprintf(`{"repo":"org/model","revision":%q,"files":[{"name":"file","size":1,"sha256":%q}]}`, testRev, testSum)
	cases := map[string]string{
		"duplicate top-level key": strings.Replace(valid, `"repo":"org/model"`, `"repo":"org/model","Repo":"org/model"`, 1),
		"invalid UTF-8":           strings.Replace(valid, "file", string([]byte{0xff}), 1),
		"trailing value":          valid + `{}`,
		"excessive nesting":       strings.Replace(valid, `"files":`, `"unused":`+strings.Repeat("[", 66)+"0"+strings.Repeat("]", 66)+`,"files":`, 1),
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			resp := &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}
			if _, err := decodeHubListing(resp, "org/model", testRev); err == nil {
				t.Fatal("ambiguous listing accepted")
			}
		})
	}
}
