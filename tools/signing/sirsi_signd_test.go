package signing_test

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Any daemon change requires an explicit fixture safety review before these
// tests may execute it, including changes that use absolute host tool paths.
const reviewedSigndSHA256 = "c33ba3270d895b8fe99f6b7b81de1672b92c9cbf856a3d8710d73f11b73c6480"

func reviewedFixtureDaemon(src []byte) bool {
	return fmt.Sprintf("%x", sha256.Sum256(src)) == reviewedSigndSHA256
}

func mustFixtureWrite(t *testing.T, path string, data []byte, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, data, mode); err != nil {
		t.Fatalf("write fixture %s: %v", path, err)
	}
}

// Verify every shim immediately before launching the isolated daemon. Missing,
// replaced or non-executable shims must never fall through to host tools.
func verifyFixtureShims(bin string, expected map[string]string) error {
	for name, contents := range expected {
		path := filepath.Join(bin, name)
		info, err := os.Lstat(path)
		if err != nil {
			return fmt.Errorf("fixture shim %s: %w", name, err)
		}
		if !info.Mode().IsRegular() || info.Mode().Perm()&0o100 == 0 {
			return fmt.Errorf("fixture shim %s is not an executable regular file", name)
		}
		got, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("read fixture shim %s: %w", name, err)
		}
		if string(got) != contents {
			return fmt.Errorf("fixture shim %s has changed", name)
		}
	}
	return nil
}

func fixturePathAllowed(path string) bool { return path != "" && !strings.Contains(path, ":") }

var fixtureZshStartupPaths = []string{
	"/etc/zshenv",
	"/etc/zsh/zshenv",
	"/private/var/db/ManagedConfigurationFiles/com.apple.zsh/etc/zshenv",
}

// zsh reads a system zshenv even with -f. A fixture cannot treat host startup
// code as isolated; decline to launch when a known system path exists.
func fixtureStartupFilesAbsent(paths []string) error {
	for _, path := range paths {
		if _, err := os.Lstat(path); err == nil {
			return fmt.Errorf("fixture cannot use zsh with system startup file %s", path)
		} else if !os.IsNotExist(err) {
			return fmt.Errorf("inspect zsh startup file %s: %w", path, err)
		}
	}
	return nil
}

// Only these non-signing utilities are exposed to the shell. The fixture PATH
// contains no host directory, so a missing shim cannot fall through to one.
func installFixtureUtilities(bin string) (map[string]string, error) {
	links := make(map[string]string)
	for _, name := range []string{"awk", "cat", "chmod", "cut", "date", "find", "grep", "head", "ls", "mkdir", "mktemp", "mv", "perl", "rm", "rmdir", "sed", "sh", "shasum", "sleep", "sort", "touch", "tr", "xargs"} {
		var target string
		for _, dir := range []string{"/usr/bin", "/bin"} {
			p := filepath.Join(dir, name)
			if _, err := exec.LookPath(p); err == nil {
				target = p
				break
			}
		}
		if target == "" {
			return nil, fmt.Errorf("fixture utility %s unavailable in trusted system paths", name)
		}
		if err := os.Symlink(target, filepath.Join(bin, name)); err != nil {
			return nil, fmt.Errorf("link fixture utility %s: %w", name, err)
		}
		links[name] = target
	}
	return links, nil
}

func verifyFixtureUtilities(bin string, links map[string]string) error {
	for name, target := range links {
		got, err := os.Readlink(filepath.Join(bin, name))
		if err != nil || got != target {
			return fmt.Errorf("fixture utility %s is missing or changed", name)
		}
	}
	return nil
}

func fixtureEnvAllowed(entries []string) bool {
	for _, entry := range entries {
		if !strings.HasPrefix(entry, "SIRSI_SIGND_KEEP_DAYS=") {
			return false
		}
	}
	return true
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }

func fixtureSystemZsh(t *testing.T) string {
	t.Helper()
	for _, path := range []string{"/bin/zsh", "/usr/bin/zsh"} {
		if _, err := exec.LookPath(path); err == nil {
			if err := fixtureStartupFilesAbsent(fixtureZshStartupPaths); err != nil {
				t.Fatal(err)
			}
			return path
		}
	}
	t.Skip("signing fixtures require system zsh")
	return ""
}

func TestFixtureShimValidation(t *testing.T) {
	const want = "#!/bin/sh\nexit 97\n"
	for _, tc := range []struct {
		name string
		make func(t *testing.T, path string)
		good bool
	}{
		{"valid", func(t *testing.T, p string) { mustFixtureWrite(t, p, []byte(want), 0o700) }, true},
		{"missing", func(*testing.T, string) {}, false},
		{"non-executable", func(t *testing.T, p string) { mustFixtureWrite(t, p, []byte(want), 0o600) }, false},
		{"owner-not-executable", func(t *testing.T, p string) {
			mustFixtureWrite(t, p, []byte(want), 0o700)
			if err := os.Chmod(p, 0o011); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"replaced", func(t *testing.T, p string) { mustFixtureWrite(t, p, []byte("different"), 0o700) }, false},
		{"symlink", func(t *testing.T, p string) {
			target := filepath.Join(filepath.Dir(p), "target")
			mustFixtureWrite(t, target, []byte(want), 0o700)
			if err := os.Symlink(target, p); err != nil {
				t.Fatal(err)
			}
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := t.TempDir()
			tc.make(t, filepath.Join(bin, "codesign"))
			if err := verifyFixtureShims(bin, map[string]string{"codesign": want}); (err == nil) != tc.good {
				t.Fatalf("verifyFixtureShims: %v; want success=%t", err, tc.good)
			}
		})
	}
}

func TestFixtureEnvironmentRejectsOverrides(t *testing.T) {
	if !fixtureEnvAllowed([]string{"SIRSI_SIGND_KEEP_DAYS=14"}) {
		t.Fatal("expected supported fixture option")
	}
	for _, entry := range []string{"HOME=/tmp/other", "PATH=/usr/bin", "DYLD_INSERT_LIBRARIES=/tmp/lib"} {
		if fixtureEnvAllowed([]string{entry}) {
			t.Fatalf("unexpectedly accepted %q", entry)
		}
	}
	if got := shellQuote("a'b $c"); got != `'a'\''b $c'` {
		t.Fatalf("shellQuote = %q", got)
	}
	if fixturePathAllowed("/tmp/a:b") || !fixturePathAllowed("/tmp/a b") {
		t.Fatal("fixture PATH must reject separator-containing paths")
	}
}

func TestFixtureUtilityValidation(t *testing.T) {
	for _, tc := range []struct {
		name string
		make func(t *testing.T, path string)
		good bool
	}{
		{"valid", func(t *testing.T, p string) {
			if err := os.Symlink("/usr/bin/true", p); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"missing", func(*testing.T, string) {}, false},
		{"wrong-target", func(t *testing.T, p string) {
			if err := os.Symlink("/usr/bin/false", p); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"regular-file", func(t *testing.T, p string) { mustFixtureWrite(t, p, []byte("x"), 0o700) }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := t.TempDir()
			tc.make(t, filepath.Join(bin, "true"))
			if err := verifyFixtureUtilities(bin, map[string]string{"true": "/usr/bin/true"}); (err == nil) != tc.good {
				t.Fatalf("verifyFixtureUtilities: %v; want success=%t", err, tc.good)
			}
		})
	}
}

func TestFixtureRejectsSystemStartupFile(t *testing.T) {
	root := t.TempDir()
	missing := filepath.Join(root, "missing")
	if err := fixtureStartupFilesAbsent([]string{missing}); err != nil {
		t.Fatalf("missing startup file: %v", err)
	}
	present := filepath.Join(root, "present")
	mustFixtureWrite(t, present, []byte("fixture"), 0o600)
	if err := fixtureStartupFilesAbsent([]string{missing, present}); err == nil {
		t.Fatal("accepted system startup file")
	}
}

func TestFixtureRejectsUnreviewedDaemon(t *testing.T) {
	if reviewedFixtureDaemon([]byte("different daemon")) {
		t.Fatal("accepted unreviewed daemon bytes")
	}
	src, err := os.ReadFile("sirsi-signd.sh")
	if err != nil || !reviewedFixtureDaemon(src) {
		t.Fatalf("checked-in daemon must match reviewed fixture source: %v", err)
	}
}

// Daemon fixtures run the real sirsi-signd.sh in a temp HOME with fake codesign/spctl. They sign nothing, read no
// keychain and contact no Apple service. Only the PATH line (to reach the fakes) and the timestamp backoff (to keep
// the test fast) are rewritten in the copy under test.
type signdRun struct {
	root, out, audit, receipt string
	calls                     int
}

func runSignd(t *testing.T, codesignFails int, failText string, setup func(home string), env ...string) signdRun {
	return runSigndOptions(t, codesignFails, failText, setup, false, env...)
}

func runSigndOptions(t *testing.T, codesignFails int, failText string, setup func(home string), globDots bool, env ...string) signdRun {
	t.Helper()
	zsh := fixtureSystemZsh(t)
	src, err := os.ReadFile("sirsi-signd.sh")
	if err != nil {
		t.Fatal(err)
	}
	if !reviewedFixtureDaemon(src) {
		t.Fatal("daemon source changed; review fixture isolation before updating the pinned digest")
	}
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	if !fixturePathAllowed(bin) {
		t.Fatal("fixture directory cannot be safely used as PATH")
	}
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	utilities, err := installFixtureUtilities(bin)
	if err != nil {
		t.Fatal(err)
	}
	s := string(src)
	for _, r := range [][2]string{
		{"export PATH=/usr/bin:/bin:/usr/sbin:/sbin:/opt/homebrew/bin", "export PATH=" + shellQuote(bin)},
		{"TS_BACKOFF=(10 30)", "TS_BACKOFF=(0 0)"},
	} {
		if strings.Count(s, r[0]) != 1 {
			t.Fatalf("daemon must contain exactly one %q: update the fixture", r[0])
		}
		s = strings.Replace(s, r[0], r[1], 1)
	}
	daemon := filepath.Join(root, "sirsi-signd.sh")
	mustFixtureWrite(t, daemon, []byte(s), 0o700)
	// fake codesign: the signing call fails `codesignFails` times with failText, then succeeds; -dvv answers like a good signature
	codesignShim := `#!/bin/sh
case "$1" in -dvv) printf '%s\n' 'Authority=Developer ID Application: Sirsi Technologies Inc. (9D382WV988)' 'TeamIdentifier=9D382WV988' 'Timestamp=fixture' >&2; exit 0;; esac
n=$(cat "$HOME/calls" 2>/dev/null || echo 0); n=$((n+1)); echo $n > "$HOME/calls"
if [ $n -le ` + strconv.Itoa(codesignFails) + ` ]; then echo "` + failText + `" >&2; exit 1; fi
echo "signed (fixture)"
`
	shims := map[string]string{"codesign": codesignShim}
	for _, name := range []string{"productsign", "xcrun", "spctl", "pkgutil", "security", "notarytool", "stapler"} {
		shims[name] = "#!/bin/sh\necho 'unexpected fixture tool' >&2\nexit 97\n"
	}
	for name, contents := range shims {
		mustFixtureWrite(t, filepath.Join(bin, name), []byte(contents), 0o700)
	}
	home := filepath.Join(root, "home")
	job := "11111111-2222-4333-8444-555555555555"
	J := filepath.Join(home, "sirsi-sign", "inbox", job)
	if err := os.MkdirAll(J, 0o700); err != nil {
		t.Fatal(err)
	}
	mustFixtureWrite(t, filepath.Join(J, "kind"), []byte("codesign\n"), 0o600)
	mustFixtureWrite(t, filepath.Join(J, "caller"), []byte("fixture@test\n"), 0o600)
	mustFixtureWrite(t, filepath.Join(J, "tool"), []byte("unsigned"), 0o600)
	if setup != nil {
		setup(home)
	}
	if err := verifyFixtureShims(bin, shims); err != nil {
		t.Fatal(err)
	}
	if err := verifyFixtureUtilities(bin, utilities); err != nil {
		t.Fatal(err)
	}
	if !fixtureEnvAllowed(env) {
		t.Fatal("unsupported fixture environment variable")
	}
	if err := fixtureStartupFilesAbsent(fixtureZshStartupPaths); err != nil {
		t.Fatal(err)
	}
	args := []string{"-f"}
	if globDots {
		args = append(args, "-o", "globdots")
	}
	cmd := exec.Command(zsh, append(args, daemon)...)
	cmd.Env = append([]string{"HOME=" + home, "PATH=" + bin, "TMPDIR=" + root}, env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("daemon run: %v %s", err, out)
	}
	r := signdRun{root: home}
	b, _ := os.ReadFile(filepath.Join(home, "sirsi-sign", "audit.log"))
	r.audit = string(b)
	b, _ = os.ReadFile(filepath.Join(home, "sirsi-sign", "outbox", job, "receipt.txt"))
	r.receipt = string(b)
	b, _ = os.ReadFile(filepath.Join(home, "calls"))
	r.calls, _ = strconv.Atoi(strings.TrimSpace(string(b)))
	r.out = filepath.Join(home, "sirsi-sign", "outbox", job)
	return r
}

const tsDown = "The timestamp service is not available."

func TestSigndRetriesTimestampOutageThenSucceeds(t *testing.T) {
	r := runSignd(t, 2, tsDown, nil)
	if r.calls != 3 {
		t.Fatalf("want 3 signing tries, got %d", r.calls)
	}
	if _, err := os.Stat(filepath.Join(r.out, "done")); err != nil {
		t.Fatalf("job not done after a recovered timestamp outage: %s", r.receipt)
	}
	if _, err := os.Stat(filepath.Join(r.out, "tool")); err != nil {
		t.Fatal("signed artifact not published")
	}
	if !strings.Contains(r.receipt, "try 1 of 3") || !strings.Contains(r.receipt, "try 2 of 3") || !strings.Contains(r.audit, "result=ok") {
		t.Fatalf("retries not recorded: %s / %s", r.receipt, r.audit)
	}
}

func TestSigndFailsClosedAfterThreeTimestampOutages(t *testing.T) {
	r := runSignd(t, 3, tsDown, nil)
	if r.calls != 3 {
		t.Fatalf("want exactly 3 tries, got %d", r.calls)
	}
	if _, err := os.Stat(filepath.Join(r.out, "failed")); err != nil {
		t.Fatal("job not failed after 3 timestamp outages")
	}
	if _, err := os.Stat(filepath.Join(r.out, "tool")); !os.IsNotExist(err) {
		t.Fatal("an unsigned artifact was published")
	}
}

func TestSigndDoesNotRetryOtherFailures(t *testing.T) {
	r := runSignd(t, 1, "errSecInternalComponent", nil)
	if r.calls != 1 {
		t.Fatalf("a non-timestamp failure was retried (%d tries)", r.calls)
	}
	if _, err := os.Stat(filepath.Join(r.out, "failed")); err != nil {
		t.Fatal("job not failed")
	}
}

func mkOutboxJob(t *testing.T, home, id, marker string) string {
	t.Helper()
	d := filepath.Join(home, "sirsi-sign", "outbox", id)
	if err := os.MkdirAll(d, 0o700); err != nil {
		t.Fatal(err)
	}
	mustFixtureWrite(t, filepath.Join(d, "receipt.txt"), []byte("r"), 0o600)
	mustFixtureWrite(t, filepath.Join(d, "big.pkg"), []byte("artifact"), 0o600)
	if marker != "" {
		mustFixtureWrite(t, filepath.Join(d, marker), nil, 0o600)
	}
	old := time.Now().Add(-400 * 24 * time.Hour)
	if err := os.Chtimes(d, old, old); err != nil {
		t.Fatal(err)
	}
	return d
}

// Pruning stays off: SIRSI_SIGND_KEEP_DAYS unset (runSignd passes a closed environment, so nothing is inherited)
// means NO pruning, as do empty, zero and non-numeric values. A year-old finished job keeps its artifact. Turning
// pruning on needs consumer acknowledgment, reader/writer fencing and custodian approval (sirsi-signd.sh header).
func TestSigndNeverPrunesByDefault(t *testing.T) {
	for _, env := range [][]string{nil, {"SIRSI_SIGND_KEEP_DAYS="}, {"SIRSI_SIGND_KEEP_DAYS=0"}, {"SIRSI_SIGND_KEEP_DAYS=abc"}} {
		var d string
		r := runSignd(t, 0, "", func(home string) { d = mkOutboxJob(t, home, "aaaaaaaa-0000-4000-8000-000000000009", "done") }, env...)
		if _, err := os.Stat(filepath.Join(d, "big.pkg")); err != nil {
			t.Fatalf("artifact pruned with %v", env)
		}
		if strings.Contains(r.audit, "result=pruned") {
			t.Fatalf("prune audited with %v: %s", env, r.audit)
		}
	}
}

// A dead hidden staging dir (.<id>, e.g. left by a late remote writer after the client gave up) is never enqueued.
func TestSigndIgnoresHiddenStaging(t *testing.T) {
	id := "aaaaaaaa-0000-4000-8000-00000000000a"
	r := runSignd(t, 0, "", func(home string) {
		st := filepath.Join(home, "sirsi-sign", "inbox", "."+id)
		if err := os.MkdirAll(st, 0o700); err != nil {
			t.Fatal(err)
		}
		mustFixtureWrite(t, filepath.Join(st, "kind"), []byte("codesign\n"), 0o600)
		mustFixtureWrite(t, filepath.Join(st, "artifact.bin"), []byte("late"), 0o600)
	})
	if _, err := os.Stat(filepath.Join(r.root, "sirsi-sign", "outbox", id)); !os.IsNotExist(err) {
		t.Fatal("hidden staging was processed")
	}
	if strings.Contains(r.audit, id) {
		t.Fatalf("hidden staging reached the audit log: %s", r.audit)
	}
}

func TestSigndPreservesHiddenStagingWithGlobDots(t *testing.T) {
	id := "aaaaaaaa-0000-4000-8000-00000000000a"
	var before os.FileInfo
	r := runSigndOptions(t, 0, "", func(home string) {
		st := filepath.Join(home, "sirsi-sign", "inbox", "."+id)
		if err := os.MkdirAll(st, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(st, "artifact.bin"), []byte("late"), 0o600); err != nil {
			t.Fatal(err)
		}
		var err error
		before, err = os.Stat(filepath.Join(st, "artifact.bin"))
		if err != nil {
			t.Fatal(err)
		}
	}, true)
	after, err := os.Stat(filepath.Join(r.root, "sirsi-sign", "inbox", "."+id, "artifact.bin"))
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("hidden staging was not preserved: %v", err)
	}
}

func TestSigndPreservesUnknownInboxDirectory(t *testing.T) {
	r := runSignd(t, 0, "", func(home string) {
		p := filepath.Join(home, "sirsi-sign", "inbox", "unknown-custody")
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, "artifact"), []byte("preserve"), 0o600); err != nil {
			t.Fatal(err)
		}
	})
	b, err := os.ReadFile(filepath.Join(r.root, "sirsi-sign", "inbox", "unknown-custody", "artifact"))
	if err != nil || string(b) != "preserve" {
		t.Fatalf("unknown custody changed: %q, %v", b, err)
	}
}

func TestSigndPreservesMalformedUUIDDirectory(t *testing.T) {
	name := strings.Repeat("a", 36)
	r := runSignd(t, 0, "", func(home string) {
		p := filepath.Join(home, "sirsi-sign", "inbox", name)
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, "kind"), []byte("codesign"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, "artifact"), []byte("preserve"), 0o600); err != nil {
			t.Fatal(err)
		}
	})
	b, err := os.ReadFile(filepath.Join(r.root, "sirsi-sign", "inbox", name, "artifact"))
	if err != nil || string(b) != "preserve" {
		t.Fatalf("malformed UUID custody changed: %q, %v", b, err)
	}
}

func TestSigndPreservesExistingAttempt(t *testing.T) {
	const job = "11111111-2222-4333-8444-555555555555"
	for _, dir := range []string{"work", "outbox"} {
		t.Run(dir, func(t *testing.T) {
			r := runSignd(t, 0, "", func(home string) {
				p := filepath.Join(home, "sirsi-sign", dir, job)
				if err := os.MkdirAll(p, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(p, "prior"), []byte("custody"), 0o600); err != nil {
					t.Fatal(err)
				}
			})
			b, err := os.ReadFile(filepath.Join(r.root, "sirsi-sign", dir, job, "prior"))
			if err != nil || string(b) != "custody" {
				t.Fatalf("prior attempt changed: %q, %v", b, err)
			}
			if r.calls != 0 {
				t.Fatalf("replayed uncertain job: %d signing calls", r.calls)
			}
			if _, err := os.Stat(filepath.Join(r.root, "sirsi-sign", "inbox", job, "tool")); err != nil {
				t.Fatalf("incoming job lost: %v", err)
			}
		})
	}
}

func TestSigndPrunesOnlyOldFinishedArtifacts(t *testing.T) {
	old := time.Now().Add(-20 * 24 * time.Hour)
	mk := func(home, id string, marker string) string {
		d := filepath.Join(home, "sirsi-sign", "outbox", id)
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		mustFixtureWrite(t, filepath.Join(d, "receipt.txt"), []byte("r"), 0o600)
		mustFixtureWrite(t, filepath.Join(d, "big.pkg"), []byte("artifact"), 0o600)
		if marker != "" {
			mustFixtureWrite(t, filepath.Join(d, marker), nil, 0o600)
		}
		return d
	}
	var oldDone, oldOpen, newDone string
	r := runSignd(t, 0, "", func(home string) {
		oldDone = mk(home, "aaaaaaaa-0000-4000-8000-000000000001", "done")
		oldOpen = mk(home, "aaaaaaaa-0000-4000-8000-000000000002", "")
		newDone = mk(home, "aaaaaaaa-0000-4000-8000-000000000003", "failed")
		for _, d := range []string{oldDone, oldOpen} {
			if err := os.Chtimes(d, old, old); err != nil {
				t.Fatal(err)
			}
		}
	}, "SIRSI_SIGND_KEEP_DAYS=14")
	if _, err := os.Stat(filepath.Join(oldDone, "big.pkg")); !os.IsNotExist(err) {
		t.Error("old finished artifact not pruned")
	}
	for _, keep := range []string{filepath.Join(oldDone, "receipt.txt"), filepath.Join(oldDone, "done"), filepath.Join(oldOpen, "big.pkg"), filepath.Join(newDone, "big.pkg")} {
		if _, err := os.Stat(keep); err != nil {
			t.Errorf("pruned what must stay: %s", keep)
		}
	}
	if !strings.Contains(r.audit, "id=aaaaaaaa-0000-4000-8000-000000000001 result=pruned removed=big.pkg") || strings.Contains(r.audit, "000000000002 result=pruned") {
		t.Errorf("prune audit wrong: %s", r.audit)
	}
}
