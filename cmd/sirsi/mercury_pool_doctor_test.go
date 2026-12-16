package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/guard"
)

func TestMercuryPoolFindingReportsOnly(t *testing.T) {
	for _, name := range []string{"ai.sirsi.mercury-rdma-pool-survey.plist", "ai.sirsi.mercury-rdma-pool-m5-studio-tx.plist"} {
		dir := t.TempDir()
		pattern := filepath.Join(dir, "ai.sirsi.mercury-rdma-pool-*.plist")
		if err := os.WriteFile(filepath.Join(dir, "ai.sirsi.mercury-monitor.plist"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		if f := mercuryPoolFinding(pattern); f.Message != "Mercury RDMA pool: missing" || f.Severity != guard.SeverityInfo || f.Fix != "" {
			t.Fatalf("missing: %+v", f)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		if f := mercuryPoolFinding(pattern); f.Message != "Mercury RDMA pool: present" || f.Severity != guard.SeverityOK {
			t.Fatalf("present with %s: %+v", name, f)
		}
	}
}
