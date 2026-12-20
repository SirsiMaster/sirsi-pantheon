package dashboard

import (
	"os"
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/gemma"
)

// TestMain points os.TempDir at a private short directory so the singleton
// lock (platform.TryLock -> $TMPDIR/pantheon.dashboard.lock) never collides
// with a real dashboard running on the host. Short path: unix socket limit.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("/tmp", "dashtest")
	if err != nil {
		panic(err)
	}
	// Model-name resolution asks Apollo (default 127.0.0.1:8520); never reach a real one.
	gemma.SetApolloBase(func(string) string { return "" })
	old, had := os.LookupEnv("TMPDIR")
	_ = os.Setenv("TMPDIR", dir)
	code := m.Run()
	if had {
		_ = os.Setenv("TMPDIR", old)
	} else {
		_ = os.Unsetenv("TMPDIR")
	}
	_ = os.RemoveAll(dir)
	os.Exit(code)
}
