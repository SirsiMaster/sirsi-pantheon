package ka

import (
	"os"
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/cleaner"
)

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
// Live-substrate behaviour has its own tests in internal/cleaner and
// internal/jackal/rules.
func TestMain(m *testing.M) {
	cleaner.SetLoadedJobsProbe(func() map[string]cleaner.JobArgs { return nil })
	os.Exit(m.Run())
}
