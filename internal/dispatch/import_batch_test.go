package dispatch

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

func TestRetainImportBatchCreateOnly(t *testing.T) {
	home := t.TempDir()
	id := "abcdefabcdefabcdefabcdefabcdefab"
	authority := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	items := []routerstore.Item{{ID: "one", Instructions: "private body"}}
	path, err := RetainImportBatch(home, id, authority, items)
	if err != nil {
		t.Fatal(err)
	}
	gotAuthority, got, err := LoadImportBatch(home, id)
	if err != nil || gotAuthority != authority || len(got) != 1 || got[0] != items[0] {
		t.Fatalf("snapshot=%+v err=%v", got, err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("marker mode=%v err=%v", info, err)
	}
	if _, err := RetainImportBatch(home, id, authority, items); err == nil {
		t.Fatal("existing snapshot was replaced")
	}
	if _, err := RetainImportBatch(home, "../not-a-batch", authority, items); err == nil {
		t.Fatal("invalid ID accepted")
	}
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var replacement retainedImportBatch
	if err := json.Unmarshal(original, &replacement); err != nil {
		t.Fatal(err)
	}
	replacement.Items[0].Instructions = "changed body"
	changed, err := json.Marshal(replacement)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, changed, 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadImportBatch(home, id); err == nil {
		t.Fatal("valid but modified snapshot passed its retained commitment")
	}
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, "not-a-batch")); !os.IsNotExist(err) {
		t.Fatalf("unexpected path: %v", err)
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadImportBatch(home, id); err == nil {
		t.Fatal("non-private snapshot accepted")
	}
}
