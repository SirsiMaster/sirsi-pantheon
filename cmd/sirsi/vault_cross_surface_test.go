package main_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/mcp"
)

// Exercise the real CLI binary and MCP JSON-RPC transport with a private home,
// store and working directory. No package-global ledger leaks from other tests.
func TestVaultMCPIndexCLIRefreshParity(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	path := filepath.Join(root, "main.go")
	write := func(name string) {
		t.Helper()
		if err := os.WriteFile(path, []byte("package main\nfunc "+name+"() {}\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	run := func(input []byte, args ...string) []byte {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), hangBound(20*time.Second))
		defer cancel()
		cmd := exec.CommandContext(ctx, testBinary, args...)
		cmd.Dir = root
		cmd.Env = sirsiTestEnv(root, filepath.Join(home, "router.db"), "HOME="+home)
		cmd.Stdin = bytes.NewReader(input)
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Run(); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, stderr.String())
		}
		return stdout.Bytes()
	}
	call := func(name string, args map[string]interface{}) string {
		t.Helper()
		request, err := json.Marshal(map[string]interface{}{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]interface{}{"name": name, "arguments": args}})
		if err != nil {
			t.Fatal(err)
		}
		output := run(request, "mcp")
		var response struct {
			Result mcp.ToolResult `json:"result"`
			Error  *mcp.RPCError  `json:"error"`
		}
		if err := json.Unmarshal(output, &response); err != nil {
			t.Fatalf("MCP JSON: %v: %s", err, output)
		}
		if response.Error != nil || response.Result.IsError || len(response.Result.Content) == 0 {
			t.Fatalf("MCP %s: %s", name, output)
		}
		return response.Result.Content[0].Text
	}
	write("CrossOldMarker")
	call("code_index", map[string]interface{}{"path": root})
	if got := call("code_search", map[string]interface{}{"query": "CrossOldMarker"}); strings.Contains(got, "0 results") {
		t.Fatalf("old marker missing: %s", got)
	}
	ctx, cancel := context.WithTimeout(context.Background(), hangBound(20*time.Second))
	missing := exec.CommandContext(ctx, testBinary, "vault", "index", filepath.Join(root, "absent"))
	missing.Dir = root
	missing.Env = sirsiTestEnv(root, filepath.Join(home, "router.db"), "HOME="+home)
	if output, err := missing.CombinedOutput(); err == nil || !strings.Contains(string(output), "index:") {
		cancel()
		t.Fatalf("missing root did not fail clearly: %v %s", err, output)
	}
	cancel()
	if got := call("code_search", map[string]interface{}{"query": "CrossOldMarker"}); strings.Contains(got, "0 results") {
		t.Fatalf("missing-root CLI changed the index: %s", got)
	}
	write("CrossNewMarker")
	run(nil, "vault", "index", root)
	if got := call("code_search", map[string]interface{}{"query": "CrossOldMarker"}); !strings.Contains(got, "0 results") {
		t.Fatalf("old marker retained: %s", got)
	}
	if got := call("code_search", map[string]interface{}{"query": "CrossNewMarker"}); strings.Contains(got, "0 results") || !strings.Contains(got, "CrossNewMarker") {
		t.Fatalf("new marker missing: %s", got)
	}
	if err := os.Symlink("main.go", filepath.Join(root, "link.go")); err != nil {
		t.Fatal(err)
	}
	if got := call("code_index", map[string]interface{}{"path": root}); !strings.Contains(got, "Skipped source") || !strings.Contains(got, "link.go") {
		t.Fatalf("MCP did not report skipped link: %s", got)
	}
	if got := string(run(nil, "vault", "index", root)); !strings.Contains(got, "Skipped source") || !strings.Contains(got, "link.go") {
		t.Fatalf("CLI did not report skipped link: %s", got)
	}
}
