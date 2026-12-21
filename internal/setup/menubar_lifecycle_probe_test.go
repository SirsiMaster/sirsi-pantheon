package setup

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMenubarLifecycleProbe(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"Library/LaunchAgents/ai.sirsi.pantheon.plist", ".sirsi/menubar-quarantine"} {
		name := filepath.Join(home, p)
		if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	list := "gui/501 = {\n services = {\n123 0 ai.sirsi.pantheon\n0 -9 ai.sirsi.pantheon-menubar\n0 0 foreign label with spaces\n }\n}\n"
	disabled := "\n disabled services = {\n\"ai.sirsi.pantheon\" => enabled\n\"other ai.sirsi.pantheon\" => enabled\n\"ai.sirsi.pantheon-menubar\" => disabled\n\"foreign ai.sirsi.pantheon-menubar\" => disabled\n}\n\n"
	runner := func(_ context.Context, w io.Writer, args ...string) error {
		if len(args) == 2 && args[0] == "print" && args[1] == "gui/501" {
			_, err := io.WriteString(w, list)
			return err
		}
		if len(args) == 2 && args[0] == "print" && strings.HasPrefix(args[1], "gui/501/ai.sirsi.pantheon") {
			_, err := io.WriteString(w, args[1]+" = {\n\tpath = /fixture/agent.plist\n\tprogram = /fixture/menubar\n}\n")
			return err
		}
		if len(args) != 2 || args[0] != "print-disabled" || args[1] != "gui/501" {
			return errors.New("unexpected command")
		}
		_, err := io.WriteString(w, disabled)
		return err
	}
	got, err := InspectMenubarLifecycle(context.Background(), home, 501, runner)
	if err != nil {
		t.Fatal(err)
	}
	if got.Canonical.Loaded != "running" || got.Canonical.PID != 123 || got.Canonical.Disabled != "false" || got.Canonical.LoadedProgram != "/fixture/menubar" || !got.Canonical.PlistPresent || got.Legacy.Loaded != "stopped" || got.Legacy.LastExitStatus == nil || *got.Legacy.LastExitStatus != -9 || got.Legacy.Disabled != "true" || got.Legacy.PlistPresent || !got.Quarantined {
		t.Fatalf("unexpected observation: %+v", got)
	}
	list = "gui/501 = {\n services = {\n }\n}\n"
	disabled = "disabled services = {\n}\n"
	got, err = InspectMenubarLifecycle(context.Background(), home, 501, runner)
	if err != nil || got.Canonical.Loaded != "absent" || got.Legacy.Disabled != "unset" {
		t.Fatalf("absent: %+v %v", got, err)
	}
}

func TestMenubarProbeReportsRunnerFailureCause(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	expired, stop := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer stop()

	for _, tc := range []struct {
		name string
		ctx  context.Context
		run  MenubarProbeRunner
		want string
	}{
		{"output limit string writer", context.Background(), func(_ context.Context, w io.Writer, _ ...string) error {
			_, err := io.WriteString(w, strings.Repeat("x", menubarProbeLimit+1))
			return err
		}, "launchctl output exceeds limit"},
		{"output limit reader from", context.Background(), func(_ context.Context, w io.Writer, _ ...string) error {
			_, err := io.Copy(w, io.LimitReader(strings.NewReader(strings.Repeat("x", menubarProbeLimit+1)), menubarProbeLimit+1))
			return err
		}, "launchctl output exceeds limit"},
		{"deadline", expired, func(ctx context.Context, _ io.Writer, _ ...string) error { return ctx.Err() }, "launchctl observation timed out"},
		{"canceled", canceled, func(ctx context.Context, _ io.Writer, _ ...string) error { return ctx.Err() }, "launchctl observation canceled"},
		{"sanitized failure", context.Background(), func(context.Context, io.Writer, ...string) error { return errors.New("private detail") }, "launchctl observation unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := InspectMenubarLifecycle(tc.ctx, home, 501, tc.run)
			if err == nil || err.Error() != tc.want || got != (MenubarLifecycleState{}) {
				t.Fatalf("observation = %+v, error = %v; want empty observation and %q", got, err, tc.want)
			}
		})
	}
}

func TestMenubarProbeDropsPartialStateOnLaterFailure(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	run := func(_ context.Context, w io.Writer, args ...string) error {
		calls++
		switch calls {
		case 1:
			_, err := io.WriteString(w, "gui/501 = {\n services = {\n123 0 ai.sirsi.pantheon\n456 0 ai.sirsi.pantheon-menubar\n }\n}\n")
			return err
		case 2:
			_, err := io.WriteString(w, "disabled services = {\n}\n")
			return err
		case 3:
			_, err := io.WriteString(w, args[1]+" = {\n\tpath = /fixture/agent.plist\n\tprogram = /fixture/menubar\n}\n")
			return err
		default:
			return errors.New("private runner detail")
		}
	}
	got, err := InspectMenubarLifecycle(context.Background(), home, 501, run)
	if calls != 4 || got != (MenubarLifecycleState{}) || err == nil || err.Error() != "launchctl observation unavailable" {
		t.Fatalf("calls = %d, observation = %+v, error = %v", calls, got, err)
	}
}

func TestMenubarProbeCancellationDuringRunner(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started := make(chan struct{})
	type outcome struct {
		state MenubarLifecycleState
		err   error
	}
	done := make(chan outcome, 1)
	go func() {
		state, err := InspectMenubarLifecycle(ctx, home, 501, func(ctx context.Context, _ io.Writer, _ ...string) error {
			close(started)
			<-ctx.Done()
			return ctx.Err()
		})
		done <- outcome{state, err}
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("runner did not start")
	}
	cancel()
	select {
	case got := <-done:
		if got.state != (MenubarLifecycleState{}) || got.err == nil || got.err.Error() != "launchctl observation canceled" {
			t.Fatalf("observation = %+v, error = %v", got.state, got.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("runner did not stop after cancellation")
	}
}

func TestMenubarServiceDetailRejectsWrongOrAmbiguousIdentity(t *testing.T) {
	for _, s := range []string{
		"gui/501/foreign = {\n\tpath = /x\n\tprogram = /y\n}",
		"gui/501/ai.sirsi.pantheon = {\n\tpath = /x\n\tpath = /other\n\tprogram = /y\n}",
		"gui/501/ai.sirsi.pantheon = {\n\tpath = /x\n\tprogram = relative\n}",
		"gui/501/ai.sirsi.pantheon = {\n\tpath = /x\n\tenvironment = {\n\t\tprogram = /y\n\t}\n}",
		"gui/501/ai.sirsi.pantheon = {\n\tpath = /x\n\tprogram = /y\n",
		"gui/501/ai.sirsi.pantheon = {\n\tpath =  /x\n\tprogram = /y\n}",
		"gui/501/ai.sirsi.pantheon = {\n\tpath = /x \n\tprogram = /y\n}",
		"gui/501/ai.sirsi.pantheon = {\n\tpath = /x\n\tprogram =  /y\n}",
		"gui/501/ai.sirsi.pantheon = {\n\tpath = /x\n\tprogram = /y \n}",
		"gui/501/ai.sirsi.pantheon = {\n\tpath = /x\n\tprogram = /y\ncontinuation\n}",
		"gui/501/ai.sirsi.pantheon = {\n\tpath = /x\n\tprogram = /y\n\tcontinuation\n}",
	} {
		if _, _, err := parseMenubarServiceDetail(s, "gui/501/ai.sirsi.pantheon"); err == nil {
			t.Errorf("accepted ambiguous service: %q", s)
		}
	}
}

func TestMenubarServiceDetailAcceptsNestedArrowSection(t *testing.T) {
	s := "gui/501/ai.sirsi.pantheon = {\n\tpath = /fixture/agent\n\tprogram = /fixture/app\n\tconstraints = {\n\t\t\"item\" => {\n\t\t\tkey = value\n\t\t}\n\t}\n}\n"
	path, program, err := parseMenubarServiceDetail(s, "gui/501/ai.sirsi.pantheon")
	if err != nil || path != "/fixture/agent" || program != "/fixture/app" {
		t.Fatalf("nested detail = %q %q %v", path, program, err)
	}
}
func TestMenubarProbeMalformed(t *testing.T) {
	for _, s := range []string{"", "gui/502 = {\n services = {\n }\n}", "gui/501 = {\n services = {\nwat 0 ai.sirsi.pantheon\n }\n}", "gui/501 = {\n services = {\n0 nope ai.sirsi.pantheon\n }\n}", "gui/501 = {\n services = {\n0 0 ai.sirsi.pantheon\n0 1 ai.sirsi.pantheon\n }\n}", "gui/501 = {\n services = {\n0 0 foreign\n", "gui/501 = {\n services = {\n }\n", "gui/501 = {\n nested = {\n services = {\n }\n }\n}", "gui/501 = {\n services = {\n0 0 extra ai.sirsi.pantheon\n }\n}"} {
		if _, err := parseMenubarDomain(s, "gui/501"); err == nil {
			t.Errorf("accepted list %q", s)
		}
	}
	for _, s := range []string{"", "disabled services = {\n\"x\" => unknown\n}\n", "disabled services = {\n\"x ai.sirsi.pantheon\" => enabled\n}\n", "disabled services = {\n\"x ai.sirsi.pantheon\" => enabled\n\"ai.sirsi.pantheon\" => true\n}\n", "disabled services = {\n\"x\" => TRUE\n}\n"} {
		if _, err := parseMenubarDisabled(s); err == nil {
			t.Errorf("accepted disabled %q", s)
		}
	}
}

func TestMenubarDomainRejectsTargetLikeMalformedRows(t *testing.T) {
	for _, label := range []string{`"ai.sirsi.pantheon"`, "ai.sirsi.pantheon,", `"ai.sirsi.pantheon-menubar"`, "ai.sirsi.pantheon-menubar,"} {
		s := "gui/501 = {\n services = {\n0 0 " + label + "\n }\n}\n"
		if _, err := parseMenubarDomain(s, "gui/501"); err == nil {
			t.Errorf("accepted ambiguous label %q", label)
		}
	}
	s := "gui/501 = {\n services = {\n0 0 ai.sirsi.pantheon-helper\n0 0 foreign label\n }\n}\n"
	if states, err := parseMenubarDomain(s, "gui/501"); err != nil || len(states) != 0 {
		t.Fatalf("legitimate foreign rows: %v %v", states, err)
	}
}

func TestMenubarDisabledRejectsTargetLikeMalformedKeys(t *testing.T) {
	for _, label := range []string{"foreign ai.sirsi.pantheon,", "ai.sirsi.pantheon,", "foreign ai.sirsi.pantheon-menubar,", "ai.sirsi.pantheon-menubar,", "ai.sirsi.pantheon ai.sirsi.pantheon-menubar,"} {
		s := "disabled services = {\n\"" + label + "\" => disabled\n}\n"
		if _, err := parseMenubarDisabled(s); err == nil {
			t.Errorf("accepted ambiguous disabled key %q", label)
		}
	}
	s := "disabled services = {\n\"ai.sirsi.pantheon-helper\" => disabled\n}\n"
	if values, err := parseMenubarDisabled(s); err != nil || len(values) != 0 {
		t.Fatalf("legitimate foreign key: %v %v", values, err)
	}
}
func TestMenubarProbeFailureAndSymlinks(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	runner := func(_ context.Context, w io.Writer, args ...string) error {
		if args[0] == "print" {
			_, err := io.WriteString(w, "gui/501 = {\n services = {\n }\n}\n")
			return err
		}
		_, err := io.WriteString(w, "disabled services = {\n}\n")
		return err
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(home, "Library")); err != nil {
		t.Fatal(err)
	}
	if _, err := InspectMenubarLifecycle(context.Background(), home, 501, runner); err == nil {
		t.Fatal("followed ancestor symlink")
	}
	if _, err := InspectMenubarLifecycle(context.Background(), home, 501, func(context.Context, io.Writer, ...string) error { return errors.New("secret") }); err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("runner error: %v", err)
	}
	if _, err := InspectMenubarLifecycle(context.Background(), home, 501, func(_ context.Context, w io.Writer, _ ...string) error {
		_, _ = io.WriteString(w, strings.Repeat("x", menubarProbeLimit+1))
		return nil
	}); err == nil {
		t.Fatal("accepted oversized output")
	}
}

func TestMenubarProbeLeafSymlinkAndCancellation(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, "Library", "LaunchAgents")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(home, "missing"), filepath.Join(dir, "ai.sirsi.pantheon.plist")); err != nil {
		t.Fatal(err)
	}
	if _, err := menubarProbePresence(filepath.Join(dir, "ai.sirsi.pantheon.plist")); err == nil {
		t.Fatal("accepted symlink leaf")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	runner := func(ctx context.Context, w io.Writer, args ...string) error {
		_, _ = io.WriteString(w, "gui/501 = {\n services = {\n }\n}\n")
		return nil
	}
	if _, err := InspectMenubarLifecycle(ctx, home, 501, runner); err == nil {
		t.Fatal("accepted canceled context")
	}
}

func TestMenubarProbeRequiresExistingAccountHome(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(home, "missing")
	calls := 0
	runner := func(context.Context, io.Writer, ...string) error { calls++; return nil }
	if _, err := InspectMenubarLifecycle(context.Background(), missing, 501, runner); err == nil || calls != 0 {
		t.Fatalf("missing home: err=%v runner calls=%d", err, calls)
	}
	if err := validateMenubarAccountHome(home, missing); err == nil {
		t.Fatal("accepted a home different from the account home")
	}
	if err := validateMenubarAccountHome(home, home); err != nil {
		t.Fatalf("matching existing home: %v", err)
	}
}
