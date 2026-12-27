package setup

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// Retiring one user service: stop it, keep its plist as evidence, move the plist
// out of LaunchAgents, and keep the way back.

var retireLabelRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*(\.[A-Za-z0-9_-]+)*$`)

// Services the fabric itself runs on, CI runners and Apple's. Refused even when a
// registry entry lists them. Deny may match by prefix; allow is an exact list.
var neverRetirePrefixes = []string{
	"com.apple.", "actions.runner.", "com.sirsi.router.",
	"ai.sirsi.router.", "ai.sirsi.horus", "ai.sirsi.gemma-broker", "ai.sirsi.claude-worker.", "ai.sirsi.maat",
	"ai.sirsi.pantheon", "ai.sirsi.liveness-watch", "ai.sirsi.registry-police", "ai.sirsi.conduit.",
}

// RetirableLabel refuses anything but one exact label outside the fabric.
func RetirableLabel(label string) error {
	if len(label) > 200 || !retireLabelRE.MatchString(label) {
		return errors.New("retire service: exactly one plain service label required")
	}
	lower := strings.ToLower(label)
	for _, prefix := range neverRetirePrefixes {
		if strings.HasPrefix(lower, prefix) {
			return fmt.Errorf("retire service: %s is a fabric, CI or system service and is never retired this way", label)
		}
	}
	return nil
}

// ServiceRetirer holds everything a test replaces.
type ServiceRetirer struct {
	LaunchAgents string // the user's LaunchAgents folder
	Evidence     string // where saved plists and records stay
	UID          int
	Machine      string
	Settle       time.Duration // wait before reading a retired service once more
	// Launchctl runs one launchctl verb. An error with ExitCode() 113 from
	// "print" is the only answer that means the job is not loaded.
	Launchctl func(args ...string) ([]byte, error)
}

// RetireReport is all the command prints. It never carries plist contents beyond
// the label and the program path.
type RetireReport struct {
	Action       string   `json:"action"` // retire or restore
	Applied      bool     `json:"applied"`
	Label        string   `json:"label"`
	Owner        string   `json:"owner"`
	Plist        string   `json:"plist"`
	PlistSHA256  string   `json:"plist_sha256"`
	PlistPresent bool     `json:"plist_present"`
	Loaded       bool     `json:"loaded"`
	PID          int      `json:"pid,omitempty"`
	Program      string   `json:"program,omitempty"`
	State        string   `json:"state"`
	Binding      string   `json:"binding"`
	Evidence     string   `json:"evidence"`
	Next         []string `json:"next,omitempty"`
}
