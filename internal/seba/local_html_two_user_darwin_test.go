//go:build darwin

package seba

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// The second user opens the staging directory while its inherited ACL allows
// access, then attempts descriptor-relative reads and writes after it is secured.
func TestLocalHTMLRetainedDirectoryDescriptorDenied(t *testing.T) {
	if err := exec.Command("/usr/bin/sudo", "-n", "-u", "nobody", "/usr/bin/true").Run(); err != nil {
		t.Skip("second unprivileged identity unavailable without prompting")
	}
	parent, err := os.MkdirTemp("/private/tmp", "pantheon-seba-acl-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(parent)
	if err := os.Chmod(parent, 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("/bin/chmod", "+a", "everyone allow list,search,add_file,delete_child,readattr,readextattr,readsecurity,file_inherit,directory_inherit", parent).CombinedOutput(); err != nil {
		t.Fatalf("set fixture ACL: %v %s", err, out)
	}
	const observer = `import os,sys,json
fd=os.open(sys.argv[1],os.O_RDONLY)
f=os.open("positive-control",os.O_CREAT|os.O_EXCL|os.O_WRONLY,0o600,dir_fd=fd)
os.close(f)
os.unlink("positive-control",dir_fd=fd)
print("opened-and-inserted",flush=True)
name=sys.stdin.readline().strip()
r={}
try:
 f=os.open(name,os.O_RDONLY,dir_fd=fd);os.close(f);r["read"]="allowed"
except OSError as e:r["read"]="denied:%d"%e.errno
try:
 f=os.open("observer-entry",os.O_CREAT|os.O_EXCL|os.O_WRONLY,0o600,dir_fd=fd);os.close(f);r["insert"]="allowed"
except OSError as e:r["insert"]="denied:%d"%e.errno
try:r["list"]=len(os.listdir(fd))
except OSError as e:r["list"]="denied:%d"%e.errno
print(json.dumps(r),flush=True)
os.close(fd)`
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var cmd *exec.Cmd
	var stdin interface {
		Write([]byte) (int, error)
		Close() error
	}
	var scanner *bufio.Scanner
	secureDir := func(stage string) error {
		cmd = exec.CommandContext(ctx, "/usr/bin/sudo", "-n", "-u", "nobody", "/usr/bin/python3", "-c", observer, stage)
		cmd.Dir = parent
		cmd.Stderr = os.Stderr
		var err error
		stdin, err = cmd.StdinPipe()
		if err != nil {
			return err
		}
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			return err
		}
		scanner = bufio.NewScanner(stdout)
		if err = cmd.Start(); err != nil {
			return err
		}
		if !scanner.Scan() || scanner.Text() != "opened-and-inserted" {
			return fmt.Errorf("observer failed positive control: %s", scanner.Text())
		}
		return clearLocalHTMLDirACL(stage)
	}
	secureFile := func(f *os.File) error {
		if err := clearLocalHTMLACL(f); err != nil {
			return err
		}
		if _, err := fmt.Fprintln(stdin, filepath.Base(f.Name())); err != nil {
			return err
		}
		if !scanner.Scan() {
			return fmt.Errorf("observer response missing")
		}
		var result map[string]any
		if err := json.Unmarshal(scanner.Bytes(), &result); err != nil {
			return err
		}
		t.Logf("retained descriptor observer: %v", result)
		if result["read"] != "denied:13" || result["insert"] != "denied:13" {
			return fmt.Errorf("retained descriptor granted access: %v", result)
		}
		return nil
	}
	defer func() {
		if stdin != nil {
			_ = stdin.Close()
		}
		if cmd != nil && cmd.Process != nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	path := filepath.Join(parent, "output.html")
	if err := writeLocalHTMLWith(path, "inert sentinel", secureDir, secureFile, os.Remove); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "inert sentinel" {
		t.Fatalf("installed output: %q %v", data, err)
	}
}
