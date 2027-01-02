package ka

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/cleaner"
	"github.com/SirsiMaster/sirsi-pantheon/internal/stele"
)

var kaTestHome string

// TestMain cuts this package's tests loose from the host's launchd.
//
// Every delete path here (Uninstall, Scanner.Clean) goes through
// cleaner.ValidatePath, which by default runs `launchctl list` and then a
// `launchctl print` for each ai.sirsi.* job. On a Mac running the agent fabric
// that is dozens of spawns per path: most of this package's runtime, and
// slower still under load. Worse, if the engine job's arguments can't be read
// at that moment, ValidatePath fails closed and blocks every deletion, so a
// dry-run assertion here fails because of what the host was doing.
//
// The stub is set once, before any test (parallel ones included) starts.
// Live-substrate behavior has its own tests in internal/cleaner and
// internal/jackal/rules.
func TestMain(m *testing.M) {
	var err error
	kaTestHome, err = os.MkdirTemp("", "pantheon-ka-test-home-")
	if err != nil {
		fmt.Fprintf(os.Stderr, "cannot create isolated Ka test home: %v\n", err)
		os.Exit(1)
	}
	if err := os.Setenv("HOME", kaTestHome); err != nil {
		fmt.Fprintf(os.Stderr, "cannot isolate Ka test home: %v\n", err)
		_ = os.RemoveAll(kaTestHome)
		os.Exit(1)
	}
	// Open the process-global ledger now, before any test temporarily changes
	// HOME. All later Inscribe calls stay bound to this disposable ledger.
	stele.Inscribe("ka-test", "isolation_probe", "", nil)
	if _, err := os.Stat(filepath.Join(kaTestHome, ".config", "ra", "stele.jsonl")); err != nil {
		fmt.Fprintf(os.Stderr, "cannot verify isolated Ka ledger: %v\n", err)
		_ = os.RemoveAll(kaTestHome)
		os.Exit(1)
	}
	cleaner.SetLoadedJobsProbe(func() map[string]cleaner.JobArgs { return nil })
	code := m.Run()
	if err := os.RemoveAll(kaTestHome); err != nil {
		fmt.Fprintf(os.Stderr, "cannot remove isolated Ka test home: %v\n", err)
		code = 1
	}
	os.Exit(code)
}

func TestKaOwnedSteleStaysInFixtureHome(t *testing.T) {
	ledger := filepath.Join(kaTestHome, ".config", "ra", "stele.jsonl")
	otherHome := t.TempDir()
	t.Setenv("HOME", otherHome)
	stele.Inscribe("ka-test", "temporary_home_probe", "", nil)
	data, err := os.ReadFile(ledger)
	if err != nil || !strings.Contains(string(data), "temporary_home_probe") {
		t.Fatalf("fixture ledger did not receive probe: %v", err)
	}
	if _, err := os.Stat(filepath.Join(otherHome, ".config", "ra", "stele.jsonl")); !os.IsNotExist(err) {
		t.Fatalf("ledger moved with temporary HOME: %v", err)
	}
}
