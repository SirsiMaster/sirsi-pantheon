package setup

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func fixtureFreshMenubarState() (MenubarLifecycleState, error) {
	job := MenubarLaunchState{Loaded: "absent", Disabled: "unset"}
	return MenubarLifecycleState{Canonical: job, Legacy: job}, nil
}

func fixtureBootstrap(_ string) error {
	if log := os.Getenv("FIXTURE_LAUNCHCTL_LOG"); log != "" {
		return os.WriteFile(log, []byte("load\n"), 0o600)
	}
	return nil
}

func TestInstallMenubarRejectsMismatchedHomeBeforeLock(t *testing.T) {
	if runtime.GOOS != "darwin" || os.Getuid() == 0 || os.Getuid() != os.Geteuid() {
		t.Skip("requires an ordinary macOS GUI user")
	}
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	result := InstallMenubar()
	if result.Status != StatusFailed || !strings.Contains(result.Message, "home unavailable") {
		t.Fatalf("mismatched home: %+v", result)
	}
	if _, err := os.Stat(filepath.Join(home, ".sirsi")); !os.IsNotExist(err) {
		t.Fatalf("mismatched home was modified: %v", err)
	}
}

// TestMain keeps every test off the real /Applications: a host with Pantheon.app installed would
// otherwise change what InstallMenubar does.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "setup-apps")
	if err != nil {
		panic(err)
	}
	installerAppsDir = dir
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func TestWriteMenubarAppBundle(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "sirsi-menubar-build")
	if err := os.WriteFile(src, []byte("BINARY-CONTENT"), 0o755); err != nil {
		t.Fatal(err)
	}
	bundle := filepath.Join(dir, "Sirsi Menubar.app")

	execPath, err := writeMenubarAppBundle(bundle, src)
	if err != nil {
		t.Fatalf("writeMenubarAppBundle: %v", err)
	}

	wantExec := filepath.Join(bundle, "Contents", "MacOS", "sirsi-menubar")
	if execPath != wantExec {
		t.Errorf("exec path = %q, want %q", execPath, wantExec)
	}
	got, err := os.ReadFile(execPath)
	if err != nil || string(got) != "BINARY-CONTENT" {
		t.Errorf("bundled binary content = %q (err %v)", got, err)
	}
	info, err := os.Stat(execPath)
	if err != nil || info.Mode().Perm()&0o100 == 0 {
		t.Errorf("bundled binary should be executable, mode=%v err=%v", info.Mode(), err)
	}

	plist, err := os.ReadFile(filepath.Join(bundle, "Contents", "Info.plist"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"<key>CFBundleIdentifier</key>",
		menubarTCCIdentifier, // ai.sirsi.pantheon — the stable TCC key
		"<key>CFBundleExecutable</key>",
		"sirsi-menubar",
		"<key>LSUIElement</key>", // agent app, no Dock icon
	} {
		if !strings.Contains(string(plist), want) {
			t.Errorf("Info.plist missing %q", want)
		}
	}
}

func TestWriteMenubarAppBundle_ReinstallReplacesCleanly(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "sirsi-menubar-build")
	bundle := filepath.Join(dir, "Sirsi Menubar.app")

	// First install.
	if err := os.WriteFile(src, []byte("v1"), 0o755); err != nil {
		t.Fatal(err)
	}
	execPath, err := writeMenubarAppBundle(bundle, src)
	if err != nil {
		t.Fatal(err)
	}

	// Reinstall with new content. The exec is os.Remove'd before the write so it
	// lands on a fresh inode (the AMFI stale-cdhash class fix) — assert the
	// reinstall path replaces cleanly with the new content, no error.
	if err := os.WriteFile(src, []byte("v2-newer-and-longer"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := writeMenubarAppBundle(bundle, src); err != nil {
		t.Fatalf("reinstall: %v", err)
	}
	got, _ := os.ReadFile(execPath)
	if string(got) != "v2-newer-and-longer" {
		t.Errorf("reinstall content = %q, want v2-newer-and-longer", got)
	}
}

func TestInstallerMenubarExec(t *testing.T) {
	apps := t.TempDir()
	if got := installerMenubarExec(apps); got != "" {
		t.Fatalf("no Pantheon.app: got %q, want empty", got)
	}
	macos := filepath.Join(apps, "Pantheon.app", "Contents", "MacOS")
	if err := os.MkdirAll(macos, 0o755); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(macos, "sirsi-menubar")
	if err := os.WriteFile(exe, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := installerMenubarExec(apps); got != "" {
		t.Fatalf("non-executable menubar: got %q, want empty", got)
	}
	if err := os.Chmod(exe, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := installerMenubarExec(apps); got != exe {
		t.Fatalf("got %q, want %q", got, exe)
	}
}

// A package installation has a bundled menubar but no standalone sibling on
// PATH. Use a private HOME and fake launchctl so this never touches live jobs.
func TestInstallMenubarUsesInstalledAppWithoutStandaloneBinary(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("LaunchAgent is macOS only")
	}
	home, apps, bin := t.TempDir(), t.TempDir(), t.TempDir()
	old := installerAppsDir
	installerAppsDir = apps
	t.Cleanup(func() { installerAppsDir = old })
	t.Setenv("HOME", home)
	t.Setenv("PATH", bin)
	log := filepath.Join(home, "launchctl.log")
	t.Setenv("FIXTURE_LAUNCHCTL_LOG", log)
	shim := "#!/bin/sh\nprintf '%s\\n' \"$1\" >> \"$FIXTURE_LAUNCHCTL_LOG\"\n"
	if err := os.WriteFile(filepath.Join(bin, "launchctl"), []byte(shim), 0o755); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(apps, "Pantheon.app", "Contents", "MacOS", "sirsi-menubar")
	if err := os.MkdirAll(filepath.Dir(exe), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, []byte("inert fixture"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := MenubarBinaryPath(); got != "" {
		t.Fatalf("fixture unexpectedly found standalone binary: %s", got)
	}
	observations := 0
	res := installMenubar(func() (MenubarLifecycleState, error) {
		observations++
		state, err := fixtureFreshMenubarState()
		if observations == 3 {
			state.Canonical.Loaded = "running"
			state.Canonical.PlistPresent = true
			state.Canonical.LoadedPlistPath = menubarPlistPath()
			state.Canonical.LoadedProgram = exe
		}
		return state, err
	}, fixtureBootstrap)
	if res.Status != StatusOK {
		t.Fatalf("installed app was not used: %+v", res)
	}
	plist, err := os.ReadFile(menubarPlistPath())
	if err != nil || !strings.Contains(string(plist), exe) {
		t.Fatalf("wrong agent target: %s %v", plist, err)
	}
	calls, err := os.ReadFile(log)
	if err != nil || string(calls) != "load\n" {
		t.Fatalf("unexpected fixture lifecycle: %q %v", calls, err)
	}
}

func TestInstallMenubarLeavesStandaloneBinaryUnchanged(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("LaunchAgent is macOS only")
	}
	home, bin, apps := t.TempDir(), t.TempDir(), t.TempDir()
	old := installerAppsDir
	installerAppsDir = apps
	t.Cleanup(func() { installerAppsDir = old })
	t.Setenv("HOME", home)
	t.Setenv("PATH", bin)
	exe := filepath.Join(bin, "sirsi-menubar")
	if err := os.WriteFile(exe, []byte("unaltered fixture"), 0o755); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(home, "codesign-called")
	t.Setenv("FIXTURE_CODESIGN_LOG", log)
	if err := os.WriteFile(filepath.Join(bin, "codesign"), []byte("#!/bin/sh\nprintf called > \"$FIXTURE_CODESIGN_LOG\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	observations := 0
	res := installMenubar(func() (MenubarLifecycleState, error) {
		observations++
		state, err := fixtureFreshMenubarState()
		if observations == 3 {
			state.Canonical.Loaded, state.Canonical.PlistPresent = "running", true
			state.Canonical.LoadedPlistPath, state.Canonical.LoadedProgram = menubarPlistPath(), exe
		}
		return state, err
	}, fixtureBootstrap)
	if res.Status != StatusOK {
		t.Fatalf("standalone setup failed: %+v", res)
	}
	if b, err := os.ReadFile(exe); err != nil || string(b) != "unaltered fixture" {
		t.Fatalf("standalone binary changed: %q %v", b, err)
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Fatalf("codesign was called: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, "Applications")); !os.IsNotExist(err) {
		t.Fatalf("user application bundle was created: %v", err)
	}
}

func TestLaunchRecognizesRegisteredStandaloneWithoutDuplicate(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("menubar is macOS only")
	}
	home, bin, apps := t.TempDir(), t.TempDir(), t.TempDir()
	old := installerAppsDir
	installerAppsDir = apps
	t.Cleanup(func() { installerAppsDir = old })
	t.Setenv("HOME", home)
	t.Setenv("PATH", bin)
	exe := filepath.Join(bin, "sirsi-menubar")
	if err := os.WriteFile(exe, []byte("fixture"), 0o755); err != nil {
		t.Fatal(err)
	}
	state, _ := fixtureFreshMenubarState()
	state.Canonical.Loaded, state.Canonical.PlistPresent = "running", true
	state.Canonical.LoadedPlistPath, state.Canonical.LoadedProgram = menubarPlistPath(), exe
	installs, launches := 0, 0
	msg, err := launchSurfaceWithOperations(SurfaceMenubar, func() (MenubarLifecycleState, error) { return state, nil }, func() InstallResult {
		installs++
		return InstallResult{Status: StatusOK}
	}, func(string) error { launches++; return nil })
	if err != nil || !strings.Contains(msg, "already running") || installs != 0 || launches != 0 {
		t.Fatalf("result = %q, %v; installs=%d launches=%d", msg, err, installs, launches)
	}
}

func TestInstallMenubarPreservesQuarantine(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("LaunchAgent is macOS only")
	}
	home, apps, bin := t.TempDir(), t.TempDir(), t.TempDir()
	old := installerAppsDir
	installerAppsDir = apps
	t.Cleanup(func() { installerAppsDir = old })
	t.Setenv("HOME", home)
	t.Setenv("PATH", bin)
	log := filepath.Join(home, "launchctl.log")
	t.Setenv("FIXTURE_LAUNCHCTL_LOG", log)
	if err := os.WriteFile(filepath.Join(bin, "launchctl"), []byte("#!/bin/sh\nprintf '%s\\n' \"$1\" >> \"$FIXTURE_LAUNCHCTL_LOG\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(apps, "Pantheon.app", "Contents", "MacOS", "sirsi-menubar")
	if err := os.MkdirAll(filepath.Dir(exe), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, []byte("inert fixture"), 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(home, ".sirsi", "menubar-quarantine")
	if err := os.MkdirAll(filepath.Dir(marker), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, []byte("preserve intent"), 0o600); err != nil {
		t.Fatal(err)
	}
	res := installMenubar(fixtureFreshMenubarState, fixtureBootstrap)
	if res.Status != StatusSkipped || !res.IntentionalSkip {
		t.Fatalf("quarantined setup should stand down: %+v", res)
	}
	if b, err := os.ReadFile(marker); err != nil || string(b) != "preserve intent" {
		t.Fatalf("marker changed: %q %v", b, err)
	}
	if _, err := os.Stat(menubarPlistPath()); !os.IsNotExist(err) {
		t.Fatalf("agent written during quarantine: %v", err)
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Fatalf("launchctl called during quarantine: %v", err)
	}
}

func TestInstallMenubarReportsPartialPublicationWhenQuarantineAppears(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("LaunchAgent is macOS only")
	}
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	apps := t.TempDir()
	old := installerAppsDir
	installerAppsDir = apps
	t.Cleanup(func() { installerAppsDir = old })
	t.Setenv("HOME", home)
	exe := filepath.Join(apps, "Pantheon.app", "Contents", "MacOS", "sirsi-menubar")
	if err := os.MkdirAll(filepath.Dir(exe), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, []byte("fixture"), 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(home, ".sirsi", "menubar-quarantine")
	bootstrapCalls := 0
	res := installMenubarWithPublisher(fixtureFreshMenubarState, func(string) error {
		bootstrapCalls++
		return nil
	}, func(path string, content []byte) (*os.File, error) {
		identity, err := publishFreshMenubarPlistWithIdentity(path, content)
		if err != nil {
			return nil, err
		}
		if err = os.MkdirAll(filepath.Dir(marker), 0o700); err == nil {
			err = os.WriteFile(marker, []byte("stop"), 0o600)
		}
		if err != nil {
			_ = identity.Close()
			return nil, err
		}
		return identity, nil
	})
	if res.Status != StatusSkipped || res.IntentionalSkip || !strings.Contains(res.Message, "quarantined during setup") || bootstrapCalls != 0 {
		t.Fatalf("partial publication = %+v, bootstrap calls = %d", res, bootstrapCalls)
	}
	if _, err := os.Stat(menubarPlistPath()); err != nil {
		t.Fatalf("published fixture plist missing: %v", err)
	}
	if b, err := os.ReadFile(marker); err != nil || string(b) != "stop" {
		t.Fatalf("quarantine marker changed: %q %v", b, err)
	}
}

func TestInstallMenubarPreservesExistingJobsAndPlists(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("LaunchAgent is macOS only")
	}
	for _, which := range []string{"canonical-running", "legacy-stopped", "canonical-plist", "legacy-disabled"} {
		t.Run(which, func(t *testing.T) {
			home, apps, bin := t.TempDir(), t.TempDir(), t.TempDir()
			old := installerAppsDir
			installerAppsDir = apps
			t.Cleanup(func() { installerAppsDir = old })
			t.Setenv("HOME", home)
			t.Setenv("PATH", bin)
			log := filepath.Join(home, "launchctl.log")
			t.Setenv("FIXTURE_LAUNCHCTL_LOG", log)
			if err := os.WriteFile(filepath.Join(bin, "launchctl"), []byte("#!/bin/sh\nprintf called > \"$FIXTURE_LAUNCHCTL_LOG\"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			exe := filepath.Join(apps, "Pantheon.app", "Contents", "MacOS", "sirsi-menubar")
			if err := os.MkdirAll(filepath.Dir(exe), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(exe, []byte("fixture"), 0o755); err != nil {
				t.Fatal(err)
			}
			state, _ := fixtureFreshMenubarState()
			switch which {
			case "canonical-running":
				state.Canonical.Loaded = "running"
			case "legacy-stopped":
				state.Legacy.Loaded = "stopped"
			case "canonical-plist":
				state.Canonical.PlistPresent = true
				if err := os.MkdirAll(filepath.Dir(menubarPlistPath()), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(menubarPlistPath(), []byte("preserve"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "legacy-disabled":
				state.Legacy.Disabled = "true"
			}
			res := installMenubar(func() (MenubarLifecycleState, error) { return state, nil }, fixtureBootstrap)
			if res.Status != StatusSkipped || res.IntentionalSkip {
				t.Fatalf("existing state not preserved: %+v", res)
			}
			if _, err := os.Stat(log); !os.IsNotExist(err) {
				t.Fatalf("launchctl was called: %v", err)
			}
			if which == "canonical-plist" {
				if b, err := os.ReadFile(menubarPlistPath()); err != nil || string(b) != "preserve" {
					t.Fatalf("existing plist changed: %q %v", b, err)
				}
			} else if _, err := os.Stat(menubarPlistPath()); !os.IsNotExist(err) {
				t.Fatalf("new plist written: %v", err)
			}
		})
	}
}

func TestInstallMenubarDoesNotOverwritePlistAppearingAfterInspection(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("LaunchAgent is macOS only")
	}
	home, apps, bin := t.TempDir(), t.TempDir(), t.TempDir()
	old := installerAppsDir
	installerAppsDir = apps
	t.Cleanup(func() { installerAppsDir = old })
	t.Setenv("HOME", home)
	t.Setenv("PATH", bin)
	log := filepath.Join(home, "launchctl.log")
	t.Setenv("FIXTURE_LAUNCHCTL_LOG", log)
	if err := os.WriteFile(filepath.Join(bin, "launchctl"), []byte("#!/bin/sh\nprintf called > \"$FIXTURE_LAUNCHCTL_LOG\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(apps, "Pantheon.app", "Contents", "MacOS", "sirsi-menubar")
	if err := os.MkdirAll(filepath.Dir(exe), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, []byte("fixture"), 0o755); err != nil {
		t.Fatal(err)
	}
	observations := 0
	res := installMenubar(func() (MenubarLifecycleState, error) {
		observations++
		state, err := fixtureFreshMenubarState()
		if observations == 2 {
			if e := os.WriteFile(menubarPlistPath(), []byte("concurrent"), 0o600); e != nil {
				return state, e
			}
		}
		return state, err
	}, fixtureBootstrap)
	if res.Status != StatusFailed {
		t.Fatalf("expected exclusive-create failure: %+v", res)
	}
	if b, err := os.ReadFile(menubarPlistPath()); err != nil || string(b) != "concurrent" {
		t.Fatalf("concurrent plist changed: %q %v", b, err)
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Fatalf("launchctl called after collision: %v", err)
	}
}

func TestPublishFreshMenubarPlistDoesNotReplaceExisting(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agent.plist")
	if err := publishFreshMenubarPlist(path, []byte("complete")); err != nil {
		t.Fatal(err)
	}
	if err := publishFreshMenubarPlist(path, []byte("replacement")); err == nil {
		t.Fatal("replaced an existing plist")
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "complete" {
		t.Fatalf("plist changed: %q %v", got, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != "agent.plist" {
		t.Fatalf("temporary file remains: %v %v", entries, err)
	}
}

func TestInstallMenubarDoesNotReplayUnknownBootstrap(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("LaunchAgent is macOS only")
	}
	home, apps := t.TempDir(), t.TempDir()
	old := installerAppsDir
	installerAppsDir = apps
	t.Cleanup(func() { installerAppsDir = old })
	t.Setenv("HOME", home)
	exe := filepath.Join(apps, "Pantheon.app", "Contents", "MacOS", "sirsi-menubar")
	if err := os.MkdirAll(filepath.Dir(exe), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, []byte("fixture"), 0o755); err != nil {
		t.Fatal(err)
	}
	calls := 0
	bootstrap := func(string) error { calls++; return fmt.Errorf("lost result") }
	probe := func() (MenubarLifecycleState, error) {
		state, err := fixtureFreshMenubarState()
		if _, statErr := os.Lstat(menubarPlistPath()); statErr == nil {
			state.Canonical.PlistPresent = true
		}
		return state, err
	}
	first := installMenubar(probe, bootstrap)
	if first.Status != StatusFailed || !strings.Contains(first.Message, "outcome unknown") {
		t.Fatalf("unknown result was not reported: %+v", first)
	}
	second := installMenubar(probe, bootstrap)
	if second.Status != StatusSkipped || second.IntentionalSkip || calls != 1 {
		t.Fatalf("uncertain attempt replayed: second=%+v calls=%d", second, calls)
	}
}

func TestInstallMenubarRequiresObservedBootstrap(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("LaunchAgent is macOS only")
	}
	home, apps := t.TempDir(), t.TempDir()
	old := installerAppsDir
	installerAppsDir = apps
	t.Cleanup(func() { installerAppsDir = old })
	t.Setenv("HOME", home)
	exe := filepath.Join(apps, "Pantheon.app", "Contents", "MacOS", "sirsi-menubar")
	if err := os.MkdirAll(filepath.Dir(exe), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, []byte("fixture"), 0o755); err != nil {
		t.Fatal(err)
	}
	res := installMenubar(fixtureFreshMenubarState, func(string) error { return nil })
	if res.Status != StatusFailed || !strings.Contains(res.Message, "could not be verified") {
		t.Fatalf("unobserved registration reported as successful: %+v", res)
	}
}

func TestInstallMenubarRejectsDifferentRegisteredProgram(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("LaunchAgent is macOS only")
	}
	home, apps := t.TempDir(), t.TempDir()
	old := installerAppsDir
	installerAppsDir = apps
	t.Cleanup(func() { installerAppsDir = old })
	t.Setenv("HOME", home)
	exe := filepath.Join(apps, "Pantheon.app", "Contents", "MacOS", "sirsi-menubar")
	if err := os.MkdirAll(filepath.Dir(exe), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, []byte("fixture"), 0o755); err != nil {
		t.Fatal(err)
	}
	observations := 0
	res := installMenubar(func() (MenubarLifecycleState, error) {
		observations++
		state, err := fixtureFreshMenubarState()
		if observations == 3 {
			state.Canonical.Loaded = "running"
			state.Canonical.PlistPresent = true
			state.Canonical.LoadedPlistPath = menubarPlistPath()
			state.Canonical.LoadedProgram = "/different/program"
		}
		return state, err
	}, func(string) error { return nil })
	if res.Status != StatusFailed || !strings.Contains(res.Message, "could not be verified") {
		t.Fatalf("different registered program accepted: %+v", res)
	}
}

func TestInstallMenubarReportsRegisteredButStopped(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("LaunchAgent is macOS only")
	}
	home, apps := t.TempDir(), t.TempDir()
	old := installerAppsDir
	installerAppsDir = apps
	t.Cleanup(func() { installerAppsDir = old })
	t.Setenv("HOME", home)
	exe := filepath.Join(apps, "Pantheon.app", "Contents", "MacOS", "sirsi-menubar")
	if err := os.MkdirAll(filepath.Dir(exe), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, []byte("fixture"), 0o755); err != nil {
		t.Fatal(err)
	}
	observations := 0
	res := installMenubar(func() (MenubarLifecycleState, error) {
		observations++
		state, err := fixtureFreshMenubarState()
		if observations == 3 {
			state.Canonical.Loaded, state.Canonical.PlistPresent = "stopped", true
			state.Canonical.LoadedPlistPath, state.Canonical.LoadedProgram = menubarPlistPath(), exe
		}
		return state, err
	}, func(string) error { return nil })
	if res.Status != StatusFailed || !strings.Contains(res.Message, "not running") {
		t.Fatalf("stopped agent reported as successful: %+v", res)
	}
}

func TestLaunchMenubarPreservesQuarantineAndPreference(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("menubar launch is macOS only")
	}
	home, bin := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", bin)
	if err := os.WriteFile(filepath.Join(bin, "open"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(home, ".sirsi", "menubar-quarantine")
	if err := os.MkdirAll(filepath.Dir(marker), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, []byte("preserve intent"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(menubarPlistPath()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(menubarPlistPath(), []byte("inert plist"), 0o600); err != nil {
		t.Fatal(err)
	}
	inspected, installed, launched := false, false, false
	_, err := launchSurfaceResolved(SurfaceMenubar, func() (MenubarLifecycleState, error) {
		inspected = true
		return fixtureFreshMenubarState()
	}, "", func() InstallResult { installed = true; return InstallResult{Status: StatusOK} }, func(string) error { launched = true; return nil })
	if err == nil || !strings.Contains(err.Error(), "quarantined") || inspected || installed || launched {
		t.Fatalf("quarantine decision: err=%v inspected=%v installed=%v launched=%v", err, inspected, installed, launched)
	}
	if _, err := LaunchSurface(SurfaceMenubar); err == nil || !strings.Contains(err.Error(), "mismatched") {
		t.Fatalf("public entry did not reject mismatched HOME: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".sirsi", "menubar-lifecycle.lock")); !os.IsNotExist(err) {
		t.Fatalf("mismatched HOME created lifecycle lock: %v", err)
	}
	if _, err := os.Stat(surfacePrefPath()); !os.IsNotExist(err) {
		t.Fatalf("preference written on refusal: %v", err)
	}
	if b, err := os.ReadFile(marker); err != nil || string(b) != "preserve intent" {
		t.Fatalf("marker changed: %q %v", b, err)
	}
}

func TestLaunchGUIFallbackPreservesMenubarQuarantine(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("GUI fallback is macOS only")
	}
	home, bin := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", bin)
	log := filepath.Join(home, "open-called")
	t.Setenv("FIXTURE_OPEN_LOG", log)
	if err := os.WriteFile(filepath.Join(bin, "open"), []byte("#!/bin/sh\nprintf called > \"$FIXTURE_OPEN_LOG\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if GUIBinaryPath() != "" {
		t.Fatal("fixture unexpectedly found a GUI binary")
	}
	marker := filepath.Join(home, ".sirsi", "menubar-quarantine")
	if err := os.MkdirAll(filepath.Dir(marker), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, []byte("preserve intent"), 0o600); err != nil {
		t.Fatal(err)
	}
	inspected, installed, launched := false, false, false
	_, err := launchSurfaceResolved(SurfaceGUI, func() (MenubarLifecycleState, error) {
		inspected = true
		return fixtureFreshMenubarState()
	}, "", func() InstallResult { installed = true; return InstallResult{Status: StatusOK} }, func(string) error { launched = true; return nil })
	if err == nil || !strings.Contains(err.Error(), "quarantined") || inspected || installed || launched {
		t.Fatalf("quarantine fallback: err=%v inspected=%v installed=%v launched=%v", err, inspected, installed, launched)
	}
	if _, err := LaunchSurface(SurfaceGUI); err == nil || !strings.Contains(err.Error(), "mismatched") {
		t.Fatalf("public fallback did not reject mismatched HOME: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".sirsi", "menubar-lifecycle.lock")); !os.IsNotExist(err) {
		t.Fatalf("mismatched HOME created lifecycle lock: %v", err)
	}
	if _, err := os.Stat(surfacePrefPath()); !os.IsNotExist(err) {
		t.Fatalf("preference written on refusal: %v", err)
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Fatalf("open called during quarantine: %v", err)
	}
}

func TestLaunchGUIFallbackReportsStartFailure(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("GUI fallback is macOS only")
	}
	home, bin, apps := t.TempDir(), t.TempDir(), t.TempDir()
	old := installerAppsDir
	installerAppsDir = apps
	t.Cleanup(func() { installerAppsDir = old })
	t.Setenv("HOME", home)
	t.Setenv("PATH", bin)
	exe := filepath.Join(apps, "Pantheon.app", "Contents", "MacOS", "sirsi-menubar")
	if err := os.MkdirAll(filepath.Dir(exe), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, []byte("fixture"), 0o755); err != nil {
		t.Fatal(err)
	}
	if GUIBinaryPath() != "" {
		t.Fatal("fixture unexpectedly found a GUI binary")
	}
	if err := SaveActiveSurface(SurfaceCLI); err != nil {
		t.Fatal(err)
	}
	if _, err := launchSurfaceWithOperations(SurfaceGUI, fixtureFreshMenubarState, nil, func(got string) error {
		if got != exe {
			t.Fatalf("unexpected executable: %q", got)
		}
		return fmt.Errorf("fixture start failed")
	}); err == nil {
		t.Fatal("failed start was reported as successful")
	}
	if got := ActiveSurface(); got != SurfaceCLI {
		t.Fatalf("failed launch changed the active surface to %q", got)
	}
}

func TestLaunchMenubarOnceStartsOnlyFixtureWithSafeSearchPath(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", ":relative:/usr/bin:/bin")
	output := filepath.Join(home, "fixture-output")
	t.Setenv("FIXTURE_OUTPUT", output)
	program := filepath.Join(home, "fixture-menubar")
	if err := os.WriteFile(program, []byte("#!/bin/sh\nprintf '%s' \"$PATH\" > \"$FIXTURE_OUTPUT\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := launchMenubarOnce(program); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	var got []byte
	for {
		var err error
		got, err = os.ReadFile(output)
		if err == nil && len(got) != 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("fixture did not run: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	path := string(got)
	if strings.Contains(path, ":relative:") || strings.HasPrefix(path, ":") || !strings.Contains(path, filepath.Join(home, ".local", "bin")) || !strings.Contains(path, "/opt/homebrew/bin") {
		t.Fatalf("unexpected child PATH: %q", path)
	}
}

func TestLaunchMenubarPreservesStoppedAgent(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("menubar launch is macOS only")
	}
	home, bin := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", bin)
	if err := os.WriteFile(filepath.Join(bin, "open"), []byte("#!/bin/sh\nexit 42\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(menubarPlistPath()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(menubarPlistPath(), []byte("inert plist"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := SaveActiveSurface(SurfaceCLI); err != nil {
		t.Fatal(err)
	}
	state, _ := fixtureFreshMenubarState()
	state.Canonical.Loaded, state.Canonical.PlistPresent = "stopped", true
	if _, err := launchSurface(SurfaceMenubar, func() (MenubarLifecycleState, error) { return state, nil }); err == nil {
		t.Fatal("stopped agent was reported as launched")
	}
	if got := ActiveSurface(); got != SurfaceCLI {
		t.Fatalf("failed launch changed the active surface to %q", got)
	}
}

func TestSurfaceFallbackPreservesDisabledAndLegacyAgents(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("menubar launch is macOS only")
	}
	for _, surface := range []Surface{SurfaceGUI, SurfaceMenubar} {
		for _, which := range []string{"canonical-disabled", "legacy-running", "legacy-plist", "canonical-stopped", "unknown"} {
			t.Run(string(surface)+"/"+which, func(t *testing.T) {
				home, bin := t.TempDir(), t.TempDir()
				t.Setenv("HOME", home)
				t.Setenv("PATH", bin)
				log := filepath.Join(home, "open-called")
				t.Setenv("FIXTURE_OPEN_LOG", log)
				if err := os.WriteFile(filepath.Join(bin, "open"), []byte("#!/bin/sh\nprintf called > \"$FIXTURE_OPEN_LOG\"\n"), 0o755); err != nil {
					t.Fatal(err)
				}
				state, _ := fixtureFreshMenubarState()
				switch which {
				case "canonical-disabled":
					state.Canonical.Disabled = "true"
				case "legacy-running":
					state.Legacy.Loaded = "running"
				case "legacy-plist":
					state.Legacy.PlistPresent = true
				case "canonical-stopped":
					state.Canonical.Loaded = "stopped"
				case "unknown":
					state.Canonical.Disabled = "unknown"
				}
				if err := SaveActiveSurface(SurfaceCLI); err != nil {
					t.Fatal(err)
				}
				if _, err := launchSurface(surface, func() (MenubarLifecycleState, error) { return state, nil }); err == nil {
					t.Fatal("existing stop or legacy configuration ignored")
				}
				if got := ActiveSurface(); got != SurfaceCLI {
					t.Fatalf("preference changed to %q", got)
				}
				if _, err := os.Stat(log); !os.IsNotExist(err) {
					t.Fatalf("open called: %v", err)
				}
			})
		}
	}
}

func TestSuccessfulMenubarLaunchRequestsSavePreference(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("menubar launch is macOS only")
	}
	for _, surface := range []Surface{SurfaceGUI, SurfaceMenubar} {
		t.Run(string(surface), func(t *testing.T) {
			home, bin, apps := t.TempDir(), t.TempDir(), t.TempDir()
			old := installerAppsDir
			installerAppsDir = apps
			t.Cleanup(func() { installerAppsDir = old })
			t.Setenv("HOME", home)
			t.Setenv("PATH", bin)
			exe := filepath.Join(apps, "Pantheon.app", "Contents", "MacOS", "sirsi-menubar")
			if err := os.MkdirAll(filepath.Dir(exe), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(exe, []byte("fixture"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(bin, "open"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			if surface == SurfaceGUI && GUIBinaryPath() != "" {
				t.Fatal("fixture unexpectedly found a GUI binary")
			}
			inspect := fixtureFreshMenubarState
			wantMessage := "requested"
			if surface == SurfaceMenubar {
				if err := os.MkdirAll(filepath.Dir(menubarPlistPath()), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(menubarPlistPath(), []byte("inert plist"), 0o600); err != nil {
					t.Fatal(err)
				}
				inspect = func() (MenubarLifecycleState, error) {
					state, err := fixtureFreshMenubarState()
					state.Canonical.Loaded, state.Canonical.PlistPresent = "running", true
					state.Canonical.LoadedPlistPath, state.Canonical.LoadedProgram = menubarPlistPath(), exe
					return state, err
				}
				wantMessage = "already running"
			}
			installs := 0
			launches := 0
			msg, err := launchSurfaceWithOperations(surface, inspect, func() InstallResult {
				installs++
				return InstallResult{Surface: SurfaceMenubar, Status: StatusOK, Message: "agent registered"}
			}, func(got string) error {
				launches++
				if got != exe {
					t.Fatalf("unexpected executable: %q", got)
				}
				return nil
			})
			if err != nil || !strings.Contains(msg, wantMessage) {
				t.Fatalf("launch request = %q, %v", msg, err)
			}
			if got := ActiveSurface(); got != surface {
				t.Fatalf("active surface = %q, want %q", got, surface)
			}
			if installs != 0 || (surface == SurfaceGUI && launches != 1) || (surface == SurfaceMenubar && launches != 0) {
				t.Fatalf("unexpected requests: installs=%d launches=%d", installs, launches)
			}
		})
	}
}

func TestFreshMenubarUsesOneRegistrationRequest(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("menubar launch is macOS only")
	}
	home, bin := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", bin)
	log := filepath.Join(home, "unexpected-open")
	t.Setenv("FIXTURE_OPEN_LOG", log)
	if err := os.WriteFile(filepath.Join(bin, "open"), []byte("#!/bin/sh\nprintf called > \"$FIXTURE_OPEN_LOG\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	calls := 0
	msg, err := launchSurfaceWithInstall(SurfaceMenubar, fixtureFreshMenubarState, func() InstallResult {
		calls++
		return InstallResult{Surface: SurfaceMenubar, Status: StatusOK, Message: "agent registered"}
	})
	if err != nil || calls != 1 || !strings.Contains(msg, "requested") {
		t.Fatalf("launch = %q, %v; registration calls = %d", msg, err, calls)
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Fatalf("unexpected separate open: %v", err)
	}
}

func TestInstallMenubarDoesNotLoadAfterQuarantineAppears(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("LaunchAgent is macOS only")
	}
	home, apps, bin := t.TempDir(), t.TempDir(), t.TempDir()
	old := installerAppsDir
	installerAppsDir = apps
	t.Cleanup(func() { installerAppsDir = old })
	t.Setenv("HOME", home)
	t.Setenv("PATH", bin)
	marker := filepath.Join(home, ".sirsi", "menubar-quarantine")
	if err := os.MkdirAll(filepath.Dir(marker), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FIXTURE_MARKER", marker)
	log := filepath.Join(home, "launchctl.log")
	t.Setenv("FIXTURE_LAUNCHCTL_LOG", log)
	shim := "#!/bin/sh\nprintf '%s\\n' \"$1\" >> \"$FIXTURE_LAUNCHCTL_LOG\"\n"
	if err := os.WriteFile(filepath.Join(bin, "launchctl"), []byte(shim), 0o755); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(apps, "Pantheon.app", "Contents", "MacOS", "sirsi-menubar")
	if err := os.MkdirAll(filepath.Dir(exe), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, []byte("inert fixture"), 0o755); err != nil {
		t.Fatal(err)
	}
	observations := 0
	res := installMenubar(func() (MenubarLifecycleState, error) {
		observations++
		state, err := fixtureFreshMenubarState()
		if observations == 2 {
			if e := os.WriteFile(marker, []byte("quarantine"), 0o600); e != nil {
				return state, e
			}
			state.Quarantined = true
		}
		return state, err
	}, fixtureBootstrap)
	if res.Status == StatusOK {
		t.Fatalf("success reported after quarantine: %+v", res)
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Fatalf("launchctl called after quarantine: %v", err)
	}
	if b, err := os.ReadFile(marker); err != nil || string(b) != "quarantine" {
		t.Fatalf("marker changed: %q %v", b, err)
	}
}

func TestMenubarAppInfoPlist_StableIdentity(t *testing.T) {
	// The whole point: the bundle id is the stable ai.sirsi.pantheon so TCC
	// treats reinstalls as the same app (matches the Pantheon.app + LaunchAgent
	// label).
	plist := menubarAppInfoPlist()
	if !strings.Contains(plist, "<string>ai.sirsi.pantheon</string>") {
		t.Error("Info.plist must carry the stable CFBundleIdentifier ai.sirsi.pantheon")
	}
	if menubarTCCIdentifier != menubarPlistLabel {
		t.Errorf("bundle id %q should match LaunchAgent label %q for one TCC identity",
			menubarTCCIdentifier, menubarPlistLabel)
	}
}
