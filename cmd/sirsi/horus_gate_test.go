package main

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestSuperviseGateEmitsOnlyOnChange(t *testing.T) {
	g := &superviseGate{}
	now := time.Now()
	var out bytes.Buffer
	block := "  • lane  UNROUTABLE pending=1 leases=0\n      inbox: a [proposal] t (2d)\n"

	_ = g.emit(&out, block, now)
	first := out.Len()
	if first == 0 {
		t.Fatal("first pass must print in full")
	}
	_ = g.emit(&out, block, now.Add(30*time.Second))
	if out.Len() != first {
		t.Fatalf("unchanged block printed: %q", out.String())
	}
	_ = g.emit(&out, block+"      inbox: b [task] u\n", now.Add(time.Minute))
	if !strings.HasSuffix(out.String(), "inbox: b [task] u\n") {
		t.Fatalf("changed block not printed: %q", out.String())
	}
}
