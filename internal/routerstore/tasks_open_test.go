package routerstore

import (
	"reflect"
	"testing"
	"time"
)

// ListOpenTasks is exactly ListTasks("") minus the terminal rows, in the same order.
func TestListOpenTasksIsTheNonTerminalSubset(t *testing.T) {
	s := newTestStore(t)
	for _, task := range []Task{
		{Agent: "lane-b", TaskID: "b1", Subject: "open"},
		{Agent: "lane-a", TaskID: "a1", Subject: "will finish"},
		{Agent: "lane-a", TaskID: "a2", Subject: "open"},
		{Agent: "lane-c", TaskID: "c1", Subject: "will cancel"},
	} {
		if err := s.AddTask(task); err != nil {
			t.Fatal(err)
		}
	}
	lease, err := s.ClaimTask("lane-a", "a1", "worker", "thread", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CompleteTaskLease("lane-a", "a1", lease.Token, "pr:SirsiMaster/fixture#14"); err != nil {
		t.Fatal(err)
	}
	if err := s.LaneCancelTask("lane-c", "c1", "lane-c", "no longer needed"); err != nil {
		t.Fatal(err)
	}
	all, err := s.ListTasks("")
	if err != nil {
		t.Fatal(err)
	}
	var want []Task
	for _, task := range all {
		if !IsTerminalTaskStatus(task.Status) {
			want = append(want, task)
		}
	}
	if len(all) != 4 || len(want) != 2 {
		t.Fatalf("fixture: %d tasks, %d open, want 4 and 2", len(all), len(want))
	}
	got, err := s.ListOpenTasks()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ListOpenTasks = %+v\nwant %+v", got, want)
	}
}
