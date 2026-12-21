package verdict

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestToolCleanerScopeIsNotAuthorizedByPathVerdict(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, ".npm")
	old := filepath.Join(root, "old")
	sibling := filepath.Join(root, "recent-protected")
	for _, path := range []string{old, sibling} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chtimes(old, now.Add(-72*time.Hour), now.Add(-72*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(sibling, now, now); err != nil {
		t.Fatal(err)
	}
	p := fakeProbe()
	p.Home = home
	p.NewestWrite = func(path string, _ int) (time.Time, error) {
		info, err := os.Stat(path)
		if err != nil {
			return time.Time{}, err
		}
		return info.ModTime(), nil
	}
	p.Contains = func(path string) error {
		if path == root || path == sibling {
			return errors.New("protected sibling")
		}
		return nil
	}
	s := authorized("~/.npm/old")
	for _, tc := range []struct {
		path   string
		action Action
	}{{old, Go}, {root, NoGo}, {sibling, NoGo}} {
		v := Weigh(tc.path, s, p, false)
		if v.Action != tc.action || v.Native != "" || !strings.Contains(v.Advisory, "scope is unverified") {
			t.Fatalf("%s: %+v", tc.path, v)
		}
	}
	raw, err := json.Marshal(Weigh(old, s, p, false))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "npm cache clean") || !strings.Contains(string(raw), `"advisory"`) {
		t.Fatalf("JSON: %s", raw)
	}
	// Even an authorized exact root cannot establish the configured tool scope.
	p.Contains = func(string) error { return nil }
	p.NewestWrite = func(string, int) (time.Time, error) { return now.Add(-72 * time.Hour), nil }
	v := Weigh(root, authorized("~/.npm"), p, false)
	if v.Action != Go || v.Native != "" || v.Advisory == "" {
		t.Fatalf("root: %+v", v)
	}
	// An alias to a tool cache receives the same warning as its resolved path.
	alias := filepath.Join(home, "cache-alias")
	p.Resolve = func(string) (string, error) { return old, nil }
	v = Weigh(alias, authorized("~/cache-alias"), p, false)
	if v.Action != Go || v.Native != "" || !strings.Contains(v.Advisory, "scope is unverified") {
		t.Fatalf("alias: %+v", v)
	}
	p.Running = func(string) bool { return true }
	if v = Weigh(alias, authorized("~/cache-alias"), p, false); v.Action != Defer {
		t.Fatalf("busy aliased tool was not deferred: %+v", v)
	}
	p.Running = func(string) bool { return false }
	p.Resolve = func(path string) (string, error) { return path, nil }
	// Ordinary paths retain their existing exact-path behavior and no tool warning.
	other := filepath.Join(home, "ordinary")
	v = Weigh(other, authorized("~/ordinary"), p, false)
	if v.Action != Go || v.Native != "" || v.Advisory != "" {
		t.Fatalf("ordinary: %+v", v)
	}
}
