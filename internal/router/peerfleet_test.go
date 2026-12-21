package router

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Fixture values are made up (192.0.2.0/24 is the documentation range); no real fleet value belongs here.
const fleetFixture = `{"peers":{
 "M1":{"dest":"user@peer-a","alias":"peer-a","hosts":["192.0.2.1","peer-a.local"]},
 "M5":{"dest":"user@peer-b","alias":"peer-b","hosts":["192.0.2.2","peer-b.local"]},
 "M5-Studio":{"dest":"user@peer-c","alias":"peer-c","hosts":["192.0.2.3","peer-c.local"]}}}`

func writeFleetFile(t *testing.T, body string, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), peerFleetFileName)
	if err := os.WriteFile(p, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
	return p
}

// useFleetPeers points the duty at a valid fixture file and installs its table.
func useFleetPeers(t *testing.T) {
	t.Helper()
	p := writeFleetFile(t, fleetFixture, 0o600)
	old := peerFleetPathFn
	peerFleetPathFn = func() (string, error) { return p, nil }
	t.Cleanup(func() { peerFleetPathFn = old; setPeerTargets(map[string]peerTarget{}) })
	tg, err := loadPeerTargets(p)
	if err != nil {
		t.Fatal(err)
	}
	setPeerTargets(tg)
}

func TestLoadPeerTargetsRefusals(t *testing.T) {
	if _, err := loadPeerTargets(writeFleetFile(t, fleetFixture, 0o600)); err != nil {
		t.Fatalf("valid fixture refused: %v", err)
	}
	if _, err := loadPeerTargets(filepath.Join(t.TempDir(), "absent.json")); err == nil {
		t.Error("missing file accepted")
	}
	for _, m := range []os.FileMode{0o644, 0o640, 0o660, 0o602} {
		if _, err := loadPeerTargets(writeFleetFile(t, fleetFixture, m)); err == nil {
			t.Errorf("mode %04o accepted", m)
		}
	}
	real := writeFleetFile(t, fleetFixture, 0o600)
	link := filepath.Join(t.TempDir(), "link.json")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if _, err := loadPeerTargets(link); err == nil {
		t.Error("symlink accepted")
	}
	one := func(dest, alias, host, id string) string {
		return `{"peers":{"` + id + `":{"dest":"` + dest + `","alias":"` + alias + `","hosts":["` + host + `"]}}}`
	}
	for name, body := range map[string]string{
		"dest option":   one("-oProxyCommand=x", "a", "h", "M1"),
		"alias option":  one("u@h", "-F", "h", "M1"),
		"host option":   one("u@h", "a", "-oProxyCommand=x", "M1"),
		"host space":    one("u@h", "a", "h x", "M1"),
		"host semi":     one("u@h", "a", "h;rm", "M1"),
		"bad id":        one("u@h", "a", "h", "M1;x"),
		"long id":       one("u@h", "a", "h", strings.Repeat("a", 33)),
		"empty":         `{"peers":{}}`,
		"not json":      `nope`,
		"five hosts":    `{"peers":{"M1":{"dest":"u@h","alias":"a","hosts":["a","b","c","d","e"]}}}`,
		"no hosts":      `{"peers":{"M1":{"dest":"u@h","alias":"a","hosts":[]}}}`,
		"empty dest":    one("", "a", "h", "M1"),
		"newline value": "{\"peers\":{\"M1\":{\"dest\":\"u@h\\n-x\",\"alias\":\"a\",\"hosts\":[\"h\"]}}}",
	} {
		if _, err := loadPeerTargets(writeFleetFile(t, body, 0o600)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestPeerHealDutyOffWithoutAValidFleetFile(t *testing.T) {
	for name, path := range map[string]func(t *testing.T) string{
		"missing":   func(t *testing.T) string { return filepath.Join(t.TempDir(), "absent.json") },
		"bad perms": func(t *testing.T) string { return writeFleetFile(t, fleetFixture, 0o644) },
		"injection": func(t *testing.T) string {
			return writeFleetFile(t, `{"peers":{"M1":{"dest":"-oProxyCommand=x","alias":"a","hosts":["h"]}}}`, 0o600)
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := path(t)
			old := peerFleetPathFn
			peerFleetPathFn = func() (string, error) { return p, nil }
			t.Cleanup(func() { peerFleetPathFn = old; setPeerTargets(map[string]peerTarget{}) })
			root := newTestRouterRoot(t)
			if err := RunPeerHealDuty(root, ""); err != nil {
				t.Fatalf("must not fail: %v", err)
			}
			if fileExists(peerStatePath(root)) {
				t.Fatal("duty must be off: no pass recorded")
			}
			if _, err := peerSSHArgv("M1", "192.0.2.1", "x"); err == nil {
				t.Fatal("no route may exist when the file is unusable")
			}
		})
	}
}
