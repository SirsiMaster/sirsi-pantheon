package tui

import (
	"context"
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

func TestMaatGrowthTUIShowsExactReceiptAndContainsBadAdvisories(t *testing.T) {
	hash := strings.Repeat("a", 64)
	alert := fmt.Sprintf(`{"schema":"sirsi.maat.disk-growth-alert.v1","alert_key":%q,"before_sha256":%q,"after_sha256":%q,"report_sha256":%q,"before_at":"2026-12-01T00:00:00Z","after_at":"2026-12-02T00:00:00Z","before_allocated_bytes":9007199254740993,"after_allocated_bytes":9007199254741093,"bytes_per_day":100,"threshold_bytes_per_day":1,"max_depth":0,"excluded_count":1}`, hash, hash, hash, hash)
	raw := fmt.Sprintf(`{"cases":[{"id":"known","category":"growth","assessed":"allocated disk growth","evidence":"retained","next_action":{"title":"Review evidence","detail":"existing action"},"disk_growth_alert":%s},{"id":"bad","disk_growth_alert":{"schema":"sirsi.maat.disk-growth-alert.v1"}},{"id":"future","disk_growth_alert":{"schema":"future.v2","bytes":9007199254740993}}],"summary":{"total":3},"history":{"coverage":"complete"}}`, alert)
	runner := RunnerFunc(func(context.Context, string, ...string) ([]byte, error) { return []byte(raw), nil })
	report, err := readMaatReport(context.Background(), runner, nil)
	if err != nil || len(report.Cases) != 3 {
		t.Fatalf("casebook page lost cases: %+v %v", report, err)
	}
	s := newActivityScreen()
	s.showMaat = true
	s.maatState, s.maatReport, s.maatDetail = stateReady, report, 0
	text := strings.Join(s.maatView(40, Capabilities{}), "\n")
	for _, want := range []string{"9007199254740993 → 9007199254741093", "100 bytes/day", "threshold: 1 bytes/day", hash, "may not be reclaimable", "no cleanup is authorized"} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in %s", want, text)
		}
	}
	var pages []string
	for i := 0; i < 40; i++ {
		lines := s.maatView(MinHeight-2, Capabilities{})
		if len(lines) > MinHeight-2 {
			t.Fatal("detail exceeds viewport")
		}
		for j := range lines {
			lines[j] = clampLine(lines[j], MinWidth)
		}
		pages = append(pages, strings.Join(lines, "\n"))
		s.handleMaatCmd(Command{ID: CmdMoveDown})
	}
	visible := strings.Join(pages, "\n")
	for _, want := range []string{"key: " + hash, "before: " + hash, "after: " + hash, "report: " + hash, "no cleanup is authorized", "existing action"} {
		if !strings.Contains(visible, want) {
			t.Fatalf("minimum terminal hides %q: %s", want, visible)
		}
	}
	s.Update(keyMsg{cmd: Command{ID: CmdBottom}}, Capabilities{})
	s.Update(keyMsg{cmd: Command{ID: CmdInspect}}, Capabilities{})
	if s.maatDetail != -1 || s.maatSelected != 0 {
		t.Fatal("enter after bottom did not close the same detail")
	}
	for _, tc := range []struct {
		index int
		want  string
	}{{1, "incomplete advisory"}, {2, "unsupported advisory"}} {
		s.maatDetail = tc.index
		s.maatDetailScroll = 0
		text = strings.Join(s.maatView(40, Capabilities{}), "\n")
		if !strings.Contains(text, tc.want) || strings.Contains(text, "9007199254740993") {
			t.Fatalf("unexpected advisory display: %s", text)
		}
	}
	invalid := strings.Replace(alert, `"bytes_per_day":100`, `"bytes_per_day":101`, 1)
	if got := strings.Join(growthAdvisoryLines([]byte(invalid)), " "); !strings.Contains(got, "malformed") {
		t.Fatalf("inconsistent rate accepted: %s", got)
	}
	ambiguous := strings.Replace(alert, `"schema":"sirsi.maat.disk-growth-alert.v1",`, `"schema":"sirsi.maat.disk-growth-alert.v1","SCHEMA":"future.v2",`, 1)
	if got := strings.Join(growthAdvisoryLines([]byte(ambiguous)), " "); !strings.Contains(got, "malformed") {
		t.Fatalf("ambiguous schema accepted: %s", got)
	}
	long := strings.NewReplacer(
		"2026-12-01T00:00:00Z", "2026-12-01T00:00:00.123456789-05:00",
		"2026-12-02T00:00:00Z", "2026-12-02T00:00:00.123456789-05:00",
		"9007199254740993", "0", "9007199254741093", "9223372036854770000",
		`"bytes_per_day":100`, `"bytes_per_day":9223372036854770000`,
		`"threshold_bytes_per_day":1`, `"threshold_bytes_per_day":9223372036854770000`,
	).Replace(alert)
	for _, line := range growthAdvisoryLines([]byte(long)) {
		if len([]rune(line)) > MinWidth-2 || strings.Contains(line, "malformed") {
			t.Fatalf("large exact value would be clipped or rejected: %s", line)
		}
	}
}

// Independent integration control through the application's actual key registry.
func TestGrowthDetailRealKeyDispatch(t *testing.T) {
	app := newTestApp(t)
	app.active = 4
	app.width, app.height = MinWidth, MinHeight
	s := app.activeScreen().(*activityScreen)
	s.showMaat, s.maatState, s.maatSelected, s.maatDetail = true, stateReady, 0, 0
	s.maatReport = historyFixture("snapshot", "query", "")
	s.maatReport.Cases[0].DiskGrowthAlert = []byte(`{"schema":"future.v2"}`)
	app.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	if s.maatDetailScroll != 1 {
		t.Fatalf("down did not reach detail: %d", s.maatDetailScroll)
	}
	app.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if s.maatDetail != -1 {
		t.Fatal("enter did not close detail")
	}
}
