package signing_test

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The fixture's controlled transport is valid only for this reviewed client
// and the three exact negative controls below. New client bytes require review.
const reviewedSignerClientSHA256 = "12829a2eda097571aa6d182ecb46328894e0e9390957649294898461107571ba"

func fixtureClientSourceAllowed(candidate []byte) (bool, error) {
	src, err := os.ReadFile("sirsi-sign")
	if err != nil {
		return false, err
	}
	if fmt.Sprintf("%x", sha256.Sum256(src)) != reviewedSignerClientSHA256 {
		return false, fmt.Errorf("signing client changed; review fixture isolation")
	}
	base := string(src)
	for _, allowed := range []string{
		base,
		strings.Replace(base, "SIRSI_SIGN_HOSTS:-sirsi-m5 sirsi-m1", "SIRSI_SIGN_HOSTS:-thekryptodragon@192.168.1.155 sirsimasterdev@192.168.1.180", 1),
		strings.Replace(base, "-o ServerAliveInterval=15 ", "", 1),
		strings.ReplaceAll(base, "StrictHostKeyChecking=yes", "StrictHostKeyChecking=accept-new"),
	} {
		if string(candidate) == allowed {
			return true, nil
		}
	}
	return false, nil
}

func TestFixtureClientSourceControls(t *testing.T) {
	src, err := os.ReadFile("sirsi-sign")
	if err != nil {
		t.Fatal(err)
	}
	base := string(src)
	for _, text := range []string{
		base,
		strings.Replace(base, "SIRSI_SIGN_HOSTS:-sirsi-m5 sirsi-m1", "SIRSI_SIGN_HOSTS:-thekryptodragon@192.168.1.155 sirsimasterdev@192.168.1.180", 1),
		strings.Replace(base, "-o ServerAliveInterval=15 ", "", 1),
		strings.ReplaceAll(base, "StrictHostKeyChecking=yes", "StrictHostKeyChecking=accept-new"),
	} {
		ok, err := fixtureClientSourceAllowed([]byte(text))
		if err != nil || !ok {
			t.Fatalf("reviewed source refused: %v", err)
		}
	}
	if ok, err := fixtureClientSourceAllowed(append(src, '\n')); err != nil || ok {
		t.Fatalf("unreviewed source accepted: %v", err)
	}
}

// Transport fixtures never contact a signer, read credentials or sign anything.
// They execute the real client with fake transport/verification programs.
func signingFixture(t *testing.T, source []byte, app bool, mode string) (string, string, string, error) {
	hosts := "fixture@signer.invalid"
	return signingFixtureWithHosts(t, source, app, mode, &hosts)
}

func signingFixtureWithHosts(t *testing.T, source []byte, app bool, mode string, hosts *string) (string, string, string, error) {
	return signingFixtureWithHostsAndID(t, source, app, mode, hosts, "11111111-2222-4333-8444-555555555555")
}

func signingFixtureWithHostsAndID(t *testing.T, source []byte, app bool, mode string, hosts *string, jobID string) (string, string, string, error) {
	t.Helper()
	zsh := fixtureSystemZsh(t)
	ok, err := fixtureClientSourceAllowed(source)
	if err != nil || !ok {
		t.Fatalf("signing client fixture source is not reviewed: %v", err)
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
	write := func(path, body string, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	name := "artifact.bin"
	if app {
		name = "Demo.app"
	}
	input := filepath.Join(root, name)
	if app {
		if err := os.Mkdir(input, 0o700); err != nil {
			t.Fatal(err)
		}
	} else {
		write(input, "unsigned fixture", 0o600)
	}
	transport := `#!/bin/sh
set -eu
op=${0##*/}
printf '%s %s\n' "$op" "$*" >> "$SIGN_FIXTURE_LOG"
if [ "$op" = scp ]; then
  for arg; do
    if [ "${arg##*/}" = caller ] && [ -f "$arg" ]; then
      [ "$(cat "$arg")" = 'fixture-user@fixture-host' ] || { echo INVALID_FIXTURE_CALLER >> "$SIGN_FIXTURE_LOG"; exit 94; }
      echo FIXTURE_CALLER_OK >> "$SIGN_FIXTURE_LOG"
    fi
  done
fi
for required in ConnectTimeout=10 BatchMode=yes StrictHostKeyChecking=yes PasswordAuthentication=no KbdInteractiveAuthentication=no ServerAliveInterval=15 ServerAliveCountMax=4; do
  case " $* " in *"-o $required "*) ;; *) echo "UNSAFE_TRANSPORT $op $required" >> "$SIGN_FIXTURE_LOG"; exit 93;; esac
done
[ "$SIGN_FIXTURE_MODE" != deny ] || exit 255
case "$op:$*" in ssh:*"mv ~/sirsi-sign/inbox/"*) [ "$SIGN_FIXTURE_MODE" != ambiguous-enqueue ] || exit 255;; esac
case "$op:$*" in ssh:*"launchctl kickstart"*) [ "$SIGN_FIXTURE_MODE" != wake-fail ] || exit 255;; esac
# rename-*: the first host's mv reports failure while the hidden staging still looks present
case "$SIGN_FIXTURE_MODE:$op:$*" in rename-*:ssh:*"first@signer.invalid mv ~/sirsi-sign/inbox/"*) exit 255;; esac
# the first host's upload fails or hangs; the second host is healthy
case "$SIGN_FIXTURE_MODE:$op:$*" in
  upload-fail-first:scp:*"first@signer.invalid:sirsi-sign/inbox/"*) exit 1;;
  hang-upload-first:scp:*"first@signer.invalid:sirsi-sign/inbox/"*) exec sleep 30;;
esac
for last; do :; done
# late-*: ssh runs each remote command for real against a fake signer HOME; the upload hangs until the client's
# bounded timeout kills it, while a detached "remote scp" outlives the kill and writes after the client has given up.
case $SIGN_FIXTURE_MODE in late-*)
  R=$SIGN_FIXTURE_REMOTE
  case "$op:$*" in
    ssh:*"test -x ~/sirsi-sign/bin/"*) exit 0;;
    ssh:*) HOME=$R exec sh -c "$last";;
    scp:*":sirsi-sign/inbox/."*)
      dst=$R/${last#*:}; st=${dst%/*}
      ( i=0; while [ -e "$st" ] && [ $i -lt 150 ]; do sleep 0.1; i=$((i+1)); done
        # late-recreate is the adversarial worst case: the late writer even recreates the staging dir
        [ "$SIGN_FIXTURE_MODE" != late-recreate ] || { mkdir -p "$st" && printf 'codesign\n' > "$st/kind"; }
        if printf late > "$dst" 2>/dev/null; then echo landed; else echo refused; fi > "$R/late.tmp"; mv "$R/late.tmp" "$R/late.result"
      ) </dev/null >/dev/null 2>&1 &
      exec sleep 30;;
  esac;;
esac
case "$op:$*" in
  ssh:*"/done") [ "$SIGN_FIXTURE_MODE" != done-missing ] || exit 1;;
  ssh:*"echo EXISTS"*) if [ "$SIGN_FIXTURE_MODE" = id-exists ]; then echo EXISTS; else echo STAGED; fi;;
  ssh:*"echo LANDED"*) case $SIGN_FIXTURE_MODE in rename-lands-late) echo LANDED;; rename-unreadable) exit 255;; *) echo ABSENT;; esac;;
  ssh:*"first@signer.invalid"*"echo QUEUED"*) case $SIGN_FIXTURE_MODE in rename-*) echo STAGED;; ambiguous-enqueue) exit 255;; *) echo QUEUED;; esac;;
  ssh:*"echo QUEUED"*) [ "$SIGN_FIXTURE_MODE" != ambiguous-enqueue ] || exit 255; echo QUEUED;;
  ssh:*"ls ~/sirsi-sign/outbox/"*) printf '%s\n' "$SIGN_FIXTURE_NAME";;
  rsync:*":sirsi-sign/outbox/"*)
    case "$SIGN_FIXTURE_NAME" in *.app) mkdir "$last/$SIGN_FIXTURE_NAME";; *) printf signed > "$last/$SIGN_FIXTURE_NAME";; esac;;
  scp:*"/receipt.txt"*) printf '%s\n' '--- verification' 'fixture only' > "$last";;
esac
`
	shims := map[string]string{"ssh": transport, "scp": transport, "rsync": transport}
	shims["id"] = "#!/bin/sh\ncase \"$1\" in -un) echo fixture-user;; -u) echo 501;; *) exit 97;; esac\n"
	shims["hostname"] = "#!/bin/sh\n[ \"$1\" = -s ] || exit 97\necho fixture-host\n"
	shims["codesign"] = `#!/bin/sh
if [ "$1" = -dvv ]; then
  if [ "$SIGN_FIXTURE_MODE" = bad-team ]; then echo 'TeamIdentifier=FOREIGN' >&2
  else printf '%s\n' 'TeamIdentifier=9D382WV988' 'Authority=Developer ID Application: Sirsi Technologies Inc. (9D382WV988)' >&2; fi
fi
`
	for _, name := range []string{"productsign", "xcrun", "spctl", "pkgutil", "security", "notarytool", "stapler"} {
		shims[name] = "#!/bin/sh\necho 'unexpected fixture tool' >&2\nexit 97\n"
	}
	for name, contents := range shims {
		write(filepath.Join(bin, name), contents, 0o700)
	}
	client := filepath.Join(root, "sirsi-sign")
	write(client, string(source), 0o700)
	log := filepath.Join(root, "transport.log")
	custody := filepath.Join(root, "custody")
	if err := os.Mkdir(custody, 0o700); err != nil {
		t.Fatal(err)
	}
	remote := filepath.Join(root, "remote") // the fake signer HOME used by the late-* modes
	if err := os.MkdirAll(filepath.Join(remote, "sirsi-sign", "inbox"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := verifyFixtureShims(bin, shims); err != nil {
		t.Fatal(err)
	}
	if err := verifyFixtureUtilities(bin, utilities); err != nil {
		t.Fatal(err)
	}
	if err := fixtureStartupFilesAbsent(fixtureZshStartupPaths); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(zsh, "-f", client, input)
	// A closed fixture environment prevents inherited real signing host or
	// transport configuration from crossing the test boundary.
	cmd.Env = []string{
		"PATH=" + bin, "TMPDIR=" + root,
		"HOME=" + root, "ZDOTDIR=" + root,
		"SIRSI_SIGN_TIMEOUT=5", "SIRSI_SIGN_TRANSFER_TIMEOUT=3",
		"SIRSI_SIGN_JOB_ID=" + jobID,
		"SIRSI_SIGN_CUSTODY_DIR=" + custody,
		"SIGN_FIXTURE_LOG=" + log, "SIGN_FIXTURE_NAME=" + name, "SIGN_FIXTURE_MODE=" + mode,
		"SIGN_FIXTURE_REMOTE=" + remote,
	}
	if hosts != nil {
		cmd.Env = append(cmd.Env, "SIRSI_SIGN_HOSTS="+*hosts)
	}
	if mode == "no-custody" { // a caller-set job ID without a custody record
		env := cmd.Env[:0]
		for _, e := range cmd.Env {
			if !strings.HasPrefix(e, "SIRSI_SIGN_CUSTODY_DIR=") {
				env = append(env, e)
			}
		}
		cmd.Env = env
	}
	out, runErr := cmd.CombinedOutput()
	logged, err := os.ReadFile(log)
	if err != nil && !os.IsNotExist(err) { // no transport log: the client refused before contacting any host
		t.Fatal(err)
	}
	return string(out), string(logged), filepath.Join(root, "signed-"+name), runErr
}

func TestSignerAmbiguousEnqueueRetainsExactIntent(t *testing.T) {
	source, err := os.ReadFile("sirsi-sign")
	if err != nil {
		t.Fatal(err)
	}
	_, log, signed, runErr := signingFixture(t, source, false, "ambiguous-enqueue")
	if runErr == nil || !strings.Contains(log, "mv ~/sirsi-sign/inbox/") {
		t.Fatalf("fixture did not reach ambiguous enqueue: %v %s", runErr, log)
	}
	intent := filepath.Join(filepath.Dir(signed), "custody", "11111111-2222-4333-8444-555555555555.json")
	data, err := os.ReadFile(intent)
	if err != nil || !strings.Contains(string(data), `"state": "enqueue-unknown"`) || !strings.Contains(string(data), `"input_sha256":`) {
		t.Fatalf("exact intent not retained: %v %s", err, data)
	}
	if strings.Contains(log, "rm -rf ~/sirsi-sign/outbox/") {
		t.Fatalf("uncertain outcome was deleted: %s", log)
	}
}

func TestSignerObservesOriginalJobWhenWakeIsUncertain(t *testing.T) {
	source, err := os.ReadFile("sirsi-sign")
	if err != nil {
		t.Fatal(err)
	}
	out, log, _, runErr := signingFixture(t, source, false, "wake-fail")
	if runErr != nil {
		t.Fatalf("original job was not observed: %v %s", runErr, out)
	}
	if !strings.Contains(out, "wake uncertain") || strings.Count(log, "launchctl kickstart") != 1 {
		t.Fatalf("wake outcome not retained exactly once: %s\n%s", out, log)
	}
	if strings.Count(log, "mv ~/sirsi-sign/inbox/.") != 1 {
		t.Fatalf("job was enqueued more than once: %s", log)
	}
}

func TestSignerRejectsInvalidCallerJobIDBeforeEnqueue(t *testing.T) {
	source, err := os.ReadFile("sirsi-sign")
	if err != nil {
		t.Fatal(err)
	}
	hosts := "fixture@signer.invalid"
	out, log, signed, runErr := signingFixtureWithHostsAndID(t, source, false, "ok", &hosts, "../not-a-job")
	exit, ok := runErr.(*exec.ExitError)
	if !ok || exit.ExitCode() != 2 || !strings.Contains(out, "invalid canonical job UUID") {
		t.Fatalf("invalid job ID was not refused: %v %s", runErr, out)
	}
	if strings.Contains(log, "mkdir ~/sirsi-sign/inbox/") || strings.Contains(log, "scp ") || strings.Contains(log, "rsync ") {
		t.Fatalf("invalid ID reached enqueue: %s", log)
	}
	if _, err := os.Stat(signed); !os.IsNotExist(err) {
		t.Fatalf("invalid ID produced signed output: %v", err)
	}
}

func signerSelectionMatches(log string, hosts []string) bool {
	lines := strings.Split(strings.TrimSpace(log), "\n")
	if len(lines) != len(hosts) {
		return false
	}
	for i, host := range hosts {
		if !strings.HasPrefix(lines[i], "ssh ") || !strings.Contains(lines[i], " "+host+" test -x ~/sirsi-sign/bin/sirsi-signd.sh ") {
			return false
		}
	}
	return !strings.Contains(log, "UNSAFE_TRANSPORT")
}

func TestSignerDefaultAliasesAndExplicitOverrides(t *testing.T) {
	source, err := os.ReadFile("sirsi-sign")
	if err != nil {
		t.Fatal(err)
	}
	empty, override := "", "first@signer.invalid second@signer.invalid"
	for _, tc := range []struct {
		name  string
		hosts *string
		want  []string
	}{
		{"unset-default", nil, []string{"sirsi-m5", "sirsi-m1"}},
		{"empty-default", &empty, []string{"sirsi-m5", "sirsi-m1"}},
		{"explicit-override", &override, []string{"first@signer.invalid", "second@signer.invalid"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, log, signed, runErr := signingFixtureWithHosts(t, source, false, "deny", tc.hosts)
			exit, ok := runErr.(*exec.ExitError)
			if !ok || exit.ExitCode() != 4 || !signerSelectionMatches(log, tc.want) {
				t.Fatalf("wrong ordered strict signer selection: %v\n%s\n%s", runErr, out, log)
			}
			if strings.Contains(log, "mkdir ~/sirsi-sign/inbox/") || strings.Contains(log, "scp ") || strings.Contains(log, "rsync ") {
				t.Fatalf("unreachable signer started a job: %s", log)
			}
			if _, err := os.Stat(signed); !os.IsNotExist(err) {
				t.Fatalf("unreachable signers produced output: %v", err)
			}
		})
	}
}

func TestSignerSelectionNegativeControlRejectsDHCPDefaults(t *testing.T) {
	source, err := os.ReadFile("sirsi-sign")
	if err != nil {
		t.Fatal(err)
	}
	mutant := strings.Replace(string(source), "SIRSI_SIGN_HOSTS:-sirsi-m5 sirsi-m1", "SIRSI_SIGN_HOSTS:-thekryptodragon@192.168.1.155 sirsimasterdev@192.168.1.180", 1)
	if mutant == string(source) {
		t.Fatal("negative control did not restore the former DHCP defaults")
	}
	_, log, _, runErr := signingFixtureWithHosts(t, []byte(mutant), false, "deny", nil)
	exit, ok := runErr.(*exec.ExitError)
	if !ok || exit.ExitCode() != 4 || !signerSelectionMatches(log, []string{"thekryptodragon@192.168.1.155", "sirsimasterdev@192.168.1.180"}) {
		t.Fatalf("negative control did not actually exercise old defaults: %v %s", runErr, log)
	}
	if signerSelectionMatches(log, []string{"sirsi-m5", "sirsi-m1"}) {
		t.Fatal("former DHCP defaults accepted as enrolled aliases")
	}
}

func TestAllSigningTransportPhasesArePinnedAndNoninteractive(t *testing.T) {
	source, err := os.ReadFile("sirsi-sign")
	if err != nil {
		t.Fatal(err)
	}
	for _, app := range []bool{false, true} {
		t.Run(map[bool]string{false: "file", true: "app"}[app], func(t *testing.T) {
			out, log, signed, err := signingFixture(t, source, app, "ok")
			if err != nil || strings.Contains(log, "UNSAFE_TRANSPORT") {
				t.Fatalf("transport failed: %v\n%s\n%s", err, out, log)
			}
			if !strings.Contains(log, "FIXTURE_CALLER_OK") || strings.Contains(log, "INVALID_FIXTURE_CALLER") {
				t.Fatalf("fixture caller was not safely captured: %s", log)
			}
			if _, err := os.Stat(signed); err != nil {
				t.Fatal("verified fixture result not returned", err)
			}
			for _, phase := range []string{"ssh ", "scp ", "rsync ", "mkdir ~/sirsi-sign/inbox/", "mv ~/sirsi-sign/inbox/", "ls ~/sirsi-sign/outbox/", "11111111-2222-4333-8444-555555555555"} {
				if !strings.Contains(log, phase) {
					t.Errorf("missing exercised phase %q: %s", phase, log)
				}
			}
			if strings.Contains(log, "rm -rf ~/sirsi-sign/outbox/") {
				t.Fatalf("terminal evidence was deleted: %s", log)
			}
		})
	}
}

func TestSignerRefusalDoesNotPublishOrLearnKeys(t *testing.T) {
	source, err := os.ReadFile("sirsi-sign")
	if err != nil {
		t.Fatal(err)
	}
	_, log, signed, err := signingFixture(t, source, false, "deny")
	if err == nil || strings.Contains(log, "mkdir ~/sirsi-sign/inbox/") || strings.Contains(log, "scp ") || strings.Contains(log, "rsync ") {
		t.Fatalf("refused signer reached publication: %v %s", err, log)
	}
	if _, err := os.Stat(signed); !os.IsNotExist(err) {
		t.Fatalf("refused signer returned an artifact: %v", err)
	}
}

func TestForeignSignatureDoesNotReplaceOutput(t *testing.T) {
	source, err := os.ReadFile("sirsi-sign")
	if err != nil {
		t.Fatal(err)
	}
	_, _, signed, err := signingFixture(t, source, false, "bad-team")
	if err == nil {
		t.Fatal("foreign signature accepted")
	}
	if _, err := os.Stat(signed); !os.IsNotExist(err) {
		t.Fatalf("foreign signed artifact published: %v", err)
	}
}

// Failover: a signer whose upload fails or hangs gets the job's hidden staging removed (never enqueued), and the SAME
// job ID goes to the next signer. Each attempt is recorded beside the custody record.
func TestSignerFailsOverOnlyBeforeEnqueue(t *testing.T) {
	source, err := os.ReadFile("sirsi-sign")
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"upload-fail-first", "hang-upload-first"} {
		t.Run(mode, func(t *testing.T) {
			hosts := "first@signer.invalid second@signer.invalid"
			start := time.Now()
			out, log, signed, runErr := signingFixtureWithHosts(t, source, false, mode, &hosts)
			if runErr != nil {
				t.Fatalf("no failover: %v\n%s\n%s", runErr, out, log)
			}
			if mode == "hang-upload-first" && time.Since(start) > 20*time.Second {
				t.Fatalf("a hung upload was not bounded: %s", time.Since(start))
			}
			id := "11111111-2222-4333-8444-555555555555"
			if !strings.Contains(log, "first@signer.invalid rm -rf ~/sirsi-sign/inbox/."+id) {
				t.Errorf("the failed host's hidden staging was not removed: %s", log)
			}
			if strings.Contains(log, "first@signer.invalid mv ~/sirsi-sign/inbox/") {
				t.Errorf("the failed host was enqueued anyway: %s", log)
			}
			if !strings.Contains(log, "second@signer.invalid mv ~/sirsi-sign/inbox/."+id+" ~/sirsi-sign/inbox/"+id) {
				t.Errorf("the same job ID was not enqueued on the next signer: %s", log)
			}
			if _, err := os.Stat(signed); err != nil {
				t.Errorf("no verified result after failover: %v", err)
			}
			att, err := os.ReadFile(filepath.Join(filepath.Dir(signed), "custody", id+".attempts"))
			if err != nil || !strings.Contains(string(att), "host=first@signer.invalid result=not-enqueued") || !strings.Contains(string(att), "host=second@signer.invalid result=enqueued") {
				t.Errorf("attempts not recorded: %v %s", err, att)
			}
		})
	}
}

// An enqueue whose outcome is unknown must stop (exit 6), never fail over: the first signer may already be signing it.
func TestSignerAmbiguousEnqueueNeverFailsOver(t *testing.T) {
	source, err := os.ReadFile("sirsi-sign")
	if err != nil {
		t.Fatal(err)
	}
	hosts := "first@signer.invalid second@signer.invalid"
	_, log, _, runErr := signingFixtureWithHosts(t, source, false, "ambiguous-enqueue", &hosts)
	exit, ok := runErr.(*exec.ExitError)
	if !ok || exit.ExitCode() != 6 {
		t.Fatalf("ambiguous enqueue did not stop with 6: %v %s", runErr, log)
	}
	if stagedOn(log, "second@signer.invalid") {
		t.Fatalf("ambiguous enqueue failed over (double-sign risk): %s", log)
	}
	for _, l := range strings.Split(log, "\n") {
		if strings.Contains(l, "second@signer.invalid") && (strings.Contains(l, "echo STAGED") || strings.HasPrefix(l, "scp ")) {
			t.Fatalf("second signer was staged after an ambiguous enqueue: %s", log)
		}
	}
}

// stagedOn: the client sent HOST its exclusive staging probe (the only command that creates hidden staging).
func stagedOn(log, host string) bool {
	for _, l := range strings.Split(log, "\n") {
		if strings.HasPrefix(l, "ssh ") && strings.Contains(l, host+" ") && strings.Contains(l, "echo EXISTS") {
			return true
		}
	}
	return false
}

// Mercury's race: mv over ssh reports failure while the rename is still landing on the first signer. The client
// removes the staging and re-tests in one call, and fails over only when the job is confirmed absent.
func TestSignerRenameRecheckNeverDoubleEnqueues(t *testing.T) {
	source, err := os.ReadFile("sirsi-sign")
	if err != nil {
		t.Fatal(err)
	}
	id := "11111111-2222-4333-8444-555555555555"
	for _, c := range []struct {
		mode     string
		exit     int
		attempts []string
		second   bool // the second signer may be staged
	}{
		{"rename-lands-late", 0, []string{"host=first@signer.invalid result=enqueued"}, false},
		{"rename-rm-wins", 0, []string{"host=first@signer.invalid result=not-enqueued", "host=second@signer.invalid result=enqueued"}, true},
		{"rename-unreadable", 6, []string{"host=first@signer.invalid result=enqueue-unknown"}, false},
	} {
		t.Run(c.mode, func(t *testing.T) {
			hosts := "first@signer.invalid second@signer.invalid"
			out, log, signed, runErr := signingFixtureWithHosts(t, source, false, c.mode, &hosts)
			code := 0
			if exit, ok := runErr.(*exec.ExitError); ok {
				code = exit.ExitCode()
			} else if runErr != nil {
				t.Fatal(runErr)
			}
			if code != c.exit {
				t.Fatalf("exit %d, want %d: %s %s", code, c.exit, out, log)
			}
			claim := "mv ~/sirsi-sign/inbox/." + id + " ~/sirsi-sign/inbox/." + id + ".abandon 2>/dev/null; rm -rf ~/sirsi-sign/inbox/." + id + ".abandon; if test -e"
			if !strings.Contains(log, "first@signer.invalid rm -rf ~/sirsi-sign/inbox/."+id+".abandon; "+claim) {
				t.Fatalf("staging was not claimed by rename, removed and re-tested in one call: %s", log)
			}
			for _, l := range strings.Split(log, "\n") { // only the claimed copy is ever deleted, never live staging
				if strings.Contains(l, "rm -rf ~/sirsi-sign/inbox/."+id+";") || strings.HasSuffix(l, "rm -rf ~/sirsi-sign/inbox/."+id) {
					t.Fatalf("live staging deleted without a claiming rename: %s", l)
				}
			}
			if got := stagedOn(log, "second@signer.invalid"); got != c.second {
				t.Fatalf("second signer staged=%v, want %v (double-sign risk): %s", got, c.second, log)
			}
			att, _ := os.ReadFile(filepath.Join(filepath.Dir(signed), "custody", id+".attempts"))
			for _, a := range c.attempts {
				if !strings.Contains(string(att), a) {
					t.Errorf("attempts missing %q: %s", a, att)
				}
			}
		})
	}
}

// A verified, published artifact whose `done` marker is missing is reported as exactly that (exit 9), never as a
// failure, and is never resubmitted.
func TestSignerDoneMarkerMissingIsNotFailure(t *testing.T) {
	source, err := os.ReadFile("sirsi-sign")
	if err != nil {
		t.Fatal(err)
	}
	out, log, signed, runErr := signingFixture(t, source, false, "done-missing")
	exit, ok := runErr.(*exec.ExitError)
	if !ok || exit.ExitCode() != 9 || !strings.Contains(out, "published and verified") || !strings.Contains(out, "done marker missing") {
		t.Fatalf("missing done marker not reported distinctly: %v %s", runErr, out)
	}
	if strings.Contains(out, "FAILED") {
		t.Fatalf("verified artifact reported as FAILED: %s", out)
	}
	if _, err := os.Stat(signed); err != nil {
		t.Fatalf("verified artifact not kept: %v", err)
	}
	if n := strings.Count(log, "echo EXISTS"); n != 1 {
		t.Fatalf("job staged %d times (resubmitted): %s", n, log)
	}
}

// A remote scp that outlives the client's bounded timeout can never enqueue the job: the client removes the hidden
// staging before giving up, so a late write either fails (no dir) or lands in a dead hidden dir that nothing renames.
func TestSignerLateRemoteWriteNeverEnqueues(t *testing.T) {
	source, err := os.ReadFile("sirsi-sign")
	if err != nil {
		t.Fatal(err)
	}
	id := "11111111-2222-4333-8444-555555555555"
	for _, c := range []struct{ mode, late string }{{"late-write", "refused"}, {"late-recreate", "landed"}} {
		t.Run(c.mode, func(t *testing.T) {
			hosts := "first@signer.invalid"
			out, log, signed, runErr := signingFixtureWithHosts(t, source, false, c.mode, &hosts)
			exit, ok := runErr.(*exec.ExitError)
			if !ok || exit.ExitCode() != 4 || !strings.Contains(out, "never enqueued anywhere") {
				t.Fatalf("killed upload did not end as never-enqueued: %v %s %s", runErr, out, log)
			}
			inbox := filepath.Join(filepath.Dir(signed), "remote", "sirsi-sign", "inbox")
			var late []byte
			for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
				if late, err = os.ReadFile(filepath.Join(filepath.Dir(signed), "remote", "late.result")); err == nil {
					break
				}
			}
			if got := strings.TrimSpace(string(late)); got != c.late {
				t.Fatalf("late remote writer result %q, want %q", got, c.late)
			}
			if _, err := os.Stat(filepath.Join(inbox, id)); !os.IsNotExist(err) {
				t.Fatal("late remote write enqueued the job")
			}
			entries, _ := os.ReadDir(inbox)
			for _, e := range entries {
				if !strings.HasPrefix(e.Name(), ".") {
					t.Fatalf("visible inbox entry after a killed upload: %s", e.Name())
				}
			}
			if strings.Contains(log, "mv ~/sirsi-sign/inbox/."+id+" ~/sirsi-sign/inbox/"+id) {
				t.Fatalf("client renamed staging after a killed upload: %s", log)
			}
		})
	}
}

// A caller-chosen job ID without a custody record is refused before any host is contacted.
func TestSignerCallerJobIDRequiresCustody(t *testing.T) {
	source, err := os.ReadFile("sirsi-sign")
	if err != nil {
		t.Fatal(err)
	}
	out, log, _, runErr := signingFixture(t, source, false, "no-custody")
	exit, ok := runErr.(*exec.ExitError)
	if !ok || exit.ExitCode() != 2 || !strings.Contains(out, "requires SIRSI_SIGN_CUSTODY_DIR") {
		t.Fatalf("caller ID without custody not refused: %v %s", runErr, out)
	}
	if log != "" {
		t.Fatalf("refused job still contacted a host: %s", log)
	}
}

// A job ID already present on a signer stops (exit 7) before any upload.
func TestSignerExistingJobIDStops(t *testing.T) {
	source, err := os.ReadFile("sirsi-sign")
	if err != nil {
		t.Fatal(err)
	}
	out, log, signed, runErr := signingFixture(t, source, false, "id-exists")
	exit, ok := runErr.(*exec.ExitError)
	if !ok || exit.ExitCode() != 7 || !strings.Contains(out, "already exists") {
		t.Fatalf("existing job ID not refused: %v %s", runErr, out)
	}
	if strings.Contains(log, "scp ") || strings.Contains(log, "rsync ") {
		t.Fatalf("existing job ID reached upload: %s", log)
	}
	if _, err := os.Stat(signed); !os.IsNotExist(err) {
		t.Fatal("existing job ID produced output")
	}
}

// Negative control: without ServerAlive the fixture refuses the transport, so the keep-alive requirement is real.
func TestTransportNegativeControlRequiresServerAlive(t *testing.T) {
	source, err := os.ReadFile("sirsi-sign")
	if err != nil {
		t.Fatal(err)
	}
	mutant := strings.Replace(string(source), "-o ServerAliveInterval=15 ", "", 1)
	if mutant == string(source) {
		t.Fatal("negative control did not remove ServerAlive")
	}
	_, log, _, err := signingFixture(t, []byte(mutant), false, "ok")
	if err == nil || !strings.Contains(log, "UNSAFE_TRANSPORT") {
		t.Fatalf("transport without ServerAlive escaped the fixture: %v %s", err, log)
	}
}

func TestTransportNegativeControlRejectsAcceptNew(t *testing.T) {
	source, err := os.ReadFile("sirsi-sign")
	if err != nil {
		t.Fatal(err)
	}
	mutant := strings.ReplaceAll(string(source), "StrictHostKeyChecking=yes", "StrictHostKeyChecking=accept-new")
	if mutant == string(source) {
		t.Fatal("negative control did not mutate the policy")
	}
	_, log, _, err := signingFixture(t, []byte(mutant), false, "ok")
	if err == nil || !strings.Contains(log, "UNSAFE_TRANSPORT") {
		t.Fatalf("old permissive transport escaped the fixture: %v %s", err, log)
	}
}
