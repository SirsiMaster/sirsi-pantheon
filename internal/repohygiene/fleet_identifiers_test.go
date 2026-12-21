// Package repohygiene holds repository-wide guards that read the tracked tree.
package repohygiene

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// This repository is public. Private fleet identifiers (tailnet addresses, the fleet's login names and home
// folders) live in ~/.sirsi/fleet-peers.json or are derived from $HOME, never in tracked source.
// The real login names are held only as SHA-256 hashes so this file does not leak what it forbids.
var forbiddenLoginHashes = map[string]bool{
	"8f280350c3d523f72d6b628a7387255b9d99fab4aa03bab48d3b671057cc874f": true,
	"9194de6b91570ef9a71fa27df9645075e1c872c57ffb4279f78b873e3c61c58f": true,
}

var (
	cgnat       = netip.MustParsePrefix("100.64.0.0/10")
	fixtureNet  = netip.MustParsePrefix("100.64.0.0/16") // made-up addresses; tests only
	homeRE      = regexp.MustCompile(`/Users/([A-Za-z0-9._-]+)`)
	ipRE        = regexp.MustCompile(`(?:^|[^0-9.])(100\.[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3})(?:[^0-9/]|$)`)
	testFileRE  = regexp.MustCompile(`(_test\.go|\.test\.py|(^|/)test_[^/]*\.py)$`)
	maxFileSize = int64(5 << 20)
)

// exempt is the explicit allowlist. An entry ending in "/" is a directory prefix, otherwise an exact path.
// Every entry names why it may not be fixed in this change. Shrink it; never grow it without a reason.
var exempt = []struct {
	paths  []string
	reason string
}{
	{[]string{"CHANGELOG.md", "docs/stacklab/pantheon-pt/canon/CHANGELOG.md", "changelog.d/"},
		"changelog history: entries are records of what shipped"},
	{[]string{".agents/proofs/", "docs/evidence/", "docs/continuations/", "docs/incidents/", "docs/reviews/", "docs/sprints/", ".thoth/"},
		"dated evidence, proofs, sprint and journal records: rewriting them falsifies the record"},
	{[]string{"contracts/stacklab/", "docs/router-service/stacklab/router-wing-ra-v1.json", "docs/runbooks/SCOPED-SERVICE-LIFECYCLE.publication.json"},
		"content-hash-pinned contracts and publications: an edit breaks the pin; needs a re-pin"},
	{[]string{".agents/idea-router/machines.json", ".agents/idea-router/agents.json", "internal/router/machines_tailnet_test.go"},
		"shared machine/agent registry read by LoadMachines and rebaseForeignHome, and the test that asserts the lane allowlist rendered from it; moving it private needs a design (follow-up task)"},
	{[]string{".agents/idea-router/README.md", ".agents/idea-router/ROUTING.md", ".agents/idea-router/THREAD_ITEM_INDEX.md",
		".agents/completion.contract.json", ".agents/human-access.json", ".codex/config.toml"},
		"router/agent configuration read verbatim by tools that do not expand $HOME (toml/json); follow-up"},
	{[]string{"AGENTS.md", "CLAUDE.md", "GEMINI.md", "GEMMA.md", "QWEN.md", "PANTHEON_RULES.md"},
		"auto-synced agent canon copies; changed together in one canon change, not here"},
	{[]string{"scripts/maat/fabric-run.sh", "scripts/maat/fabric-endpoints.py", "scripts/maat/fabric-run.test.py",
		"scripts/maat/fabric-endpoints.test.py", "internal/router/fabric_transport_test.go"},
		"fabric ssh route table + its exact-string tests; same data as fleet-peers.json, port is a follow-up task"},
	{[]string{"scripts/maat/release-supervisor.sh", "scripts/maat/test_heavy_launch.py"},
		"release gate pinned to one enrolled runner account, and its fixtures; changing it weakens a security control"},
	{[]string{"internal/router/ssa_relay_profile_test.go", "internal/router/wake_loop_dispatch_test.go", "internal/seba/mappers_test.go",
		"internal/completionproof/entryfixture/agent_completion_gate.py"},
		"fixtures whose expected strings embed the path; rewrite together with their expectations (follow-up)"},
	{[]string{"docs/ADR-017-RA-HORUS-CTR-HYPERVISOR.md", "docs/ADR-029-PER-AGENT-SESSION-WORKTREES.md", "docs/CONTINUATION-PROMPT.md",
		"docs/MINI-PROMPT.md", "docs/ROUTER_M0_BASELINE.md", "docs/WORKSPACE_PATH_CONVENTION.md",
		"docs/architecture/MAAT_PANTHEON_FAILURE_MEMORY_CONTRACT.md", "docs/case-studies/2026-05-26-knowledge-substrate-day-1.md",
		"docs/contracts/PANTHEON_MAAT_FAILURE_MEMORY_CONTRACT.md", "docs/router-service/FRONTEND_DELIVERY_20261008.md",
		"docs/router-service/ROUTER_DELIVERY_CLOSURE_20261012.md", "docs/router-service/ROUTER_STACK_LAB_RECIPE.md",
		"docs/router-service/stacklab/WING.md", "docs/stacklab/pantheon-pt/canon/DIAGRAM_INDEX.md",
		"docs/stacklab/ra/canon/RELEASE.md", "docs/user-guides/gemma-worker-recovery.md", "contracts/stacklab/v2/PROVENANCE.md"},
		"prose docs that name a Mac's path as an example; placeholder sweep is a follow-up"},
}

func isExempt(path string) bool {
	for _, e := range exempt {
		for _, p := range e.paths {
			if path == p || (strings.HasSuffix(p, "/") && strings.HasPrefix(path, p)) {
				return true
			}
		}
	}
	return false
}

// clearGitEnv strips GIT_* so the pre-push hook's GIT_DIR cannot point git at another repo.
func clearGitEnv(t *testing.T) {
	t.Helper()
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "GIT_") {
			key, _, _ := strings.Cut(kv, "=")
			t.Setenv(key, "")
			os.Unsetenv(key)
		}
	}
}

// scan returns "path:line: kind" findings for one file's text. It never echoes a matched value.
func scan(path, text string) []string {
	var out []string
	isTest := testFileRE.MatchString(path)
	for i, line := range strings.Split(text, "\n") {
		for _, m := range homeRE.FindAllStringSubmatch(line, -1) {
			sum := sha256.Sum256([]byte(m[1]))
			if forbiddenLoginHashes[hex.EncodeToString(sum[:])] {
				out = append(out, path+":"+itoa(i+1)+": a real fleet login in a /Users/ path")
			}
		}
		for _, m := range ipRE.FindAllStringSubmatch(line, -1) {
			a, err := netip.ParseAddr(m[1])
			if err != nil || !cgnat.Contains(a) {
				continue
			}
			if isTest && fixtureNet.Contains(a) {
				continue
			}
			out = append(out, path+":"+itoa(i+1)+": a tailnet (100.64.0.0/10) address")
		}
	}
	return out
}

func itoa(n int) string {
	b := []byte{}
	for ; n > 0; n /= 10 {
		b = append([]byte{byte('0' + n%10)}, b...)
	}
	if len(b) == 0 {
		return "0"
	}
	return string(b)
}

func TestScanFlagsAndPasses(t *testing.T) {
	// built at run time: this file is scanned too and must not contain a literal outside the fixture block
	if got := scan("x.go", "dial 100."+"100.1.2:22"); len(got) != 1 {
		t.Fatalf("a tailnet address must be flagged: %v", got)
	}
	if got := scan("x_test.go", "dial 100.64.0.1:22"); len(got) != 0 {
		t.Fatalf("a made-up 100.64.0.0/16 test fixture is allowed: %v", got)
	}
	if got := scan("x.go", "dial 100.64.0.1:22"); len(got) != 1 {
		t.Fatalf("a fixture-range address outside a test file must be flagged: %v", got)
	}
	if got := scan("x_test.go", "dial 100."+"101.0.1"); len(got) != 1 {
		t.Fatalf("a test may only use the fixture block: %v", got)
	}
	if got := scan("x.go", "net 100.64.0.0/10 and 10.0.0.1 and 100."+"200.1.1"); len(got) != 0 {
		t.Fatalf("CIDR notation, other ranges and non-CGNAT 100.x are not findings: %v", got)
	}
	if got := scan("x.go", "/Users/example/x"); len(got) != 0 {
		t.Fatalf("a placeholder login is fine: %v", got)
	}
}

func TestNoFleetIdentifiersInTrackedFiles(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git unavailable")
	}
	clearGitEnv(t)
	top, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Skip("not inside a git checkout")
	}
	root := strings.TrimSpace(string(top))
	list, err := exec.Command("git", "-C", root, "ls-files", "-z").Output()
	if err != nil {
		t.Skip("git ls-files failed")
	}
	var bad []string
	for _, rel := range bytes.Split(list, []byte{0}) {
		path := string(rel)
		if path == "" || isExempt(path) {
			continue
		}
		fi, err := os.Lstat(filepath.Join(root, path))
		if err != nil || !fi.Mode().IsRegular() || fi.Size() > maxFileSize {
			continue
		}
		b, err := os.ReadFile(filepath.Join(root, path))
		if err != nil {
			continue
		}
		bad = append(bad, scan(path, string(b))...)
	}
	if len(bad) > 0 {
		t.Fatalf("private fleet identifiers in tracked files (move them to ~/.sirsi/fleet-peers.json, use $HOME, or add a reasoned exemption):\n%s",
			strings.Join(bad, "\n"))
	}
}
