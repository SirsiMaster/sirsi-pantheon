package router

import (
	"os"
	"path/filepath"
	"testing"
)

// A plist written by an older sirsi (HOME-only environment, no throttle or
// error log) must be reported; one the current template wrote must not.
func TestWakePlistMissingKeys(t *testing.T) {
	dir := t.TempDir()
	launchAgentsDirOverride = dir
	t.Cleanup(func() { launchAgentsDirOverride = "" })

	if m, err := WakePlistMissingKeys("nobody"); err != nil || m != nil {
		t.Fatalf("nothing installed must report nothing, got %v %v", m, err)
	}

	cfg := AgentConfig{ID: "fresh-lane"}
	label := WakeLaunchAgentLabel(cfg.ID)
	current := wakeLaunchAgentPlist(label, cfg, "/usr/local/bin/sirsi")
	if err := os.WriteFile(filepath.Join(dir, label+".plist"), []byte(current), 0o600); err != nil {
		t.Fatal(err)
	}
	if m, err := WakePlistMissingKeys(cfg.ID); err != nil || len(m) != 0 {
		t.Fatalf("a current-template plist must be clean, got %v %v", m, err)
	}

	old := "<plist><dict><key>Label</key><string>x</string><key>EnvironmentVariables</key><dict><key>HOME</key><string>/h</string></dict></dict></plist>"
	oldLabel := WakeLaunchAgentLabel("stale-lane")
	if err := os.WriteFile(filepath.Join(dir, oldLabel+".plist"), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := WakePlistMissingKeys("stale-lane")
	if err != nil || len(m) != len(wakePlistRequired) {
		t.Fatalf("an old-template plist must miss every marker, got %v %v", m, err)
	}
}
