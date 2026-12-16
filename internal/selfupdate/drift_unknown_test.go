package selfupdate

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/version"
)

func TestUnavailableSiblingDoesNotClaimInSync(t *testing.T) {
	for _, sibling := range []Sibling{
		{Info: version.Info{Binary: "sirsi", Path: "/fixture/sirsi"}, Err: "signal: killed"},
		{Info: version.Info{Binary: "sirsi", Path: "/fixture/sirsi", Version: "dev"}},
	} {
		report := BuildReport(version.Info{Version: "1.2.3"}, []Sibling{sibling}, "")
		if report.Healthy || strings.Contains(report.Summary(), "in sync") {
			t.Fatalf("unavailable sibling claimed healthy: %+v / %s", report, report.Summary())
		}
		if len(report.D2Mismatch) != 0 {
			t.Fatalf("unknown sibling misreported as confirmed drift: %+v", report.D2Mismatch)
		}
	}
}

func TestUnreadableCandidateMakesInventoryIncomplete(t *testing.T) {
	blocked := filepath.Join(string(os.PathSeparator), "fixture", "bin", "sirsi-menubar")
	stat := func(path string) (os.FileInfo, error) {
		if filepath.Clean(path) == blocked {
			return nil, os.ErrPermission
		}
		return nil, os.ErrNotExist
	}
	probe := func(context.Context, string) (version.Info, error) {
		t.Fatal("unreadable candidate must not be probed")
		return version.Info{}, nil
	}
	siblings, err := discoverWithProbeAndStat(context.Background(), filepath.Join(filepath.Dir(blocked), "sirsi"), probe, stat)
	if err != nil || len(siblings) != 1 || siblings[0].Path != blocked || siblings[0].Err == "" {
		t.Fatalf("unreadable candidate not retained: %+v, %v", siblings, err)
	}
	report := BuildReport(version.Info{Version: "1.2.3"}, siblings, "")
	if report.Healthy || !report.Incomplete {
		t.Fatalf("unreadable candidate claimed healthy: %+v", report)
	}
}

func TestUnstampedSelfDoesNotClaimInSync(t *testing.T) {
	for _, selfVersion := range []string{"", "dev"} {
		sibling := Sibling{Info: version.Info{Binary: "sirsi-menubar", Version: "1.2.3"}}
		report := BuildReport(version.Info{Version: selfVersion}, []Sibling{sibling}, "")
		if report.Healthy || !report.Incomplete || strings.Contains(report.Summary(), "in sync") {
			t.Fatalf("unstamped self claimed healthy: %+v / %s", report, report.Summary())
		}
		if len(report.D2Mismatch) != 0 {
			t.Fatalf("unstamped self produced a false confirmed mismatch: %+v", report.D2Mismatch)
		}
	}
}
