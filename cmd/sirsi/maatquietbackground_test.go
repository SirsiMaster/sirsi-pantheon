package main

import (
	"strings"
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/maat/schedule"
)

func TestQuietBackgroundWarning(t *testing.T) {
	for _, tc := range []struct {
		name   string
		regime schedule.Regime
		pri    int
		ok     bool
		warns  bool
	}{
		{"quiet from the background class", schedule.RegimeQuiet, 4, true, true},
		{"quiet from an open session", schedule.RegimeQuiet, 31, true, false},
		{"build from the background class", schedule.RegimeBuild, 4, true, false},
		{"priority unreadable", schedule.RegimeQuiet, 0, false, false},
	} {
		got := quietBackgroundWarning(tc.regime, func() (int, bool) { return tc.pri, tc.ok })
		if strings.Contains(got, "background class (priority 4)") != tc.warns || (got != "") != tc.warns {
			t.Errorf("%s: %q", tc.name, got)
		}
	}
}
