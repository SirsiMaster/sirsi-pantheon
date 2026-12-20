//go:build unix

package main

import (
	"os"
	"strconv"
	"testing"
)

// Seam tests: no real process is signaled; the terminate function is a recorder.
func seamWatcher(t *testing.T, pid int, cmdline string, ours bool) (sent *[]int, id string) {
	t.Helper()
	id = watcherThread("seam")
	oc, oo, ot := watcherCommandFn, watcherOwnedFn, watcherTerminateFn
	t.Cleanup(func() { watcherCommandFn, watcherOwnedFn, watcherTerminateFn = oc, oo, ot })
	var got []int
	watcherCommandFn = func(int) string { return cmdline }
	watcherOwnedFn = func(int) bool { return ours }
	watcherTerminateFn = func(p int) error { got = append(got, p); return nil }
	writePidfile(t, id, pid)
	return &got, id
}

func TestKillRouterWatcher_SeamIdentityGate(t *testing.T) {
	cases := []struct {
		name string
		pid  int
		cmd  func(id string) string
		ours bool
		want bool
	}{
		{"match, ours", 4242, func(id string) string { return "/x/sirsi thread watch-router --thread " + id }, true, true},
		{"match with = form", 4242, func(id string) string { return "sirsi thread watch-router --thread=" + id }, true, true},
		{"match but another user's", 4242, func(id string) string { return "sirsi thread watch-router --thread " + id }, false, false},
		{"match, empty command (unreadable)", 4242, func(string) string { return "" }, true, false},
		{"pid 0", 0, func(id string) string { return "sirsi thread watch-router --thread " + id }, true, false},
		{"pid 1", 1, func(id string) string { return "sirsi thread watch-router --thread " + id }, true, false},
		{"pid negative", -1, func(id string) string { return "sirsi thread watch-router --thread " + id }, true, false},
		{"our own pid", os.Getpid(), func(id string) string { return "sirsi thread watch-router --thread " + id }, true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			id := watcherThread("seam")
			sent, id := seamWatcher(t, tc.pid, tc.cmd(id), tc.ours)
			killRouterWatcher(id)
			if got := len(*sent) == 1; got != tc.want {
				t.Fatalf("signaled=%v want %v (sent %v)", *sent, tc.want, strconv.Itoa(tc.pid))
			}
		})
	}
}
