package seba

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFileHotspotsEscapesQuotedFilename(t *testing.T) {
	dir := t.TempDir()
	git := filepath.Join(dir, "git")
	if err := os.WriteFile(git, []byte("#!/bin/sh\nprintf '%s\\n' 'evil\"quote#1.go'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	diagram, err := generateFileHotspots(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(diagram.Mermaid, `"evil#quot;quote#35;1.go"`) {
		t.Fatalf("filename not safely encoded: %s", diagram.Mermaid)
	}
}
