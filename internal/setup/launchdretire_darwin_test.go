//go:build darwin

package setup

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const probeLabel = "com.example.probe"

type exitErr int

func (e exitErr) Error() string { return "exit" }
func (e exitErr) ExitCode() int { return int(e) }

// fakeLaunchd stands in for launchctl; nothing is ever loaded for real.
type fakeLaunchd struct {
	loaded    bool
	calls     []string
	printErr  error  // any answer other than success or "not found"
	stuck     bool   // bootout does not remove the job
	afterStop func() // what a parent does once the job is gone
	blind     bool   // print stops answering after bootout
	path      string // the plist print says the job was loaded from
}

func (f *fakeLaunchd) run(args ...string) ([]byte, error) {
	f.calls = append(f.calls, args[0])
	switch args[0] {
	case "print":
		if f.printErr != nil {
			return nil, f.printErr
		}
		if !f.loaded {
			return nil, exitErr(113)
		}
		out := "job = {\n\tpid = 4242\n"
		if f.path != "" {
			out += "\tpath = " + f.path + "\n"
		}
		return []byte(out + "}\n"), nil
	case "bootout":
		f.loaded = f.stuck
		if f.blind {
			f.printErr = exitErr(5)
		}
		if f.afterStop != nil {
			f.afterStop()
		}
	case "bootstrap":
		f.loaded = true
	}
	return nil, nil
}

const probePlist = `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>Label</key><string>com.example.probe</string>
<key>ProgramArguments</key><array><string>/usr/bin/true</string><string>--flag</string></array>
<key>EnvironmentVariables</key><dict><key>TOKEN</key><string>do-not-print-me</string></dict>
</dict></plist>
`

func probe(t *testing.T) (ServiceRetirer, *fakeLaunchd, string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	agents := filepath.Join(root, "LaunchAgents")
	if err := os.Mkdir(agents, 0o700); err != nil {
		t.Fatal(err)
	}
	plist := filepath.Join(agents, probeLabel+".plist")
	if err := os.WriteFile(plist, []byte(probePlist), 0o644); err != nil {
		t.Fatal(err)
	}
	// The restore test asserts the original mode; make it independent of the
	// invoking runner's umask, which can narrow a newly created file.
	if err := os.Chmod(plist, 0o644); err != nil {
		t.Fatal(err)
	}
	f := &fakeLaunchd{loaded: true}
	return ServiceRetirer{LaunchAgents: agents, Evidence: filepath.Join(root, "retired-services"),
		UID: 501, Machine: "here", Launchctl: f.run}, f, plist
}

func run(t *testing.T, r ServiceRetirer, binding string, restore bool) (RetireReport, error) {
	t.Helper()
	rep, err := r.Run(context.Background(), probeLabel, "owner", binding, restore)
	out, _ := json.Marshal(rep)
	if strings.Contains(string(out), "do-not-print-me") {
		t.Fatal("plist contents reached the output")
	}
	return rep, err
}

func exists(path string) bool { _, err := os.Lstat(path); return err == nil }

func TestRetireAndRestore(t *testing.T) {
	r, f, plist := probe(t)
	preview, err := run(t, r, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if preview.Applied || !preview.Loaded || preview.PID != 4242 || preview.Program != "/usr/bin/true" || preview.Binding == "" {
		t.Fatalf("preview: %+v", preview)
	}
	if exists(r.Evidence) || strings.Join(f.calls, " ") != "print" {
		t.Fatalf("preview changed something: %v", f.calls)
	}
	if _, err := run(t, r, "stale", false); err == nil || !f.loaded || !exists(plist) {
		t.Fatalf("stale binding acted: %v", err)
	}

	done, err := run(t, r, preview.Binding, false)
	if err != nil {
		t.Fatal(err)
	}
	if done.State != "retired" || f.loaded || exists(plist) {
		t.Fatalf("retire: %+v", done)
	}
	err = filepath.WalkDir(r.Evidence, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		want := fs.FileMode(0o600)
		if d.IsDir() {
			want = 0o700
		}
		if info.Mode().Perm() != want {
			t.Errorf("%s is %v, want %v", path, info.Mode().Perm(), want)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	back, err := run(t, r, "", true)
	if err != nil {
		t.Fatal(err)
	}
	restored, err := run(t, r, back.Binding, true)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(plist)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(plist)
	if err != nil {
		t.Fatal(err)
	}
	if restored.State != "restored" || !f.loaded || string(got) != probePlist || info.Mode().Perm() != 0o644 {
		t.Fatalf("restore: %+v mode %v", restored, info.Mode())
	}
}

func TestRetireHalfStates(t *testing.T) {
	for _, tc := range []struct {
		name  string
		set   func(f *fakeLaunchd, plist string)
		state string
	}{
		{"unknown answer after stop", func(f *fakeLaunchd, _ string) { f.blind = true }, "stop-unknown"},
		{"still loaded", func(f *fakeLaunchd, _ string) { f.stuck = true }, "saved"},
		{"plist written again", func(f *fakeLaunchd, plist string) {}, "came-back"},
		{"job loaded again", func(f *fakeLaunchd, _ string) {}, "came-back"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, f, plist := probe(t)
			tc.set(f, plist)
			preview, err := run(t, r, "", false)
			if err != nil {
				t.Fatal(err)
			}
			// A parent acts after the plist has moved: seen at the second read.
			inner := r.Launchctl
			r.Launchctl = func(args ...string) ([]byte, error) {
				if args[0] == "print" && !exists(plist) {
					switch tc.name {
					case "plist written again":
						if err := os.WriteFile(plist, []byte(probePlist), 0o644); err != nil {
							t.Fatal(err)
						}
					case "job loaded again":
						f.loaded = true
					}
				}
				return inner(args...)
			}
			rep, err := run(t, r, preview.Binding, false)
			if err == nil || rep.State != tc.state {
				t.Fatalf("state %q err %v", rep.State, err)
			}
			if tc.state != "came-back" && !exists(plist) {
				t.Fatal("plist moved although the stop was not proven")
			}
			if tc.state == "came-back" && !strings.Contains(err.Error(), "came back") {
				t.Fatal(err)
			}
			if len(rep.Next) != 2 {
				t.Fatalf("no finish and undo: %v", rep.Next)
			}
			// Both exits stay open: finish it, then undo it.
			r.Launchctl, f.blind, f.stuck, f.printErr = inner, false, false, nil
			again, err := run(t, r, "", false)
			if err != nil {
				t.Fatal(err)
			}
			if again, err = run(t, r, again.Binding, false); err != nil || again.State != "retired" {
				t.Fatalf("finish: %+v %v", again, err)
			}
			back, err := run(t, r, "", true)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := run(t, r, back.Binding, true); err != nil || !exists(plist) || !f.loaded {
				t.Fatalf("undo: %v", err)
			}
		})
	}
}

func TestRetireLoadedWithoutPlist(t *testing.T) {
	r, f, plist := probe(t)
	if err := os.Remove(plist); err != nil {
		t.Fatal(err)
	}
	f.path = plist
	preview, err := run(t, r, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if preview.Applied || !preview.Loaded || preview.PlistPresent || preview.Binding == "" || exists(r.Evidence) {
		t.Fatalf("preview: %+v", preview)
	}
	f.stuck = true
	if rep, err := run(t, r, preview.Binding, false); err == nil || rep.State != "saved" {
		t.Fatalf("stuck job: %+v %v", rep, err)
	}
	f.stuck = false
	again, err := run(t, r, "", false)
	if err != nil {
		t.Fatal(err)
	}
	done, err := run(t, r, again.Binding, false)
	if err != nil || done.State != "retired" || f.loaded {
		t.Fatalf("retire: %+v %v", done, err)
	}
	rec, err := readRetireRecord(done.Evidence)
	if err != nil || rec.Label != probeLabel || rec.Owner != "owner" || !rec.Loaded || rec.SHA256 != "" ||
		exists(filepath.Join(done.Evidence, "saved.plist")) {
		t.Fatalf("record: %+v %v", rec, err)
	}
	if _, err := run(t, r, "", true); err == nil || !strings.Contains(err.Error(), "nothing to restore") {
		t.Fatalf("restore: %v", err)
	}
}

func TestRetireLoadedFromElsewhere(t *testing.T) {
	r, f, plist := probe(t)
	if err := os.Remove(plist); err != nil {
		t.Fatal(err)
	}
	f.path = filepath.Join(filepath.Dir(r.LaunchAgents), "elsewhere.plist")
	preview, err := run(t, r, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.path, []byte(probePlist), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, binding := range []string{"", preview.Binding} {
		if _, err := run(t, r, binding, false); err == nil || !strings.Contains(err.Error(), "not proven gone") {
			t.Fatalf("existing file: %v", err)
		}
	}
	f.path = ""
	if _, err := run(t, r, "", false); err == nil || !strings.Contains(err.Error(), "does not say") {
		t.Fatalf("no path: %v", err)
	}
	if !f.loaded || exists(r.Evidence) || slices.Contains(f.calls, "bootout") {
		t.Fatalf("acted: %v", f.calls)
	}
}

func TestRetireRefusals(t *testing.T) {
	t.Run("not loaded, no plist, no record", func(t *testing.T) {
		r, f, plist := probe(t)
		f.loaded = false
		if err := os.Remove(plist); err != nil {
			t.Fatal(err)
		}
		if _, err := run(t, r, "", false); !errors.Is(err, errNoOpenRecord) {
			t.Fatalf("err %v", err)
		}
	})
	t.Run("unknown before anything", func(t *testing.T) {
		r, f, _ := probe(t)
		f.printErr = errors.New("timeout")
		if rep, err := run(t, r, "", false); err == nil || rep.Binding != "" {
			t.Fatal("unknown state previewed as known")
		}
	})
	t.Run("another label inside", func(t *testing.T) {
		r, _, plist := probe(t)
		if err := os.WriteFile(plist, []byte(strings.Replace(probePlist, probeLabel, "com.example.other", 1)), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := run(t, r, "", false); err == nil {
			t.Fatal("accepted")
		}
	})
	t.Run("symlinked plist", func(t *testing.T) {
		r, _, plist := probe(t)
		real := plist + ".real"
		if err := os.Rename(plist, real); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(real, plist); err != nil {
			t.Fatal(err)
		}
		if _, err := run(t, r, "", false); err == nil {
			t.Fatal("accepted")
		}
	})
	t.Run("restore never overwrites", func(t *testing.T) {
		r, _, plist := probe(t)
		preview, err := run(t, r, "", false)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := run(t, r, preview.Binding, false); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(plist, []byte("something else"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := run(t, r, "", true); err == nil {
			t.Fatal("restore accepted a different plist")
		}
	})
	t.Run("labels", func(t *testing.T) {
		for _, label := range []string{"", "*", "a.*", "a,b", "a b", "../x", "a/b", "-x", "a..b",
			"com.apple.x", "actions.runner.x", "ai.sirsi.router.relay", "ai.sirsi.router.relay-guard",
			"ai.sirsi.router.wake.x", "ai.sirsi.router.surface", "ai.sirsi.horus.agent-router", "ai.sirsi.gemma-broker",
			"ai.sirsi.claude-worker.x", "ai.sirsi.maat.pod.x", "AI.Sirsi.Router.Relay"} {
			if RetirableLabel(label) == nil {
				t.Errorf("%q accepted", label)
			}
		}
		if err := RetirableLabel(probeLabel); err != nil {
			t.Error(err)
		}
	})
}
