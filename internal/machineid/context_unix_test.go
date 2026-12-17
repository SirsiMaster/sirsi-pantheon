//go:build darwin || linux

package machineid

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestLinuxProbeContextStopsBlockedFIFO(t *testing.T) {
	p := filepath.Join(t.TempDir(), "fifo")
	if err := syscall.Mkfifo(p, 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	got := probeLinuxPathsContext(ctx, []string{p})
	if got != "" || time.Since(start) > time.Second {
		t.Fatal("blocked identity read did not stop")
	}
}

func TestLinuxProbeContextReadsBoundedFixture(t *testing.T) {
	p := filepath.Join(t.TempDir(), "id")
	if err := os.WriteFile(p, []byte("1234567890abcdef1234567890abcdef\n"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if got := probeLinuxPathsContext(ctx, []string{p}); got != "1234567890abcdef1234567890abcdef" {
		t.Fatal("fixture identity not read")
	}
}

func TestLinuxProbeContextRejectsOversizedAndMalformedInputs(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		name string
		data []byte
	}{
		{"oversized", append([]byte("1234567890abcdef1234567890abcdef"), bytes.Repeat([]byte(" "), 1<<20)...)},
		{"placeholder", []byte("uninitialized\n")},
		{"zero", []byte("00000000000000000000000000000000\n")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(dir, tc.name)
			if err := os.WriteFile(p, tc.data, 0600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			if got := probeLinuxPathsContext(ctx, []string{p}); got != "" {
				t.Fatal("invalid identity accepted")
			}
		})
	}
}
