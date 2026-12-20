//go:build !windows

package dashboard

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/jackal"
	"github.com/SirsiMaster/sirsi-pantheon/internal/maat"
	"github.com/SirsiMaster/sirsi-pantheon/internal/maat/casebook"
)

// The real journal producer and dashboard HTTP handler must project the same
// redacted advisory. This is an isolated handler test, not installed UI proof.
func TestDiskGrowthAdvisoryDashboardProjection(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	a := jackal.AnalyzeResult{Path: "/private/secret-root", SnapshotVersion: 1, RootIdentity: strings.Repeat("a", 64), ScopeComplete: true, Complete: false, ExcludedPaths: []string{"private-excluded"}, ExcludedMatches: []string{"private-excluded"}, ExcludedCount: 1, StartedAt: t0.Add(-time.Minute), FinishedAt: t0, AllocationAvailable: true, DeviceBoundaryChecked: true, AllocatedBytes: 10}
	b := a
	b.StartedAt, b.FinishedAt, b.AllocatedBytes = t0.Add(24*time.Hour-time.Minute), t0.Add(24*time.Hour), 110
	report, err := jackal.CompareGrowth(&a, &b, 1)
	if err != nil {
		t.Fatal(err)
	}
	journal := &maat.FileDecisionJournal{Path: filepath.Join(t.TempDir(), "decisions.jsonl")}
	decision, created, err := journal.RecordDiskGrowthAlertOnce(report, strings.Repeat("b", 64), strings.Repeat("c", 64))
	if err != nil || !created {
		t.Fatalf("record: created=%v err=%v", created, err)
	}
	s := New(Config{MaatHistoryFn: func(ctx context.Context, q casebook.HistoryQuery) (casebook.HistorySearchResult, error) {
		q.Context = ctx
		return casebook.SearchHistory(journal, q)
	}})
	rec := httptest.NewRecorder()
	s.apiMaatCasebook(rec, httptest.NewRequest(http.MethodGet, "/api/maat/casebook", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("dashboard status=%d body=%s", rec.Code, rec.Body.String())
	}
	var view casebook.View
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if len(view.Cases) != 1 || view.Cases[0].DiskGrowthAlert == nil {
		t.Fatalf("dashboard cases: %+v", view.Cases)
	}
	got := view.Cases[0]
	if got.Evidence != decision.Evidence || got.DiskGrowthAlert.AlertKey != decision.DiskGrowthAlert.AlertKey || got.DiskGrowthAlert.BytesPerDay != 100 {
		t.Fatalf("dashboard changed retained receipt: %+v", got)
	}
	if strings.Contains(rec.Body.String(), "secret-root") || strings.Contains(rec.Body.String(), "private-excluded") {
		t.Fatal("dashboard exposed private scan paths")
	}
}
