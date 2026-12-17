package jackal

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"golang.org/x/text/unicode/norm"
)

type forbidInfo struct{ os.DirEntry }

func (forbidInfo) Info() (os.FileInfo, error) { panic("excluded path was inspected") }

func TestAnalyzeExclusionsAvoidMetadataAndReportScope(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"top-secret", "outer/protected", "outer/visible"} {
		if err := os.MkdirAll(filepath.Join(root, name), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name, "content"), []byte("payload"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	excludedTop := filepath.Join(root, "top-secret")
	excludedNested := filepath.Join(root, "outer/protected")
	walk := func(path string, fn fs.WalkDirFunc) error {
		if path == excludedTop {
			t.Fatal("walk invoked on excluded root")
		}
		return filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
			if p == excludedNested && d != nil {
				d = forbidInfo{d}
			}
			if filepath.Dir(p) == excludedNested {
				t.Fatal("entered excluded directory")
			}
			return fn(p, d, err)
		})
	}
	result, err := analyzeWithExclusions(context.Background(), root, 0, []string{"top-secret", "outer/protected", "outer/protected"}, os.ReadDir, walk)
	if err != nil {
		t.Fatal(err)
	}
	if result.Complete || !result.ScopeComplete || result.ExcludedCount != 2 || result.IssueCount != 0 || result.TotalSize != 7 {
		t.Fatalf("incorrect scoped result: %+v", result)
	}
	if len(result.ExcludedPaths) != 2 {
		t.Fatalf("missing requested exclusions: %+v", result.ExcludedPaths)
	}
}

func TestAnalyzeInvalidExclusionsBeforeRootAccess(t *testing.T) {
	for _, excluded := range []string{"", ".", "../outside", "/absolute", "bad\x00name"} {
		t.Run(excluded, func(t *testing.T) {
			called := false
			_, err := analyzeWithExclusions(context.Background(), filepath.Join(t.TempDir(), "missing"), 0, []string{excluded}, func(string) ([]os.DirEntry, error) { called = true; return nil, nil }, filepath.WalkDir)
			if err == nil || called {
				t.Fatalf("invalid exclusion accepted or root read: %q %v", excluded, err)
			}
		})
	}
}

func TestAnalyzeExclusionIsExact(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"a", "ab"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	result, err := AnalyzeExcluding(context.Background(), root, 0, []string{"a"})
	if err != nil {
		t.Fatal(err)
	}
	if result.ExcludedCount != 1 || result.TotalSize != 1 || len(result.Entries) != 1 || result.Entries[0].Name != "ab" {
		t.Fatalf("unexpected result: %+v", result)
	}
}

func TestAnalyzeExcludedAndIncompleteScope(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "omit"), 0700); err != nil {
		t.Fatal(err)
	}
	readPartial := func(path string) ([]os.DirEntry, error) {
		entries, err := os.ReadDir(path)
		if err != nil {
			return nil, err
		}
		return entries, os.ErrPermission
	}
	result, err := analyzeWithExclusions(context.Background(), root, 0, []string{"omit"}, readPartial, filepath.WalkDir)
	if err != nil {
		t.Fatal(err)
	}
	if result.Complete || result.ScopeComplete || result.ExcludedCount != 1 || result.IssueCount != 1 {
		t.Fatalf("unexpected result: %+v", result)
	}
}

func TestAnalyzeUnmatchedExclusionIsIncomplete(t *testing.T) {
	result, err := AnalyzeExcluding(context.Background(), t.TempDir(), 0, []string{"missing"})
	if err != nil {
		t.Fatal(err)
	}
	if result.ScopeComplete || result.Complete || result.IssueCount != 1 || result.ExcludedCount != 0 {
		t.Fatalf("unmatched exclusion not reported: %+v", result)
	}
}

func TestAnalyzeEquivalentSpellingIsOmittedAndReported(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS normalization behavior")
	}
	root := t.TempDir()
	name := "café"
	if err := os.Mkdir(filepath.Join(root, name), 0700); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	actual := entries[0].Name()
	alternate := norm.NFD.String(actual)
	if alternate == actual {
		alternate = norm.NFC.String(actual)
	}
	if alternate == actual {
		t.Fatal("fixture did not produce distinct Unicode spellings")
	}
	result, err := AnalyzeExcluding(context.Background(), root, 0, []string{alternate})
	if err != nil {
		t.Fatal(err)
	}
	if result.ScopeComplete || result.ExcludedCount != 1 || result.IssueCount != 1 || len(result.Entries) != 0 {
		t.Fatalf("equivalent name not safely omitted: %+v", result)
	}
}

func TestAnalyzeCaseCollisionWarnsWhenConservativelyOmitted(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS case matching")
	}
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "private"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "Private"), 0700); os.IsExist(err) {
		t.Skip("case-insensitive filesystem")
	} else if err != nil {
		t.Fatal(err)
	}
	result, err := AnalyzeExcluding(context.Background(), root, 0, []string{"private"})
	if err != nil {
		t.Fatal(err)
	}
	if result.ScopeComplete || result.ExcludedCount != 2 || result.IssueCount != 1 {
		t.Fatalf("case collision not reported: %+v", result)
	}
}

func TestAnalyzeOverlappingExclusionsAreCovered(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "private", "archive"), 0700); err != nil {
		t.Fatal(err)
	}
	result, err := AnalyzeExcluding(context.Background(), root, 0, []string{"private", "private/archive"})
	if err != nil {
		t.Fatal(err)
	}
	if !result.ScopeComplete || result.IssueCount != 0 || result.ExcludedCount != 1 {
		t.Fatalf("overlap not covered: %+v", result)
	}
}

func TestAnalyzeExcludedSymlinkDoesNotExcludeRealPath(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "real"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "real", "file"), []byte("visible"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real", filepath.Join(root, "alias")); err != nil {
		t.Fatal(err)
	}
	result, err := AnalyzeExcluding(context.Background(), root, 0, []string{"alias"})
	if err != nil {
		t.Fatal(err)
	}
	if !result.ScopeComplete || result.ExcludedCount != 1 || result.TotalSize != 7 {
		t.Fatalf("unexpected symlink scope: %+v", result)
	}
}

func TestAnalyzeNestedEquivalentSpellingIsOmittedAndReported(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS normalization behavior")
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "café", "résumé"), 0700); err != nil {
		t.Fatal(err)
	}
	parents, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	children, err := os.ReadDir(filepath.Join(root, parents[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	actual := filepath.Join(parents[0].Name(), children[0].Name())
	alternate := norm.NFD.String(actual)
	if alternate == actual {
		alternate = norm.NFC.String(actual)
	}
	if alternate == actual {
		t.Fatal("fixture did not produce distinct Unicode spellings")
	}
	result, err := AnalyzeExcluding(context.Background(), root, 0, []string{alternate})
	if err != nil {
		t.Fatal(err)
	}
	if result.ScopeComplete || result.ExcludedCount != 1 || result.IssueCount != 1 {
		t.Fatalf("nested alias not safely omitted: %+v", result)
	}
}

func TestAnalyzeNonDirectoryExclusionDoesNotCoverDescendants(t *testing.T) {
	for _, kind := range []string{"file", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "private")
			if kind == "file" {
				if err := os.WriteFile(path, nil, 0600); err != nil {
					t.Fatal(err)
				}
			} else if err := os.Symlink("missing", path); err != nil {
				t.Fatal(err)
			}
			result, err := AnalyzeExcluding(context.Background(), root, 0, []string{"private", "private/archive"})
			if err != nil {
				t.Fatal(err)
			}
			if result.ScopeComplete || result.IssueCount != 1 || result.ExcludedCount != 1 {
				t.Fatalf("non-directory falsely covered descendants: %+v", result)
			}
		})
	}
}
