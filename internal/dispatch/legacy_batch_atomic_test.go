//go:build !windows

package dispatch

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/SirsiMaster/sirsi-pantheon/internal/routerstore"
)

func TestAtomicLegacyBatchCreateOnlyAndReadback(t *testing.T) {
	home := t.TempDir()
	id, authority := strings.Repeat("a", 32), strings.Repeat("b", 32)
	items := []routerstore.Item{{ID: "fixture", Status: "open", Instructions: "private"}}
	path, err := RetainAtomicLegacyBatch(home, id, authority, items)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
		t.Fatalf("file: %v %v", info, err)
	}
	gotAuthority, got, err := LoadAtomicLegacyBatch(home, id)
	if err != nil || gotAuthority != authority || !reflect.DeepEqual(got, items) {
		t.Fatalf("readback: %s %+v %v", gotAuthority, got, err)
	}
	if duplicatePath, err := RetainAtomicLegacyBatch(home, id, authority, []routerstore.Item{{ID: "different"}}); err == nil || duplicatePath != path {
		t.Fatalf("duplicate publication: path=%q err=%v", duplicatePath, err)
	}
	gotAuthority, got, err = LoadAtomicLegacyBatch(home, id)
	if err != nil || gotAuthority != authority || !reflect.DeepEqual(got, items) {
		t.Fatalf("duplicate replaced original: %s %+v %v", gotAuthority, got, err)
	}
}

func TestAtomicLegacyBatchConcurrentCreateOnly(t *testing.T) {
	home := t.TempDir()
	id, authority := strings.Repeat("a", 32), strings.Repeat("b", 32)
	start := make(chan struct{})
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	for _, value := range []string{"first", "second"} {
		wg.Add(1)
		go func(value string) {
			defer wg.Done()
			<-start
			_, err := RetainAtomicLegacyBatch(home, id, authority, []routerstore.Item{{ID: value}})
			errs <- err
		}(value)
	}
	close(start)
	wg.Wait()
	close(errs)
	successes := 0
	for err := range errs {
		if err == nil {
			successes++
		}
	}
	if successes != 1 {
		t.Fatalf("successful publications: %d", successes)
	}
	_, items, err := LoadAtomicLegacyBatch(home, id)
	if err != nil || len(items) != 1 || (items[0].ID != "first" && items[0].ID != "second") {
		t.Fatalf("readback: %+v %v", items, err)
	}
}

func TestAtomicLegacyBatchInterruptedPublication(t *testing.T) {
	for _, boundary := range []string{"stage", "link", "sync"} {
		t.Run(boundary, func(t *testing.T) {
			home := t.TempDir()
			id, authority := strings.Repeat("a", 32), strings.Repeat("b", 32)
			sentinel := errors.New("fixture interruption")
			hooks := legacyBatchHooks{}
			switch boundary {
			case "stage":
				hooks.afterStage = func() error { return sentinel }
			case "link":
				hooks.afterLink = func() error { return sentinel }
			case "sync":
				hooks.syncDirectory = func(*os.File) error { return sentinel }
			}
			path, err := retainAtomicLegacyBatch(home, id, authority, []routerstore.Item{{ID: "fixture"}}, hooks)
			if !errors.Is(err, sentinel) {
				t.Fatalf("result: %q %v", path, err)
			}
			_, items, readErr := LoadAtomicLegacyBatch(home, id)
			if boundary == "stage" {
				if path != "" || readErr == nil {
					t.Fatalf("unpublished stage visible: %q %v", path, readErr)
				}
			} else if path == "" || readErr != nil || len(items) != 1 || items[0].ID != "fixture" {
				t.Fatalf("published outcome must be reconciled: %q %+v %v", path, items, readErr)
			}
		})
	}
}

func TestAtomicLegacyBatchRejectsDirectoryReplacement(t *testing.T) {
	home := t.TempDir()
	id, authority := strings.Repeat("a", 32), strings.Repeat("b", 32)
	hooks := legacyBatchHooks{afterLink: func() error {
		path := filepath.Join(home, importBatchDir)
		if err := os.Rename(path, path+"-moved"); err != nil {
			return err
		}
		return os.Mkdir(path, 0700)
	}}
	if _, err := retainAtomicLegacyBatch(home, id, authority, nil, hooks); err == nil {
		t.Fatal("replaced directory accepted")
	}
	if _, _, err := LoadAtomicLegacyBatch(home, id); err == nil {
		t.Fatal("replacement exposed a valid batch")
	}
}

func TestAtomicLegacyBatchRejectsFinalReplacementAfterSync(t *testing.T) {
	home := t.TempDir()
	id, authority := strings.Repeat("a", 32), strings.Repeat("b", 32)
	path := filepath.Join(home, importBatchDir, id+".v3")
	hooks := legacyBatchHooks{afterSync: func() error {
		if err := os.Rename(path, path+".moved"); err != nil {
			return err
		}
		return os.WriteFile(path, []byte("replacement"), 0600)
	}}
	if _, err := retainAtomicLegacyBatch(home, id, authority, nil, hooks); err == nil {
		t.Fatal("replaced final entry accepted")
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "replacement" {
		t.Fatalf("replacement changed: %q %v", data, err)
	}
}

func TestAtomicLegacyBatchRejectsSharedDirectory(t *testing.T) {
	home := t.TempDir()
	id, authority := strings.Repeat("a", 32), strings.Repeat("b", 32)
	dir := filepath.Join(home, importBatchDir)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0777); err != nil {
		t.Fatal(err)
	}
	if _, err := RetainAtomicLegacyBatch(home, id, authority, nil); err == nil {
		t.Fatal("shared directory accepted")
	}
}

func TestAtomicLegacyBatchPayloadLimit(t *testing.T) {
	home := t.TempDir()
	id, authority := strings.Repeat("a", 32), strings.Repeat("b", 32)
	items := []routerstore.Item{{ID: "fixture", Instructions: "data"}}
	payload, err := json.Marshal(retainedImportBatch{Version: 3, BatchID: id, AuthorityID: authority, Items: items})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := retainAtomicLegacyBatch(home, id, authority, items, legacyBatchHooks{maxPayloadBytes: len(payload) - 1}); err == nil {
		t.Fatal("over-limit write accepted")
	}
	if _, err := retainAtomicLegacyBatch(home, id, authority, items, legacyBatchHooks{maxPayloadBytes: len(payload)}); err != nil {
		t.Fatalf("exact limit: %v", err)
	}
	if _, _, err := loadAtomicLegacyBatch(home, id, len(payload)-1); err == nil {
		t.Fatal("over-limit read accepted")
	}
	if _, _, err := loadAtomicLegacyBatch(home, id, len(payload)); err != nil {
		t.Fatalf("exact-limit read: %v", err)
	}
}

func TestAtomicLegacyBatchRejectsAmbiguousJSON(t *testing.T) {
	for _, raw := range []string{
		`{"a":1,"a":2}`,
		`{"payload":{"items":[{"id":"first","id":"second"}]}}`,
		`{"payload":{"items":[{"ID":"first","id":"second"}]}}`,
		`{"Σ":1,"ς":2}`,
		`{"a":1} {}`,
	} {
		if err := validateLegacyBatchJSON([]byte(raw)); err == nil {
			t.Fatalf("ambiguous JSON accepted: %s", raw)
		}
	}
	if err := validateLegacyBatchJSON([]byte(`{"payload":{"items":[{"id":"one"}]}}`)); err != nil {
		t.Fatal(err)
	}
}

func TestAtomicLegacyBatchRejectsDamageAndIncompleteStage(t *testing.T) {
	home := t.TempDir()
	id, authority := strings.Repeat("a", 32), strings.Repeat("b", 32)
	dir := filepath.Join(home, importBatchDir)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".stage-incomplete"), []byte(`{"payload":`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadAtomicLegacyBatch(home, id); err == nil {
		t.Fatal("incomplete staging file treated as published")
	}
	path, err := RetainAtomicLegacyBatch(home, id, authority, []routerstore.Item{{ID: "fixture"}})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	raw = []byte(strings.Replace(string(raw), "fixture", "changed", 1))
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadAtomicLegacyBatch(home, id); err == nil {
		t.Fatal("damaged snapshot accepted")
	}
}

func TestAtomicLegacyBatchDoesNotReplaceSymlink(t *testing.T) {
	home := t.TempDir()
	id, authority := strings.Repeat("a", 32), strings.Repeat("b", 32)
	dir := filepath.Join(home, importBatchDir)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(home, "keep")
	if err := os.WriteFile(target, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, id+".v3")); err != nil {
		t.Fatal(err)
	}
	if _, err := RetainAtomicLegacyBatch(home, id, authority, nil); err == nil {
		t.Fatal("existing symlink replaced")
	}
	data, err := os.ReadFile(target)
	if err != nil || string(data) != "keep" {
		t.Fatalf("target changed: %q %v", data, err)
	}
	if _, _, err := LoadAtomicLegacyBatch(home, id); err == nil {
		t.Fatal("symlink accepted for read")
	}
}
