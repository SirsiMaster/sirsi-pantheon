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
	p.NewestWrite = func(path string) (time.Time, error) {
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
	p.NewestWrite = func(string) (time.Time, error) { return now.Add(-72 * time.Hour), nil }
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
	// Differently cased spellings on case-insensitive volumes still warn.
	caseAlias := filepath.Join(home, ".NPM", "old")
	v = Weigh(caseAlias, authorized("~/.NPM/old"), p, false)
	if v.Action != Go || v.Advisory == "" {
		t.Fatalf("case alias: %+v", v)
	}
	// When the submitted and resolved paths name different tools, either busy
	// tool must defer: the candidate cannot select just the first match.
	brewTarget := filepath.Join(home, "Library", "Caches", "Homebrew", "item")
	p.Resolve = func(string) (string, error) { return brewTarget, nil }
	p.Running = func(pattern string) bool { return strings.Contains(pattern, "brew") }
	v = Weigh(old, authorized("~/.npm/old"), p, false)
	if v.Action != Defer || !strings.Contains(v.Reason, "brew") {
		t.Fatalf("resolved busy tool was ignored: %+v", v)
	}
	p.Resolve = func(path string) (string, error) { return path, nil }
	p.Running = func(string) bool { return false }
	// Ordinary paths retain their existing exact-path behavior and no tool warning.
	other := filepath.Join(home, "ordinary")
	v = Weigh(other, authorized("~/ordinary"), p, false)
	if v.Action != Go || v.Native != "" || v.Advisory != "" {
		t.Fatalf("ordinary: %+v", v)
	}
}

func TestToolWarningUsesCanonicalHome(t *testing.T) {
	root := t.TempDir()
	logicalHome := filepath.Join(root, "logical-home")
	physicalHome := filepath.Join(root, "physical-home")
	alias := filepath.Join(logicalHome, "alias")
	target := filepath.Join(physicalHome, ".npm", "cache")
	p := fakeProbe()
	p.Home = logicalHome
	p.Resolve = func(path string) (string, error) {
		switch path {
		case logicalHome:
			return physicalHome, nil
		case alias:
			return target, nil
		default:
			return path, nil
		}
	}
	v := Weigh(alias, authorized("~/alias"), p, false)
	if v.Action != Go || !strings.Contains(v.Advisory, "scope is unverified") {
		t.Fatalf("canonical-home alias: %+v", v)
	}
	never := authorized("~/alias")
	never.Never = []string{target}
	if v = Weigh(alias, never, p, false); v.Action != NoGo {
		t.Fatalf("physical-path never entry bypassed: %+v", v)
	}
	refused := authorized("~/alias")
	if _, err := refused.Record(target, NoGo, "lane", "", "", false, now); err != nil {
		t.Fatal(err)
	}
	if v = Weigh(alias, refused, p, false); v.Action != NoGo {
		t.Fatalf("physical-path refusal bypassed: %+v", v)
	}
}
