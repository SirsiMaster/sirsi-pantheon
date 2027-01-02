package router

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

// Runs the actual file sweep, legacy import, and two bounded recovery pages.
// The row's raw JSON is captured before the sweep so receipt custody is checked
// against source bytes, including fields unknown to this binary.
func TestLegacyStrayReceiptImportAndRecovery(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("SIRSI_ROUTER_STORE_WAKE", "0")
	t.Setenv("SIRSI_ROUTER_URL", "")
	t.Setenv("SIRSI_ROUTER_TOKEN", "")
	t.Setenv("SIRSI_AGENT_ID", "fixture-lane")
	t.Setenv("SIRSI_THREAD_ID", "")
	t.Setenv(routerstore.EnvCloudHost, "")
	t.Setenv(routerstore.EnvUseMachineIDHost, "")
	oldMachine := getMachineIDFn()
	setMachineIDFn(func() string { return "fixture-machine" })
	t.Cleanup(func() { setMachineIDFn(oldMachine) })
	defer perPIDProbe(t, 60000)()
	_ = captureSalvageInscriptions(t)
	root := t.TempDir()
	now := time.Now().UTC()
	anchor := fmt.Sprintf(`{"thread_id":"m-anchor","agent_id":"fixture-lane","surface":"fixture","machine_id":"fixture-machine","pid":60000,"start_time":"sig","status":"active","started_at":%q,"last_seen_at":%q}`, now.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano))
	row := func(id string, pid int) string {
		// Legacy spellings can contain redundant fractional zeros; preserve
		// the exact bytes in the receipt without rejecting a valid mutation.
		oldStamp := now.Add(-time.Hour).Truncate(time.Second).Format("2006-01-02T15:04:05.000000000Z07:00")
		return fmt.Sprintf(`{ "thread_id" : %q, "agent_id":"fixture-lane", "surface":"fixture", "machine_id":"fixture-machine", "pid":%d, "start_time":"sig", "status":"active", "started_at":%q, "last_seen_at":%q, "current_item":"owned-item", "future_top":{"keep":17}, "lane":{"future_nested":{"keep":true}} }`, id, pid, oldStamp, oldStamp)
	}
	original := []byte(fmt.Sprintf(`{"future_registry":{"preserve":true},"threads":{"a-stray":%s,"m-anchor":%s,"z-stray":%s}}`, row("a-stray", 60001), anchor, row("z-stray", 60002)))
	if err := os.WriteFile(filepath.Join(root, "threads.json"), original, 0600); err != nil {
		t.Fatal(err)
	}
	var before struct {
		Threads map[string]json.RawMessage `json:"threads"`
	}
	if err := json.Unmarshal(original, &before); err != nil {
		t.Fatal(err)
	}
	retired, err := ReapStrayThreads(root)
	if err != nil || len(retired) != 2 {
		t.Fatalf("file sweep: %+v %v", retired, err)
	}
	saved, err := os.ReadFile(filepath.Join(root, "threads.json"))
	if err != nil {
		t.Fatal(err)
	}
	var after struct {
		Threads map[string]json.RawMessage `json:"threads"`
		Future  map[string]any             `json:"future_registry"`
	}
	if err := json.Unmarshal(saved, &after); err != nil {
		t.Fatal(err)
	}
	if after.Future["preserve"] != true {
		t.Error("file sweep lost unknown registry field")
	}
	for _, id := range []string{"a-stray", "z-stray"} {
		var raw map[string]json.RawMessage
		var thread Thread
		if err := json.Unmarshal(after.Threads[id], &raw); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(after.Threads[id], &thread); err != nil {
			t.Fatal(err)
		}
		if raw["future_top"] == nil || !bytes.Contains(raw["lane"], []byte(`"future_nested"`)) {
			t.Errorf("file sweep lost unknown row fields: %s", id)
		}
		if thread.RetirementReceipt == nil || thread.RetirementReceipt.Observed == nil || !bytes.Equal(thread.RetirementReceipt.Before, before.Threads[id]) {
			t.Errorf("receipt does not preserve observed source bytes: %s", id)
		}
	}
	db := filepath.Join(t.TempDir(), "fixture.db")
	t.Setenv("SIRSI_ROUTER_STORE_WAKE", "1")
	t.Setenv("SIRSI_ROUTER_DB", db)
	store, err := routerstore.OpenPath(db)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := routerstore.PrepareRetirementDiscoveryIndex(store); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadThreadRegistry(root); err != nil {
		t.Fatalf("legacy import: %v", err)
	}
	for _, id := range []string{"a-stray", "z-stray"} {
		imported, err := store.GetThreadRecord(id)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(imported.Payload, &fields); err != nil {
			t.Fatal(err)
		}
		if fields["future_top"] == nil || !bytes.Contains(fields["lane"], []byte(`"future_nested"`)) {
			t.Errorf("import lost unknown row fields: %s", id)
		}
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	first, err := RecoverRetirementReceiptPage(root, "fixture-lane", "", dir, 1)
	if err != nil {
		t.Fatalf("first recovery page blocks subsequent receipts: %+v %v", first, err)
	}
	if len(first.Checked) != 1 || first.Checked[0] != "a-stray" || first.Next != "a-stray" {
		t.Fatalf("first page: %+v", first)
	}
	second, err := RecoverRetirementReceiptPage(root, "fixture-lane", first.Next, dir, 1)
	if err != nil || len(second.Checked) != 1 || second.Checked[0] != "z-stray" {
		t.Fatalf("second page: %+v %v", second, err)
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 2 {
		t.Fatalf("publication count: %v %v", files, err)
	}
	seen := map[string]bool{}
	for _, file := range files {
		content, err := os.ReadFile(filepath.Join(dir, file.Name()))
		if err != nil {
			t.Fatal(err)
		}
		var published RetiredThreadReceipt
		if err := json.Unmarshal(content, &published); err != nil {
			t.Fatal(err)
		}
		if published.Receipt.Source != "legacy-file" || published.Receipt.Observed == nil || !bytes.Equal(published.Receipt.Before, before.Threads[published.ThreadID]) {
			t.Fatalf("published receipt lost exact legacy observation: %+v", published)
		}
		seen[published.ThreadID] = true
	}
	if !seen["a-stray"] || !seen["z-stray"] {
		t.Fatalf("missing publications: %v", seen)
	}
}

func TestLegacySaveRefusesUnknownNestedReplacement(t *testing.T) {
	t.Setenv("SIRSI_ROUTER_STORE_WAKE", "0")
	root := t.TempDir()
	original := []byte(`{"threads":{"one":{"thread_id":"one","agent_id":"fixture-lane","surface":"fixture","status":"active","started_at":"2026-12-01T00:00:00Z","last_seen_at":"2026-12-01T00:00:00Z","lane":{"last_outcome":"old","future_nested":{"keep":true}}}}}`)
	path := filepath.Join(root, "threads.json")
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	registry, err := LoadThreadRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	registry.Threads["one"].Lane.LastOutcome = "changed"
	if err := SaveThreadRegistry(root, registry); err == nil {
		t.Fatal("unknown nested fields could be discarded")
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, original) {
		t.Fatalf("refusal changed the file: %v", err)
	}
}

func TestLegacySaveRejectsAmbiguousThreadKeys(t *testing.T) {
	t.Setenv("SIRSI_ROUTER_STORE_WAKE", "0")
	root := t.TempDir()
	original := []byte(`{"threads":{"one":{"thread_id":"one","agent_id":"fixture-lane","Status":"active","status":"active","started_at":"2026-12-01T00:00:00Z","last_seen_at":"2026-12-01T00:00:00Z"}}}`)
	path := filepath.Join(root, "threads.json")
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	registry, err := LoadThreadRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := SaveThreadRegistry(root, registry); err == nil {
		t.Fatal("case-ambiguous keys were accepted")
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, original) {
		t.Fatalf("refusal changed original file: %v", err)
	}
}

func TestLegacyImportRejectsAmbiguousRegistry(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("SIRSI_ROUTER_STORE_WAKE", "1")
	t.Setenv("SIRSI_ROUTER_URL", "")
	t.Setenv("SIRSI_AGENT_ID", "fixture-lane")
	root := t.TempDir()
	original := []byte(`{"threads":{},"Threads":{"one":{"thread_id":"one"}}}`)
	if err := os.WriteFile(filepath.Join(root, "threads.json"), original, 0600); err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(t.TempDir(), "fixture.db")
	t.Setenv("SIRSI_ROUTER_DB", db)
	if _, err := LoadThreadRegistry(root); err == nil {
		t.Fatal("ambiguous legacy file was silently skipped")
	}
	store, err := routerstore.OpenPath(db)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	rows, err := store.ListThreads()
	if err != nil || len(rows) != 0 {
		t.Fatalf("ambiguous import changed store: %+v %v", rows, err)
	}
	got, err := os.ReadFile(filepath.Join(root, "threads.json"))
	if err != nil || !bytes.Equal(got, original) {
		t.Fatalf("ambiguous import changed file: %v", err)
	}
}

func TestLegacySaveAllowsKnownNestedReplacement(t *testing.T) {
	t.Setenv("SIRSI_ROUTER_STORE_WAKE", "0")
	root := t.TempDir()
	original := []byte(`{"threads":{"one":{"thread_id":"one","agent_id":"fixture-lane","surface":"fixture","status":"active","started_at":"2026-12-01T00:00:00Z","last_seen_at":"2026-12-01T00:00:00Z","lane":{"consumer_declared":false,"last_outcome":"old"}}}}`)
	path := filepath.Join(root, "threads.json")
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	registry, err := LoadThreadRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	registry.Threads["one"].Lane.LastOutcome = "changed"
	if err := SaveThreadRegistry(root, registry); err != nil {
		t.Fatalf("recognized nested update refused: %v", err)
	}
	got, err := LoadThreadRegistry(root)
	if err != nil || got.Threads["one"].Lane.LastOutcome != "changed" {
		t.Fatalf("update did not persist: %+v %v", got, err)
	}
}

func TestLegacyDuplicateKeysRefuseSweepAndImport(t *testing.T) {
	for _, tc := range []struct{ name, source string }{
		{"envelope", `{"future":1,"future":2,"threads":{}}`},
		{"duplicate-row", `{"threads":{"one":{"thread_id":"one"},"one":{"thread_id":"one"}}}`},
		{"nested-row", `{"threads":{"one":{"thread_id":"one","lane":{"future":{"first":1},"future":{"second":2}}}}}`},
		{"escaped-key-in-array", `{"threads":{"one":{"thread_id":"one","future":[{"a":1,"\u0061":2}]}}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("SIRSI_ROUTER_URL", "")
			t.Setenv("SIRSI_ROUTER_TOKEN", "")
			t.Setenv("SIRSI_ROUTER_STORE_WAKE", "0")
			root := t.TempDir()
			path := filepath.Join(root, "threads.json")
			original := []byte(tc.source)
			if err := os.WriteFile(path, original, 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := ReapStrayThreads(root); err == nil || !strings.Contains(err.Error(), "duplicate JSON object key") {
				t.Errorf("sweep did not reject duplicate keys: %v", err)
			}
			if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, original) {
				t.Fatalf("sweep changed file: %v", err)
			}
			db := filepath.Join(t.TempDir(), "fixture.db")
			t.Setenv("SIRSI_ROUTER_STORE_WAKE", "1")
			t.Setenv("SIRSI_ROUTER_DB", db)
			store, err := routerstore.OpenPath(db)
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			if _, err := loadThreadRegistryStoreContextWithImport(context.Background(), root, store, true); err == nil || !strings.Contains(err.Error(), "duplicate JSON object key") {
				t.Errorf("import did not reject duplicate keys: %v", err)
			}
			rows, err := store.ListThreads()
			if err != nil || len(rows) != 0 {
				t.Fatalf("import changed store: %+v %v", rows, err)
			}
			if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, original) {
				t.Fatalf("import changed file: %v", err)
			}
		})
	}
}

func TestLegacySavePreservesExistingPermissions(t *testing.T) {
	t.Setenv("SIRSI_ROUTER_STORE_WAKE", "0")
	for _, tc := range []struct{ before, after os.FileMode }{{0600, 0600}, {0400, 0400}, {0644, 0644}, {0640, 0640}, {0664, 0664}} {
		t.Run(fmt.Sprintf("%04o", tc.before), func(t *testing.T) {
			root := t.TempDir()
			if err := os.Chmod(root, 0755); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(root, "threads.json")
			if err := os.WriteFile(path, []byte(`{"threads":{}}`), tc.before); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(path, tc.before); err != nil {
				t.Fatal(err)
			}
			before, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			reg, err := LoadThreadRegistry(root)
			if err != nil {
				t.Fatal(err)
			}
			if err := SaveThreadRegistry(root, reg); err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode().Perm() != tc.after {
				t.Fatalf("mode = %04o, want %04o", info.Mode().Perm(), tc.after)
			}
			oldStat := before.Sys().(*syscall.Stat_t)
			newStat := info.Sys().(*syscall.Stat_t)
			if oldStat.Uid != newStat.Uid || oldStat.Gid != newStat.Gid {
				t.Fatalf("owner/group changed: %d:%d to %d:%d", oldStat.Uid, oldStat.Gid, newStat.Uid, newStat.Gid)
			}
		})
	}
}

func TestLegacySavePreservesDifferentFileGroup(t *testing.T) {
	t.Setenv("SIRSI_ROUTER_STORE_WAKE", "0")
	root := t.TempDir()
	path := filepath.Join(root, "threads.json")
	if err := os.WriteFile(path, []byte(`{"threads":{}}`), 0600); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	initial := before.Sys().(*syscall.Stat_t)
	groups, err := os.Getgroups()
	if err != nil {
		t.Fatal(err)
	}
	var selected int = -1
	for _, group := range groups {
		if uint32(group) != initial.Gid && os.Chown(path, -1, group) == nil {
			selected = group
			break
		}
	}
	if selected < 0 {
		t.Skip("no permitted alternate group for disposable file")
	}
	if err := os.Chmod(path, 0640); err != nil {
		t.Fatal(err)
	}
	reg, err := LoadThreadRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := SaveThreadRegistry(root, reg); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	actual := info.Sys().(*syscall.Stat_t)
	if actual.Uid != initial.Uid || int(actual.Gid) != selected || info.Mode().Perm() != 0640 {
		t.Fatalf("mode or ownership changed: %04o %d:%d, want 0640 %d:%d", info.Mode().Perm(), actual.Uid, actual.Gid, initial.Uid, selected)
	}
}

func TestLegacySaveNewFileIsPrivate(t *testing.T) {
	t.Setenv("SIRSI_ROUTER_STORE_WAKE", "0")
	root := t.TempDir()
	if err := SaveThreadRegistry(root, &ThreadRegistry{Threads: map[string]*Thread{}}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(root, "threads.json"))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("new file mode: %v, %v", info, err)
	}
}

func TestLegacySaveRechecksStagedACLAfterWrite(t *testing.T) {
	t.Setenv("SIRSI_ROUTER_STORE_WAKE", "0")
	root := t.TempDir()
	path := filepath.Join(root, "threads.json")
	original := []byte(`{"threads":{},"future":"sensitive-fixture"}`)
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	reg, err := LoadThreadRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	stagedChecks := 0
	probe := func(f *os.File) bool {
		if !strings.HasPrefix(filepath.Base(f.Name()), ".threads.json-") {
			return legacyNoExtendedACL(f)
		}
		stagedChecks++
		info, err := f.Stat()
		if err != nil {
			t.Errorf("stat stage: %v", err)
			return false
		}
		if stagedChecks == 1 {
			if info.Size() != 0 {
				t.Errorf("pre-write check saw %d bytes", info.Size())
			}
			return true
		}
		if info.Size() == 0 {
			t.Error("post-write check saw empty stage")
		}
		return false
	}
	if err := saveLegacyThreadRegistryWithACL(root, reg, probe); err == nil || !strings.Contains(err.Error(), "temp threads.json ACL") {
		t.Fatalf("save did not refuse post-write ACL failure: %v", err)
	}
	if stagedChecks != 2 {
		t.Fatalf("staged ACL checks = %d, want 2", stagedChecks)
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, original) {
		t.Fatalf("post-write refusal changed original: %v", err)
	}
}

func TestLegacySaveRejectsNewDuplicateAfterLoad(t *testing.T) {
	t.Setenv("SIRSI_ROUTER_STORE_WAKE", "0")
	root := t.TempDir()
	path := filepath.Join(root, "threads.json")
	if err := os.WriteFile(path, []byte(`{"threads":{}}`), 0600); err != nil {
		t.Fatal(err)
	}
	reg, err := LoadThreadRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	changed := []byte(`{"threads":{},"future":{"x":1,"x":2}}`)
	if err := os.WriteFile(path, changed, 0600); err != nil {
		t.Fatal(err)
	}
	if err := SaveThreadRegistry(root, reg); err == nil || !strings.Contains(err.Error(), "duplicate JSON object key") {
		t.Fatalf("save did not reject current duplicate: %v", err)
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, changed) {
		t.Fatalf("save changed rejected file: %v", err)
	}
}

func TestLegacySaveRefusesSymlink(t *testing.T) {
	t.Setenv("SIRSI_ROUTER_STORE_WAKE", "0")
	root := t.TempDir()
	target := filepath.Join(t.TempDir(), "target.json")
	original := []byte(`{"threads":{}}`)
	if err := os.WriteFile(target, original, 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "threads.json")
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	reg, err := LoadThreadRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := SaveThreadRegistry(root, reg); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("save did not reject symlink: %v", err)
	}
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("save changed symlink: %v", err)
	}
	if got, err := os.ReadFile(target); err != nil || !bytes.Equal(got, original) {
		t.Fatalf("save changed symlink target: %v", err)
	}
}

func TestValidateLegacyJSONAllowsDistinctObjects(t *testing.T) {
	if err := validateLegacyJSON([]byte(`{"items":[{"x":1},{"x":2}],"huge":1e9999}`)); err != nil {
		t.Fatal(err)
	}
}

func TestLegacyNestedRepresentationRejectsUnknownData(t *testing.T) {
	for _, tc := range []struct {
		name, observed, known string
		want                  bool
	}{
		{"missing-default", `{"state":"old"}`, `{"state":"old","count":0}`, true},
		{"unknown-nested", `{"state":"old","future":{"x":1}}`, `{"state":"old","count":0}`, false},
		{"array-order", `[{"x":1},{"x":2}]`, `[{"x":2},{"x":1}]`, false},
		{"array-length", `[1,2]`, `[1,2,3]`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := representedJSONValue([]byte(tc.observed), []byte(tc.known))
			if err != nil || got != tc.want {
				t.Fatalf("represented=%v err=%v want=%v", got, err, tc.want)
			}
		})
	}
}
