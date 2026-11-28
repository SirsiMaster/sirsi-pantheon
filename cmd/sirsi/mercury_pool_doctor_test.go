package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/guard"
)

func TestMercuryPoolFindingReportsOnly(t *testing.T) {
	daemon := filepath.Join(t.TempDir(), "ai.sirsi.mercury-rdma-pool-survey.plist")
	if f := mercuryPoolFinding(daemon); f.Message != "Mercury RDMA pool: missing" || f.Severity != guard.SeverityInfo || f.Fix != "" {
		t.Fatalf("missing: %+v", f)
	}
	if err := os.WriteFile(daemon, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if f := mercuryPoolFinding(daemon); f.Message != "Mercury RDMA pool: present" || f.Severity != guard.SeverityOK {
		t.Fatalf("present: %+v", f)
	}
}
