package rules

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/jackal"
)

func TestDockerCleanOnlyPrunesDanglingImages(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "args")
	fake := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$DOCKER_TEST_ARGS\"\nprintf 'Total reclaimed space: 0B\\n'\n"
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(fake), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Setenv("DOCKER_TEST_ARGS", log)
	rule := NewDanglingDockerImagesRule()
	findings := []jackal.Finding{{FileCount: 1}}
	result, err := rule.Clean(context.Background(), findings, jackal.CleanOptions{Confirm: true})
	if err != nil || len(result.Errors) > 0 {
		t.Fatalf("clean: %v %v", err, result.Errors)
	}
	got, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(got)) != "image\nprune\n-f" {
		t.Fatalf("unexpected docker arguments: %q", got)
	}
}

func TestDockerCleanDoesNotSpawnForEmptyDryRunOrUnconfirmed(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "args")
	fake := "#!/bin/sh\nprintf called > \"$DOCKER_TEST_ARGS\"\n"
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(fake), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Setenv("DOCKER_TEST_ARGS", log)
	rule := NewDanglingDockerImagesRule()
	finding := []jackal.Finding{{FileCount: 1}}
	if _, err := rule.Clean(context.Background(), nil, jackal.CleanOptions{Confirm: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := rule.Clean(context.Background(), finding, jackal.CleanOptions{DryRun: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := rule.Clean(context.Background(), finding, jackal.CleanOptions{}); err == nil {
		t.Fatal("unconfirmed cleanup allowed")
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Fatalf("docker was invoked: %v", err)
	}
}
