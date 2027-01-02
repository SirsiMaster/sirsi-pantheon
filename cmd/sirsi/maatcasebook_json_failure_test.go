package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SirsiMaster/sirsi-pantheon/internal/maat"
)

const casebookPrivateMarker = "pantheon-audit-invalid-cursor!"
const casebookPrivatePath = "/private/synthetic-casebook-secret"

type casebookEmptyJournal struct{}

func (casebookEmptyJournal) Append(maat.Decision) error          { return errors.New("unexpected append") }
func (casebookEmptyJournal) Recent(int) ([]maat.Decision, error) { return []maat.Decision{}, nil }

type casebookFailingJournal struct{}

func (casebookFailingJournal) Append(maat.Decision) error { return errors.New("unexpected append") }
func (casebookFailingJournal) Recent(int) ([]maat.Decision, error) {
	return nil, errors.New(casebookPrivatePath)
}

func TestCasebookJSONFailureProcess(t *testing.T) {
	if scenario := os.Getenv("SIRSI_CASEBOOK_JSON_HELPER"); scenario != "" {
		home := os.Getenv("HOME")
		var args []string
		switch scenario {
		case "cursor", "cursor-root", "human":
			path := filepath.Join(home, "synthetic-decisions.jsonl")
			if err := os.WriteFile(path, []byte("{}\n"), 0600); err != nil {
				t.Fatal(err)
			}
			newMaatDecisionJournal = func() (maat.DecisionJournal, error) { return &maat.FileDecisionJournal{Path: path}, nil }
			if scenario == "cursor-root" {
				args = []string{"--json", "maat", "casebook", "--cursor", casebookPrivateMarker}
			} else if scenario == "human" {
				args = []string{"maat", "casebook", "--cursor", casebookPrivateMarker}
			} else {
				args = []string{"maat", "casebook", "--cursor", casebookPrivateMarker, "--json"}
			}
		case "read":
			newMaatDecisionJournal = func() (maat.DecisionJournal, error) { return casebookFailingJournal{}, nil }
			args = []string{"maat", "casebook", "--json"}
		case "status":
			args = []string{"maat", "casebook", "--status", casebookPrivateMarker, "--json"}
		case "open":
			newMaatDecisionJournal = func() (maat.DecisionJournal, error) { return nil, errors.New(casebookPrivatePath) }
			args = []string{"maat", "casebook", "--json"}
		case "success", "success-root":
			newMaatDecisionJournal = func() (maat.DecisionJournal, error) { return casebookEmptyJournal{}, nil }
			if scenario == "success-root" {
				args = []string{"--json", "maat", "casebook"}
			} else {
				args = []string{"maat", "casebook", "--json"}
			}
		default:
			t.Fatal("unknown synthetic scenario")
		}
		os.Args = append([]string{"sirsi"}, args...)
		main()
		os.Exit(0)
	}

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []string{"cursor", "cursor-root", "read", "open", "status", "success", "success-root", "human"} {
		t.Run(scenario, func(t *testing.T) {
			home := t.TempDir()
			coverageDir := filepath.Join(home, "coverage")
			if err := os.Mkdir(coverageDir, 0700); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, exe, "-test.run=^TestCasebookJSONFailureProcess$")
			cmd.Env = []string{"HOME=" + home, "TMPDIR=" + home, "PATH=" + os.Getenv("PATH"), "SIRSI_CASEBOOK_JSON_HELPER=" + scenario, "GOPROXY=off", "GOCOVERDIR=" + coverageDir}
			var out, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &out, &stderr
			err := cmd.Run()
			if strings.HasPrefix(scenario, "success") {
				if err != nil {
					t.Fatalf("success exit: %v stderr=%q", err, stderr.String())
				}
			} else {
				var exitErr *exec.ExitError
				if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
					t.Fatalf("failure exit: %v stderr=%q", err, stderr.String())
				}
			}
			if ctx.Err() != nil {
				t.Fatal(ctx.Err())
			}
			if scenario == "human" {
				if out.Len() != 0 || !strings.Contains(stderr.String(), "invalid continuation") || strings.Contains(stderr.String(), casebookPrivateMarker) {
					t.Fatalf("human error changed: stdout=%q stderr=%q", out.String(), stderr.String())
				}
				return
			}
			for _, text := range []string{out.String(), stderr.String()} {
				if strings.Contains(text, casebookPrivateMarker) || strings.Contains(text, casebookPrivatePath) || strings.Contains(text, home) || strings.Contains(text, "\x1b[") {
					t.Fatalf("private input or styled output escaped: stdout=%q stderr=%q", out.String(), stderr.String())
				}
			}
			dec := json.NewDecoder(bytes.NewReader(out.Bytes()))
			var result map[string]json.RawMessage
			if err := dec.Decode(&result); err != nil {
				t.Fatalf("not JSON: stdout=%q stderr=%q err=%v", out.String(), stderr.String(), err)
			}
			var extra interface{}
			if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
				t.Fatalf("extra stdout after JSON: %q err=%v", out.String(), err)
			}
			if !strings.HasPrefix(scenario, "success") {
				var status string
				if err := json.Unmarshal(result["status"], &status); err != nil || status != "error" || strings.TrimSpace(stderr.String()) != "" {
					t.Fatalf("failure is not one JSON error: stdout=%q stderr=%q", out.String(), stderr.String())
				}
			} else if _, ok := result["history"]; !ok {
				t.Fatalf("success projection changed: %s", out.String())
			}
		})
	}
}
