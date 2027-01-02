package mcp

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/SirsiMaster/sirsi-pantheon/internal/maat/knownfail"
)

// handleMaatKnownFailures is a read-only view of the same embedded catalog used
// by the CLI. It never writes proposals, changes the catalog, or echoes input.
func handleMaatKnownFailures(args map[string]interface{}) (*ToolResult, error) {
	return handleMaatKnownFailuresWith(args, knownfail.Load, knownfail.Match)
}

func handleMaatKnownFailuresWith(args map[string]interface{}, load func() (knownfail.Catalog, error), match func(string) []knownfail.Entry) (*ToolResult, error) {
	if err := knownMaatArgs(args, "mode text"); err != nil {
		return textResult("Error: "+err.Error(), true), nil
	}
	mode, err := maatString(args, "mode", 16, "catalog")
	if err != nil || (mode != "catalog" && mode != "match") {
		return textResult("Error: mode must be catalog or match", true), nil
	}
	var text string
	if value, present := args["text"]; present {
		var ok bool
		text, ok = value.(string)
		if !ok || len(text) > 8192 || strings.ContainsRune(text, '\x00') {
			return textResult("Error: invalid failure text", true), nil
		}
		if mode == "catalog" {
			return textResult("Error: catalog mode does not accept failure text", true), nil
		}
	}
	if mode == "match" && strings.TrimSpace(text) == "" {
		return textResult("Error: match mode requires failure text", true), nil
	}
	catalog, err := load()
	if err != nil {
		return textResult("Ma'at known-failure catalog unavailable", true), nil
	}
	var result interface{}
	if mode == "catalog" {
		result = struct {
			Schema        string            `json:"schema"`
			CatalogSHA256 string            `json:"catalog_sha256"`
			Entries       []knownfail.Entry `json:"entries"`
		}{Schema: catalog.Schema, CatalogSHA256: knownfail.CatalogSHA256(), Entries: catalog.Entries}
	} else {
		matches := match(text)
		if matches == nil {
			matches = []knownfail.Entry{}
		}
		result = matches
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return nil, fmt.Errorf("encode Ma'at known-failure read: %w", err)
	}
	return &ToolResult{Content: []ContentBlock{{Type: "text", MimeType: "application/json", Text: string(raw)}}}, nil
}
