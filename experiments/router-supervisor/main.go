// Command router-supervisor is a disposable subprocess fixture, not a router.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const tailLimit = 1024

type tail struct{ data []byte }

func (t *tail) Write(p []byte) (int, error) {
	n := len(p)
	if n >= tailLimit {
		t.data = append(t.data[:0], p[n-tailLimit:]...)
		return n, nil
	}
	if len(t.data)+n > tailLimit {
		t.data = append([]byte(nil), t.data[len(t.data)+n-tailLimit:]...)
	}
	t.data = append(t.data, p...)
	return n, nil
}

type result struct {
	SupervisorPID int
	WorkerPID     int
	ExitCode      int
	Tail          string
}

func writeExclusive(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	return err
}
func waitFile(path string) error {
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return nil
		} else if !os.IsNotExist(err) {
			return err
		}
		time.Sleep(10 * time.Millisecond)
	}
	return fmt.Errorf("timed out waiting for %s", filepath.Base(path))
}
func run(mode, dir string) error {
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	switch mode {
	case "controller":
		cmd := exec.Command(executable, "supervisor", dir)
		// No inherited controller pipes: the supervisor does not depend on their lifetime.
		if err := cmd.Start(); err != nil {
			return err
		}
		if err := cmd.Process.Release(); err != nil {
			return err
		}
		if err := waitFile(filepath.Join(dir, "worker-started")); err != nil {
			return err
		}
		if err := writeExclusive(filepath.Join(dir, "controller-ready"), []byte("ready")); err != nil {
			return err
		}
		return waitFile(filepath.Join(dir, "controller-release"))
	case "supervisor":
		var output tail
		cmd := exec.Command(executable, "worker", dir)
		cmd.Stdout, cmd.Stderr = &output, &output
		if err := cmd.Start(); err != nil {
			return err
		}
		err := cmd.Wait()
		code := 0
		if err != nil {
			var exit *exec.ExitError
			if !errors.As(err, &exit) {
				return err
			}
			code = exit.ExitCode()
		}
		b, err := json.Marshal(result{os.Getpid(), cmd.Process.Pid, code, string(output.data)})
		if err != nil {
			return err
		}
		return writeExclusive(filepath.Join(dir, "result.json"), b)
	case "worker":
		fmt.Print(strings.Repeat("x", 4096), "-tail-marker\n")
		b, err := json.Marshal(map[string]int{"PID": os.Getpid(), "ParentPID": os.Getppid()})
		if err != nil {
			return err
		}
		if err := writeExclusive(filepath.Join(dir, "worker-ready"), b); err != nil {
			return err
		}
		if err := writeExclusive(filepath.Join(dir, "worker-started"), []byte("ready")); err != nil {
			return err
		}
		if err := waitFile(filepath.Join(dir, "worker-release")); err != nil {
			return err
		}
		os.Exit(7)
		return nil
	default:
		return errors.New("expected controller, supervisor, or worker")
	}
}
func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: router-supervisor <controller|supervisor|worker> <fixture-dir>")
		os.Exit(2)
	}
	if err := run(os.Args[1], os.Args[2]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
