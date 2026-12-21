//go:build darwin

package seba

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"testing"
)

func TestLocalHTMLClearsInheritedMacACLBeforeWriting(t *testing.T) {
	dir := t.TempDir()
	if out, err := exec.Command("/bin/chmod", "+a", "everyone allow list,search,readattr,readextattr,readsecurity,file_inherit,directory_inherit", dir).CombinedOutput(); err != nil {
		t.Fatalf("set fixture ACL: %v %s", err, out)
	}
	probe, err := os.CreateTemp(dir, "acl-probe-")
	if err != nil {
		t.Fatal(err)
	}
	if err := probe.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := exec.Command("/bin/ls", "-le", probe.Name()).Output()
	if err != nil {
		t.Fatal(err)
	}
	aclLine := regexp.MustCompile(`(?m)^\s*[0-9]+:`)
	if !aclLine.Match(before) {
		t.Fatalf("fixture did not inherit ACL: %s", before)
	}
	path := filepath.Join(dir, "diagram.html")
	if err := writeLocalHTML(path, "inert fixture"); err != nil {
		t.Fatal(err)
	}
	after, err := exec.Command("/bin/ls", "-le", path).Output()
	if err != nil {
		t.Fatal(err)
	}
	if aclLine.Match(after) {
		t.Fatalf("output retained inherited ACL: %s", after)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("output mode=%v error=%v", info, err)
	}
}
