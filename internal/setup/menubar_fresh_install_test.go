package setup

import "testing"

func TestMenubarFreshInstallDecision(t *testing.T) {
	fresh := MenubarLifecycleState{
		Canonical: MenubarLaunchState{Loaded: "absent", Disabled: "unset"},
		Legacy:    MenubarLaunchState{Loaded: "absent", Disabled: "unset"},
	}
	tests := []struct {
		name   string
		change func(*MenubarLifecycleState)
		allow  bool
	}{
		{"both overrides unset", func(*MenubarLifecycleState) {}, true},
		{"canonical explicitly enabled", func(s *MenubarLifecycleState) { s.Canonical.Disabled = "false" }, true},
		{"legacy explicitly enabled", func(s *MenubarLifecycleState) { s.Legacy.Disabled = "false" }, true},
		{"both explicitly enabled", func(s *MenubarLifecycleState) { s.Canonical.Disabled = "false"; s.Legacy.Disabled = "false" }, true},
		{"canonical running", func(s *MenubarLifecycleState) { s.Canonical.Loaded = "running" }, false},
		{"legacy running", func(s *MenubarLifecycleState) { s.Legacy.Loaded = "running" }, false},
		{"canonical stopped", func(s *MenubarLifecycleState) { s.Canonical.Loaded = "stopped" }, false},
		{"legacy stopped", func(s *MenubarLifecycleState) { s.Legacy.Loaded = "stopped" }, false},
		{"canonical unknown loaded", func(s *MenubarLifecycleState) { s.Canonical.Loaded = "unknown" }, false},
		{"legacy unknown loaded", func(s *MenubarLifecycleState) { s.Legacy.Loaded = "unknown" }, false},
		{"canonical empty loaded", func(s *MenubarLifecycleState) { s.Canonical.Loaded = "" }, false},
		{"legacy empty loaded", func(s *MenubarLifecycleState) { s.Legacy.Loaded = "" }, false},
		{"canonical plist", func(s *MenubarLifecycleState) { s.Canonical.PlistPresent = true }, false},
		{"legacy plist", func(s *MenubarLifecycleState) { s.Legacy.PlistPresent = true }, false},
		{"canonical disabled", func(s *MenubarLifecycleState) { s.Canonical.Disabled = "true" }, false},
		{"legacy disabled", func(s *MenubarLifecycleState) { s.Legacy.Disabled = "true" }, false},
		{"canonical unknown disabled", func(s *MenubarLifecycleState) { s.Canonical.Disabled = "unknown" }, false},
		{"legacy unknown disabled", func(s *MenubarLifecycleState) { s.Legacy.Disabled = "unknown" }, false},
		{"canonical empty disabled", func(s *MenubarLifecycleState) { s.Canonical.Disabled = "" }, false},
		{"legacy empty disabled", func(s *MenubarLifecycleState) { s.Legacy.Disabled = "" }, false},
		{"canonical ambiguous disabled", func(s *MenubarLifecycleState) { s.Canonical.Disabled = "enabled" }, false},
		{"legacy ambiguous disabled", func(s *MenubarLifecycleState) { s.Legacy.Disabled = "disabled" }, false},
		{"quarantine", func(s *MenubarLifecycleState) { s.Quarantined = true }, false},
		{"enabled override does not excuse legacy plist", func(s *MenubarLifecycleState) { s.Canonical.Disabled = "false"; s.Legacy.PlistPresent = true }, false},
		{"unset override does not excuse canonical stopped", func(s *MenubarLifecycleState) { s.Canonical.Loaded = "stopped" }, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			state := fresh
			tt.change(&state)
			err := menubarFreshInstallDecision(state)
			if (err == nil) != tt.allow {
				t.Fatalf("menubarFreshInstallDecision(%+v) error = %v; allow = %t", state, err, tt.allow)
			}
		})
	}
}
