package ledger

import (
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

// taskCounter counts the task rows each read returns.
type taskCounter struct {
	routerstore.Store
	openRows, allRows int
	openErr           error
}

func (c *taskCounter) ListOpenTasks() ([]routerstore.Task, error) {
	if c.openErr != nil {
		return nil, c.openErr
	}
	rows, err := c.Store.ListOpenTasks()
	c.openRows += len(rows)
	return rows, err
}

func (c *taskCounter) ListTasks(agent string) ([]routerstore.Task, error) {
	rows, err := c.Store.ListTasks(agent)
	c.allRows += len(rows)
	return rows, err
}

func seedTasks(t *testing.T) *taskCounter {
	t.Helper()
	inner, err := routerstore.OpenPath(filepath.Join(t.TempDir(), "router.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = inner.Close() })
	for i := 0; i < 30; i++ {
		id := fmt.Sprintf("t%02d", i)
		if err := inner.AddTask(routerstore.Task{Agent: "lane", TaskID: id, Subject: id}); err != nil {
			t.Fatal(err)
		}
		if i >= 3 { // 27 done, 3 open
			if err := inner.LaneCancelTask("lane", id, "lane", "retired for the fixture"); err != nil {
				t.Fatal(err)
			}
		}
	}
	return &taskCounter{Store: inner}
}

func TestListOpenTasksReadsOnlyLiveRows(t *testing.T) {
	c := seedTasks(t)
	got, err := listOpenTasks(c)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || c.openRows != 3 || c.allRows != 0 {
		t.Fatalf("open read: %d rows returned to the caller, %d over the open read, %d over the full read; want 3, 3, 0", len(got), c.openRows, c.allRows)
	}
}

// A service that predates ListOpenTasks answers "no such store method": only then does the caller read the
// whole ledger and filter it; the result is the same rows.
func TestListOpenTasksFallsBackOnlyOnUnknownMethod(t *testing.T) {
	c := seedTasks(t)
	c.openErr = errors.New("router service: no such store method ListOpenTasks")
	got, err := listOpenTasks(c)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || c.allRows != 30 {
		t.Fatalf("fallback returned %d rows after reading %d, want 3 after 30", len(got), c.allRows)
	}
	c = seedTasks(t)
	c.openErr = errors.New("connection refused")
	if _, err := listOpenTasks(c); err == nil || c.allRows != 0 {
		t.Fatalf("a network error must be returned without widening the read (err=%v, full rows=%d)", err, c.allRows)
	}
}
