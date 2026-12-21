package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func TestSebaDiagramLicenses(t *testing.T) {
	old := diagramLicenses
	diagramLicenses = true
	t.Cleanup(func() { diagramLicenses = old })
	cmd := &cobra.Command{}
	var output bytes.Buffer
	cmd.SetOut(&output)
	if err := runSebaDiagram(cmd, nil); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Mermaid 11.17.2", "fastdom 1.0.12", "path-browserify"} {
		if !strings.Contains(output.String(), want) {
			t.Fatalf("license output missing %q", want)
		}
	}
}
