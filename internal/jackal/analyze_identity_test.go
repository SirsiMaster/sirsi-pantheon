//go:build darwin || linux

package jackal

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAnalyzeSnapshotRootIdentity(t *testing.T) {
	identity := func(context.Context) string { return "fixture-machine" }
	scan := func(root string) *AnalyzeResult {
		t.Helper()
		v, err := analyzeWithDependencies(context.Background(), root, 0, nil, os.ReadDir, filepath.WalkDir, identity)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	root := t.TempDir()
	a, b, other := scan(root), scan(root), scan(t.TempDir())
	if !a.DeviceBoundaryChecked {
		t.Skip("filesystem identity unavailable")
	}
	if a.SnapshotVersion != 1 || len(a.RootIdentity) != 64 || a.RootIdentity != b.RootIdentity || a.RootIdentity == other.RootIdentity {
		t.Fatalf("incorrect root fingerprints: %+v %+v %+v", a, b, other)
	}
}

func TestAnalyzeIdentityProbeHonorsCancellation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	probe := func(ctx context.Context) string { <-ctx.Done(); return "" }
	walk := func(p string, f fs.WalkDirFunc) error { return filepath.WalkDir(p, f) }
	start := time.Now()
	result, err := analyzeWithDependencies(ctx, t.TempDir(), 0, nil, os.ReadDir, walk, probe)
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > time.Second || result.RootIdentity != "" || result.ScopeComplete || result.TerminationReason == "" {
		t.Fatalf("cancellation not reported: %+v", result)
	}
}

func TestAnalyzeRefusesFingerprintForUnrepresentableScope(t *testing.T) {
	result, err := analyzeWithDependencies(context.Background(), t.TempDir(), 0, []string{string([]byte{0xff})}, os.ReadDir, filepath.WalkDir, func(context.Context) string { return "fixture-machine" })
	if err != nil {
		t.Fatal(err)
	}
	if result.RootIdentity != "" {
		t.Fatal("invalid UTF-8 scope received a fingerprint")
	}
}

func TestAnalyzeRefusesFingerprintForUnrepresentableRoot(t *testing.T) {
	root := filepath.Join(t.TempDir(), string([]byte{0xff}))
	if err := os.Mkdir(root, 0700); err != nil {
		t.Skipf("filesystem rejects non-UTF-8 name: %v", err)
	}
	result, err := analyzeWithDependencies(context.Background(), root, 0, nil, os.ReadDir, filepath.WalkDir, func(context.Context) string { return "fixture-machine" })
	if err != nil {
		t.Fatal(err)
	}
	if result.RootIdentity != "" {
		t.Fatal("invalid UTF-8 root received a fingerprint")
	}
}
