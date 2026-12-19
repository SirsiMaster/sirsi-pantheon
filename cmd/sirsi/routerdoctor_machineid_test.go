package main

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type fakeMachineIDProbe struct {
	adopted *bool
	err     error
}

func (f fakeMachineIDProbe) TokenMachineIDAdopted(context.Context) (*bool, error) {
	return f.adopted, f.err
}

func TestRouterMachineIDWarning(t *testing.T) {
	yes, no := true, false
	cases := []struct {
		name string
		p    fakeMachineIDProbe
		want bool
	}{
		{"not adopted: finding", fakeMachineIDProbe{adopted: &no}, true},
		{"adopted: none", fakeMachineIDProbe{adopted: &yes}, false},
		{"old service (no answer): none", fakeMachineIDProbe{}, false},
		{"unreachable: none, never fails the doctor", fakeMachineIDProbe{err: errors.New("dial tcp: refused")}, false},
	}
	for _, c := range cases {
		got := routerMachineIDWarning(context.Background(), c.p)
		if (got != "") != c.want {
			t.Errorf("%s: warning=%q, want present=%v", c.name, got, c.want)
		}
		if c.want && !strings.Contains(got, "sirsi thread adopt") {
			t.Errorf("%s: finding must name the fix: %q", c.name, got)
		}
	}
}
