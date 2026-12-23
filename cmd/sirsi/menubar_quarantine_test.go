package main

import (
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/liveness"
)

// fakeProcesses stands in for pgrep and pkill over one fake command line.
type fakeProcesses struct {
	command  string
	survives bool
	calls    []string
	marked   []bool
	marker   string
}

func (f *fakeProcesses) run(name string, args ...string) (int, error) {
	f.calls = append(f.calls, name)
	_, err := os.Stat(f.marker)
	f.marked = append(f.marked, err == nil)
	if f.command == "" || !regexp.MustCompile(args[len(args)-1]).MatchString(f.command) {
		return 1, nil
	}
	if name == "pkill" && !f.survives {
		f.command = ""
	}
	return 0, nil
}

func TestQuarantineMenubar(t *testing.T) {
	const installed = "/Applications/Pantheon.app/Contents/MacOS/sirsi-menubar"
	for _, tc := range []struct {
		name, command string
		survives      bool
		says, fails   string
	}{
		{name: "stops the installed app", command: installed, says: "quarantined and stopped"},
		{name: "not running", says: "It was not running"},
		{name: "cannot stop it", command: installed, survives: true, fails: "could not stop"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			fake := &fakeProcesses{command: tc.command, survives: tc.survives, marker: liveness.MenubarQuarantineMarkerPath(home)}
			var out strings.Builder
			err := quarantineMenubar(&out, home, fake.run, func(time.Duration) {})
			if tc.fails == "" && (err != nil || !strings.Contains(out.String(), tc.says)) {
				t.Fatalf("err = %v, output = %q, want %q", err, out.String(), tc.says)
			}
			if tc.fails != "" && (err == nil || !strings.Contains(err.Error(), tc.fails) || out.String() != "") {
				t.Fatalf("err = %v, output = %q, want failure %q", err, out.String(), tc.fails)
			}
			for i, marked := range fake.marked {
				if !marked {
					t.Fatalf("%s ran before the marker was written", fake.calls[i])
				}
			}
		})
	}
}
