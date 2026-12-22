package knowledge

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"
)

type failingProvenanceQuery struct{ err error }

func (f failingProvenanceQuery) QueryContext(context.Context, string, ...any) (*sql.Rows, error) {
	return nil, f.err
}
func (f failingProvenanceQuery) QueryRowContext(context.Context, string, ...any) *sql.Row {
	return nil
}
func (f failingProvenanceQuery) ExecContext(context.Context, string, ...any) (sql.Result, error) {
	return nil, f.err
}

func TestProvenanceQueryPreservesContextWithoutLeakingDatabaseError(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	expired, stop := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer stop()
	for _, tc := range []struct {
		name string
		ctx  context.Context
		want error
	}{
		{"canceled", ctx, context.Canceled},
		{"deadline", expired, context.DeadlineExceeded},
		{"database", context.Background(), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := (&Archive{}).originsForVersionWith(tc.ctx, failingProvenanceQuery{errors.New("private database detail")}, "fixture", 1, "")
			if err == nil || (tc.want != nil && !errors.Is(err, tc.want)) || strings.Contains(err.Error(), "private database detail") {
				t.Fatalf("unexpected provenance error: %v", err)
			}
			if tc.want == nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
				t.Fatalf("database error was misclassified as context failure: %v", err)
			}
		})
	}
}
