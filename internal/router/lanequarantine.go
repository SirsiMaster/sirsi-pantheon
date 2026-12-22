package router

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// The per-lane operator off-switch: the fabric marker (fabricquarantine.go)
// narrowed to one agent on one Mac. The lane's wake loop keeps running and
// starts nothing; inbox messages are left alone.

var safeLaneID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// LaneQuarantineMarkerPath is the marker that holds one lane.
func LaneQuarantineMarkerPath(home, agentID string) string {
	return filepath.Join(home, ".sirsi", "lane-quarantine-"+agentID)
}

// IsLaneQuarantined is the one check every consumer starter and label reviver
// uses. A marker that cannot be read counts as held.
func IsLaneQuarantined(agentID string) bool {
	home, err := os.UserHomeDir()
	if err != nil {
		return false // same stance as the fabric marker
	}
	_, err = os.Lstat(LaneQuarantineMarkerPath(home, agentID))
	return !errors.Is(err, fs.ErrNotExist)
}

// QuarantineLane writes the marker for a registered agent.
func QuarantineLane(routerRoot, home, agentID, reason string) error {
	if !safeLaneID.MatchString(agentID) {
		return fmt.Errorf("agent id %q is not safe as a file name", agentID)
	}
	if strings.TrimSpace(reason) == "" {
		return errors.New("--reason is required with --agent")
	}
	reg, err := LoadRegistry(routerRoot)
	if err != nil {
		return err
	}
	cfg, err := reg.Lookup(agentID)
	if err != nil {
		return err
	}
	if cfg.DeclaresResidentConsumer() {
		return fmt.Errorf("agent %q has a resident consumer that runs as its own service; this switch does not control it, so nothing was held", agentID)
	}
	path := LaneQuarantineMarkerPath(home, agentID)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	body := time.Now().UTC().Format(time.RFC3339) + "\n" + strings.TrimSpace(reason) + "\n"
	return os.WriteFile(path, []byte(body), 0o600)
}

// UnquarantineLane removes that lane's marker and nothing else. It needs no
// registry, so a lane removed from the registry can still be released; an id
// with no marker is refused rather than reported as cleared.
func UnquarantineLane(home, agentID string) error {
	if !safeLaneID.MatchString(agentID) {
		return fmt.Errorf("agent id %q is not safe as a file name", agentID)
	}
	err := os.Remove(LaneQuarantineMarkerPath(home, agentID))
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("agent %q is not quarantined on this Mac", agentID)
	}
	return err
}
