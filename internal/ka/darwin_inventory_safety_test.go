package ka

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// An incomplete installed-app index must never be presented as authoritative.
// The paths and the only file read by this test are synthetic.
func TestDarwinInventoryRejectsIncompleteEvidence(t *testing.T) {
	for _, tc := range []struct {
		name                            string
		unreadableDir, unreadableBundle bool
	}{
		{name: "unreadable app directory", unreadableDir: true},
		{name: "unreadable app identity", unreadableBundle: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			apps := filepath.Join(root, "Applications")
			if err := os.Mkdir(apps, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(filepath.Join(apps, "Live.app"), 0700); err != nil {
				t.Fatal(err)
			}
			s := NewScanner()
			s.Provider = &DarwinProvider{}
			s.homeDir, s.appDirs, s.SkipBrew = root, []string{apps}, true
			s.DirReader = func(path string) ([]os.DirEntry, error) {
				if path != apps {
					t.Fatalf("unexpected read: %s", path)
				}
				if tc.unreadableDir {
					return nil, os.ErrPermission
				}
				return os.ReadDir(path)
			}
			s.ReadBundleIDFn = func(context.Context, string) (string, error) {
				if tc.unreadableBundle {
					return "", os.ErrPermission
				}
				return "com.example.live", nil
			}
			err := s.Provider.BuildInstalledIndex(context.Background(), s)
			if !errors.Is(err, os.ErrPermission) {
				t.Fatalf("incomplete inventory should fail with permission error, got %v", err)
			}
		})
	}
}

func TestDarwinInventoryAcceptsMissingOptionalUserApps(t *testing.T) {
	home := t.TempDir()
	s := NewScanner()
	s.Provider = &DarwinProvider{}
	s.homeDir, s.appDirs, s.SkipBrew = home, []string{filepath.Join(home, "Applications")}, true
	if err := s.Provider.BuildInstalledIndex(context.Background(), s); err != nil {
		t.Fatalf("missing optional user Applications: %v", err)
	}
}

func TestDarwinInventoryHealthyAndNestedReadFailure(t *testing.T) {
	root := t.TempDir()
	apps := filepath.Join(root, "Applications")
	nested := filepath.Join(apps, "Vendor")
	if err := os.MkdirAll(filepath.Join(nested, "Live.app"), 0700); err != nil {
		t.Fatal(err)
	}
	s := NewScanner()
	s.Provider = &DarwinProvider{}
	s.homeDir, s.appDirs, s.SkipBrew = root, []string{apps}, true
	s.ReadBundleIDFn = func(context.Context, string) (string, error) { return "com.example.live", nil }
	if err := s.Provider.BuildInstalledIndex(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	if !s.isInstalled("com.example.live", "com.example.live.plist") {
		t.Fatal("readable installed app was not recognized")
	}

	s = NewScanner()
	s.Provider = &DarwinProvider{}
	s.homeDir, s.appDirs, s.SkipBrew = root, []string{apps}, true
	s.DirReader = func(path string) ([]os.DirEntry, error) {
		if path == nested {
			return nil, os.ErrNotExist
		}
		if path != apps {
			t.Fatalf("unexpected read: %s", path)
		}
		return os.ReadDir(path)
	}
	if err := s.Provider.BuildInstalledIndex(context.Background(), s); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("disappearing nested directory should fail: %v", err)
	}
}

func TestScanCancellationDoesNotReturnPartialResult(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := NewScanner()
	s.homeDir = t.TempDir()
	s.SkipLaunchServices = true
	s.Provider = &TestMockProvider{Locations: []residualLocation{{Dir: "~/synthetic"}}}
	s.DirReader = func(string) ([]os.DirEntry, error) { cancel(); return nil, nil }
	ghosts, err := s.Scan(ctx, false)
	if !errors.Is(err, context.Canceled) || ghosts != nil {
		t.Fatalf("canceled scan: ghosts=%v err=%v", ghosts, err)
	}
}

func TestDarwinInventoryIncludesDeepInstalledApps(t *testing.T) {
	root := t.TempDir()
	apps := filepath.Join(root, "Applications")
	deep := filepath.Join(apps, "one", "two", "three", "four", "Live.app")
	if err := os.MkdirAll(deep, 0700); err != nil {
		t.Fatal(err)
	}
	s := NewScanner()
	s.Provider = &DarwinProvider{}
	s.homeDir, s.appDirs, s.SkipBrew = root, []string{apps}, true
	s.ReadBundleIDFn = func(_ context.Context, path string) (string, error) {
		if path != deep {
			t.Fatalf("unexpected app: %s", path)
		}
		return "com.example.live", nil
	}
	if err := s.Provider.BuildInstalledIndex(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	if !s.isInstalled("com.example.live", "com.example.live.plist") {
		t.Fatal("deeply nested installed app was missed")
	}
}

func TestDarwinInventoryRejectsFailedBrew(t *testing.T) {
	s := NewScanner()
	s.Provider = &DarwinProvider{}
	s.homeDir, s.appDirs = t.TempDir(), nil
	s.ExecCommand = func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
		return exec.CommandContext(ctx, "/usr/bin/false")
	}
	if err := s.Provider.BuildInstalledIndex(context.Background(), s); err == nil {
		t.Fatal("failed cask enumeration must make inventory unavailable")
	}
}

func TestDarwinInventoryAllowsAbsentBrewExecutable(t *testing.T) {
	s := NewScanner()
	s.Provider = &DarwinProvider{}
	s.homeDir, s.appDirs = t.TempDir(), nil
	s.ExecCommand = func(ctx context.Context, _ string, _ ...string) *exec.Cmd {
		return exec.CommandContext(ctx, "pantheon-fixture-brew-does-not-exist")
	}
	if err := s.Provider.BuildInstalledIndex(context.Background(), s); err != nil {
		t.Fatalf("absent optional brew executable: %v", err)
	}
}
