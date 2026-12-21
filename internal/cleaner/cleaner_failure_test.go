package cleaner

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/platform"
)

// CleanFile + DeleteFile are the last-line deletion engine; Rule A16 requires
// their FAILURE path be tested. The existing tests used a Mock whose MoveToTrash
// always succeeded, so the "trash failed" branch was never exercised, and
// DeleteFile(useTrash=true) was never tested at all. Mock trash error-injection
// closes both gaps.

func TestCleanFile_TrashFailureSurfacedAndNotRecorded(t *testing.T) {
	platform.Set(&platform.Mock{TrashErr: errors.New("trash unavailable")})
	defer platform.Reset()

	dir := t.TempDir()
	fp := filepath.Join(dir, "f.txt")
	if err := os.WriteFile(fp, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	log := &DecisionLog{SessionID: "t", path: filepath.Join(dir, "d.json")}

	if _, err := CleanFile(fp, false, "reason", "g", "h", log); err == nil {
		t.Fatal("CleanFile must surface the MoveToTrash error")
	}
	// A failed trash must NOT be recorded as a successful 'trash' decision —
	// the ledger would otherwise claim the file was reversibly removed when it
	// is still in place.
	for _, d := range log.Decisions {
		if d.Action == "trash" {
			t.Fatalf("a failed trash must not record a 'trash' decision: %+v", d)
		}
	}
}

func TestDeleteFile_TrashFailureReturnsError(t *testing.T) {
	platform.Set(&platform.Mock{TrashErr: errors.New("trash unavailable")})
	defer platform.Reset()

	dir := t.TempDir()
	fp := filepath.Join(dir, "f.txt")
	if err := os.WriteFile(fp, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := DeleteFile(fp, false, true); err == nil { // useTrash=true
		t.Fatal("DeleteFile(useTrash) must surface the trash error")
	}
}

func TestDeleteFile_TrashUnavailablePreservesTargets(t *testing.T) {
	platform.Set(&platform.Mock{NoTrash: true})
	defer platform.Reset()
	root := t.TempDir()
	file := filepath.Join(root, "file.txt")
	dir := filepath.Join(root, "directory")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{file, filepath.Join(dir, "child.txt")} {
		if err := os.WriteFile(path, []byte("preserve"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, target := range []string{file, dir} {
		size, err := DeleteFile(target, false, true)
		if err == nil || !strings.Contains(err.Error(), "platform does not support trash") || size != 0 {
			t.Errorf("DeleteFile(%q) = %d, %v; want unsupported-trash error and zero bytes", target, size, err)
		}
	}
	for _, path := range []string{file, filepath.Join(dir, "child.txt")} {
		if got, err := os.ReadFile(path); err != nil || string(got) != "preserve" {
			t.Errorf("target %q changed: %q, %v", path, got, err)
		}
	}
}

func TestDeleteFile_TrashSuccess(t *testing.T) {
	m := &platform.Mock{}
	platform.Set(m)
	defer platform.Reset()

	dir := t.TempDir()
	fp := filepath.Join(dir, "f.txt")
	if err := os.WriteFile(fp, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	size, err := DeleteFile(fp, false, true) // useTrash=true, never covered before
	if err != nil {
		t.Fatalf("trash delete should succeed: %v", err)
	}
	if size <= 0 {
		t.Errorf("expected positive freed size, got %d", size)
	}
	if len(m.TrashCalls) != 1 || m.TrashCalls[0] != fp {
		t.Fatalf("file should have been moved to trash, got %v", m.TrashCalls)
	}
}
