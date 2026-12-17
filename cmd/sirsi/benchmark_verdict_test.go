package main

import (
	"errors"
	"strings"
	"testing"
)

func hashes(vals ...byte) [][32]byte {
	out := make([][32]byte, len(vals))
	for i, v := range vals {
		out[i][0] = v
	}
	return out
}

func TestVerifyHashes(t *testing.T) {
	tests := []struct {
		name    string
		got     [][32]byte
		want    [][32]byte
		ok      bool
		contain string
	}{
		{"match", hashes(1, 2, 3), hashes(1, 2, 3), true, "✓ match"},
		{"wrong hash", hashes(1, 9, 3), hashes(1, 2, 3), false, "mismatch at block 1"},
		{"short count", hashes(1, 2), hashes(1, 2, 3), false, "2 hashes, want 3"},
		{"long count", hashes(1, 2, 3, 4), hashes(1, 2, 3), false, "4 hashes, want 3"},
		{"nil result", nil, hashes(1), false, "0 hashes, want 1"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cell, ok := verifyHashes(tc.got, tc.want)
			if ok != tc.ok || !strings.Contains(cell, tc.contain) {
				t.Fatalf("verifyHashes = (%q, %v), want ok=%v containing %q", cell, ok, tc.ok, tc.contain)
			}
		})
	}
}

func TestMetalVerdict(t *testing.T) {
	want := hashes(1, 2, 3)
	boom := errors.New("boom")
	tests := []struct {
		name     string
		deviceOK bool
		err      error
		got      [][32]byte
		ran, ok  bool
		verify   string
		engine   string
	}{
		{"match", true, nil, hashes(1, 2, 3), true, true, "✓ match", "metal-gpu"},
		{"wrong hash", true, nil, hashes(1, 2, 4), true, false, "✗ mismatch", "metal-gpu"},
		{"short count", true, nil, hashes(1, 2), true, false, "✗ mismatch", "metal-gpu"},
		{"long count", true, nil, hashes(1, 2, 3, 4), true, false, "✗ mismatch", "metal-gpu"},
		{"run failed", true, boom, nil, false, false, "✗ failed", "failed: boom"},
		{"unavailable is not a failure", false, nil, nil, false, true, "— not run", "unavailable"},
		{"unavailable ignores stale hashes", false, nil, want, false, true, "— not run", "unavailable"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			engine, verify, ran, ok := metalVerdict(tc.deviceOK, tc.err, tc.got, want)
			if ran != tc.ran || ok != tc.ok || !strings.Contains(verify, tc.verify) || !strings.Contains(engine, tc.engine) {
				t.Fatalf("metalVerdict = (%q, %q, ran=%v, ok=%v), want ran=%v ok=%v verify~%q engine~%q",
					engine, verify, ran, ok, tc.ran, tc.ok, tc.verify, tc.engine)
			}
		})
	}
}

func TestValidateBenchFlags(t *testing.T) {
	tests := []struct {
		name         string
		blocks, size int
		wantErr      string
	}{
		{"defaults", 1000, 4096, ""},
		{"one by one", 1, 1, ""},
		{"zero blocks", 0, 4096, "--blocks"},
		{"negative blocks", -5, 4096, "--blocks"},
		{"zero size", 10, 0, "--size"},
		{"negative size", 10, -1, "--size"},
		{"too big", 1 << 20, 1 << 20, "exceeds"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := validateBenchFlags(tc.blocks, tc.size)
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("unexpected error: %v", err)
			case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
				t.Fatalf("error = %v, want containing %q", err, tc.wantErr)
			}
		})
	}
}

func TestClassifierLabel(t *testing.T) {
	if got := classifierLabel(nil); got != "none served" {
		t.Fatalf("empty = %q", got)
	}
	if got := classifierLabel(map[string]int{"spotlight": 100}); strings.Contains(got, "ANE") {
		t.Fatalf("non-CoreML backend must not mention ANE: %q", got)
	}
	got := classifierLabel(map[string]int{"coreml-ane": 90, "spotlight": 10})
	if !strings.Contains(got, "ANE placement unverified") || !strings.Contains(got, "spotlight ×10") {
		t.Fatalf("mixed = %q", got)
	}
}

func TestBenchRateZeroDuration(t *testing.T) {
	if r := benchRate(1<<20, 0); r <= 0 {
		t.Fatalf("zero duration rate = %v, want finite positive", r)
	}
}

func TestBenchError(t *testing.T) {
	if err := benchError(nil); err != nil {
		t.Fatalf("no failures must return nil, got %v", err)
	}
	err := benchError([]string{"CPU parallel: ✗ mismatch at block 1", "Metal GPU: ✗ failed"})
	if err == nil || !strings.Contains(err.Error(), "block 1") || !strings.Contains(err.Error(), "Metal GPU") {
		t.Fatalf("error = %v", err)
	}
}

func TestRunBenchmarkRefusesBadFlags(t *testing.T) {
	oldB, oldS := benchBlocks, benchSize
	defer func() { benchBlocks, benchSize = oldB, oldS }()
	benchBlocks, benchSize = 0, 4096
	if err := runBenchmark(benchmarkCmd, nil); err == nil || !strings.Contains(err.Error(), "--blocks") {
		t.Fatalf("--blocks 0 error = %v", err)
	}
}
