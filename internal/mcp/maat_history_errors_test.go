package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/maat"
)

type historyErrorJournal struct{ err error }

func (j historyErrorJournal) Append(maat.Decision) error          { return errors.New("unexpected append") }
func (j historyErrorJournal) Recent(int) ([]maat.Decision, error) { return nil, j.err }

func TestMaatCasebookHistoryErrorsAreClassifiedWithoutPrivateDetails(t *testing.T) {
	const secret = "/private/synthetic-journal/secret-record"
	cases := []struct {
		name  string
		cause error
		want  string
	}{
		{"deadline", context.DeadlineExceeded, "Ma'at history request timed out; retry the same request"},
		{"canceled", context.Canceled, "Ma'at history request canceled; retry if needed"},
		{"snapshot", maat.ErrHistorySnapshotChanged, "Ma'at history snapshot changed or could not be verified; retry the request or restart the query if the snapshot changed"},
		{"other", errors.New("journal content: private fixture"), "Ma'at history unavailable; retry later"},
		{"ambiguous", errors.Join(context.DeadlineExceeded, maat.ErrHistorySnapshotChanged), "Ma'at history unavailable; retry later"},
	}
	old := openMaatCasebookJournal
	t.Cleanup(func() { openMaatCasebookJournal = old })
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			wrapped := fmt.Errorf("journal %s: %w", secret, fmt.Errorf("read: %w", tc.cause))
			for _, atOpen := range []bool{false, true} {
				name := "read"
				if atOpen {
					name = "open"
				}
				t.Run(name, func(t *testing.T) {
					openMaatCasebookJournal = func() (maat.DecisionJournal, error) {
						if atOpen {
							return nil, wrapped
						}
						return historyErrorJournal{wrapped}, nil
					}
					result, err := handleMaatCasebook(map[string]interface{}{})
					if err != nil || result == nil || !result.IsError || len(result.Content) != 1 || result.Content[0].Text != tc.want {
						t.Fatalf("result=%+v error=%v", result, err)
					}
					if strings.Contains(result.Content[0].Text, secret) || strings.Contains(result.Content[0].Text, "private fixture") {
						t.Fatal("private error detail escaped")
					}
				})
			}
		})
	}
}

func TestMaatCasebookChangedSyntheticSnapshotRequiresRestart(t *testing.T) {
	j := surfaceJournal(t, true)
	old := openMaatCasebookJournal
	t.Cleanup(func() { openMaatCasebookJournal = old })
	openMaatCasebookJournal = func() (maat.DecisionJournal, error) { return j, nil }
	args := map[string]interface{}{"query": "retained-older-match", "limit": float64(1)}
	first, err := handleMaatCasebook(args)
	if err != nil || first == nil || first.IsError || len(first.Content) != 1 {
		t.Fatalf("first read: %+v %v", first, err)
	}
	var view maatHistoryProjection
	if err := json.Unmarshal([]byte(first.Content[0].Text), &view); err != nil {
		t.Fatal(err)
	}
	if view.History.NextCursor == "" {
		t.Fatal("expected partial continuation")
	}
	f, err := os.OpenFile(j.Path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.WriteAt([]byte("X"), 0); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	args["cursor"] = view.History.NextCursor
	result, err := handleMaatCasebook(args)
	if err != nil || result == nil || !result.IsError || len(result.Content) != 1 ||
		result.Content[0].Text != "Ma'at history snapshot changed or could not be verified; retry the request or restart the query if the snapshot changed" {
		t.Fatalf("changed snapshot: %+v %v", result, err)
	}
	if strings.Contains(result.Content[0].Text, j.Path) {
		t.Fatal("journal path escaped")
	}
}

// A continuation reopen error is also represented by ErrHistorySnapshotChanged.
// An unreadable file need not contain changed journal bytes.
func TestMaatCasebookUnreadableSnapshotDoesNotClaimChange(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("requires Unix discretionary permission enforcement as an unprivileged user")
	}
	j := surfaceJournal(t, true)
	old := openMaatCasebookJournal
	t.Cleanup(func() { openMaatCasebookJournal = old })
	openMaatCasebookJournal = func() (maat.DecisionJournal, error) { return j, nil }
	args := map[string]interface{}{"query": "retained-older-match", "limit": float64(1)}
	first, err := handleMaatCasebook(args)
	if err != nil || first == nil || first.IsError || len(first.Content) != 1 {
		t.Fatalf("first read: %+v %v", first, err)
	}
	var view maatHistoryProjection
	if err = json.Unmarshal([]byte(first.Content[0].Text), &view); err != nil {
		t.Fatal(err)
	}
	if view.History.NextCursor == "" {
		t.Fatal("expected partial continuation")
	}
	if err = os.Chmod(j.Path, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(j.Path, 0600) })
	if f, err := os.Open(j.Path); err == nil {
		_ = f.Close()
		t.Skip("filesystem does not enforce the requested denial")
	} else if !errors.Is(err, os.ErrPermission) {
		t.Fatalf("expected permission denial, got %v", err)
	}
	args["cursor"] = view.History.NextCursor
	result, err := handleMaatCasebook(args)
	if err != nil || result == nil || !result.IsError || len(result.Content) != 1 ||
		result.Content[0].Text != "Ma'at history snapshot changed or could not be verified; retry the request or restart the query if the snapshot changed" {
		t.Fatalf("unreadable snapshot: %+v %v", result, err)
	}
}
