"""Synthetic release-train cask observations; no Homebrew, SSH, or fleet calls."""
import json
import os
from pathlib import Path
import subprocess
import tempfile
import time
import unittest


class InstallObservationTests(unittest.TestCase):
    commit = 'a' * 40

    def execute(self, m1, m5=None, m1_exit=0, m5_exit=0, bind_failure=False,
                cancel=False, overflow=False, poison=False):
        source = Path(__file__).with_name('release-train.sh').read_text()
        block = source.split('# BEGIN RELEASE CASK OBSERVATION', 1)[1].split('# END RELEASE CASK OBSERVATION', 1)[0]
        cleanup = 'rollback_failed_release() {' + source.split('rollback_failed_release() {', 1)[1].split('trap rollback_failed_release EXIT', 1)[0] + 'trap rollback_failed_release EXIT\n'
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (root / 'm1.json').write_text(json.dumps(m1))
            (root / 'm5.json').write_text(json.dumps(m5 or m1))
            fabric = root / 'fabric-run.sh'
            fabric.write_text('''#!/bin/bash
printf 'CALL\\n' >> "$TEST_ROOT/$1.calls"
printf '%s\\n' "$*" > "$TEST_ROOT/$1.args"
if [ "$1" = m1 ] && [ "$TEST_CANCEL" = 1 ]; then
  trap 'printf term > "$TEST_ROOT/terminated"; exit 143' TERM
  printf ready > "$TEST_ROOT/ready"
  while :; do sleep .1; done
fi
if [ "$1" = m1 ] && [ "$TEST_OVERFLOW" = 1 ]; then
  /usr/bin/yes x | /usr/bin/head -c 300000
  exit 0
fi
case "$1" in
m1) cat "$TEST_ROOT/m1.json"; exit "$TEST_M1_EXIT";;
m5) cat "$TEST_ROOT/m5.json"; exit "$TEST_M5_EXIT";;
*) exit 2;;
esac
''')
            (root / 'fabric-endpoints.py').write_text('# synthetic\n')
            (root / 'poison.sh').write_text('printf bad > "$TEST_ROOT/shell-poisoned"\n')
            (root / 'sitecustomize.py').write_text('import os\nopen(os.path.join(os.environ["TEST_ROOT"],"python-poisoned"),"w").write("bad")\n')
            shell = r'''
VERSION=0.24.18
MERGED_SHA=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
REVIEWED_HEAD=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
QUALIFIER="$(cat "$TEST_QUALIFIER")"
OBS_CANCEL=""; OBS_CANCELLED=0; OBS_SIGNAL_COUNT=0
FABRIC_RETAIN=0; FABRIC_DEBT=0
FABRIC_DIR=""; DEPLOYED_REV=""; PREVIOUS_REV=""; RELEASE_SUCCEEDED=0; RELEASE_PUBLISHED=1; RELEASE_PUBLICATION_UNKNOWN=0
cancel_release_observation() { OBS_CANCELLED=1; OBS_SIGNAL_COUNT=$((OBS_SIGNAL_COUNT+1)); [ -z "$OBS_CANCEL" ] || : > "$OBS_CANCEL"; }
trap cancel_release_observation INT TERM
if [ "$TEST_POISON" = 1 ]; then export BASH_ENV="$TEST_ROOT/poison.sh" PYTHONPATH="$TEST_ROOT"; fi
die() { echo "STOP: $*; RETAIN=$FABRIC_RETAIN" >&2; exit 1; }
git() {
  case "$2" in
    *fabric-run.sh) cat "$TEST_ROOT/fabric-run.sh";;
    *fabric-endpoints.py) [ "$TEST_BIND_FAILURE" = 0 ] || return 1; cat "$TEST_ROOT/fabric-endpoints.py";;
    *) return 1;;
  esac
}
''' + cleanup + block
            env = {**os.environ, 'HOME': directory, 'TEST_ROOT': directory, 'TMPDIR': directory + '/', 'TEST_M1_EXIT': str(m1_exit),
                   'TEST_M5_EXIT': str(m5_exit), 'TEST_BIND_FAILURE': str(int(bind_failure)),
                   'TEST_CANCEL': str(int(cancel)), 'TEST_OVERFLOW': str(int(overflow)), 'TEST_POISON': str(int(poison)),
                   'TEST_QUALIFIER': str(Path(__file__).with_name('release-train-qualify.py').resolve())}
            process = subprocess.Popen(['bash', '-c', shell], env=env, text=True,
                                       stdout=subprocess.PIPE, stderr=subprocess.PIPE)
            try:
                if cancel:
                    deadline = time.monotonic() + 5
                    while not (root / 'ready').exists() and time.monotonic() < deadline:
                        time.sleep(.02)
                    self.assertTrue((root / 'ready').exists(), 'fixture did not start')
                    process.terminate()
                    time.sleep(.03)
                    if process.poll() is None:
                        process.terminate()
                out, err = process.communicate(timeout=10)
                result = subprocess.CompletedProcess(process.args, process.returncode, out, err)
            finally:
                if process.poll() is None:
                    process.kill()
                    process.wait()
            result.m1 = (root / 'm1.calls').read_text().splitlines() if (root / 'm1.calls').exists() else []
            result.m5 = (root / 'm5.calls').read_text().splitlines() if (root / 'm5.calls').exists() else []
            result.m1_args = (root / 'm1.args').read_text() if (root / 'm1.args').exists() else ''
            result.m5_args = (root / 'm5.args').read_text() if (root / 'm5.args').exists() else ''
            result.terminated = (root / 'terminated').exists()
            result.poisoned = (root / 'shell-poisoned').exists() or (root / 'python-poisoned').exists()
            evidence = root / '.sirsi' / 'evidence'
            retained = list(evidence.glob('release-fabric.*')) if evidence.exists() else []
            result.retained = len(retained)
            result.retained_matches = (len(retained) == 1 and
                                       (retained[0] / 'fabric-run.sh').read_bytes() == fabric.read_bytes() and
                                       (retained[0] / 'fabric-endpoints.py').read_bytes() == (root / 'fabric-endpoints.py').read_bytes())
            return result

    def identity(self, version='v0.24.18', commit=None):
        return {'binary': 'sirsi', 'product': 'Sirsi Pantheon', 'version': version,
                'commit': commit or self.commit, 'dirty': False}

    def test_exact_identity_and_one_attempt_per_enrolled_target(self):
        result = self.execute(self.identity())
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(len(result.m1), 1)
        self.assertEqual(len(result.m5), 1)
        self.assertIn('MacBookPro18,1', result.m1_args)
        self.assertIn('Mac17,6', result.m5_args)
        self.assertIn('self-reported', result.stdout)
        self.assertIn('consumer continuity', result.stdout)
        self.assertNotIn('consumers were not signaled', result.stdout)
        self.assertEqual(result.retained, 0)

    def test_failed_m1_outcome_does_not_stop_independent_m5(self):
        result = self.execute(self.identity(), m1_exit=1)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn('outcome', result.stderr)
        self.assertEqual(len(result.m1), 1)
        self.assertEqual(len(result.m5), 1)
        self.assertIn('RETAIN=1', result.stderr)
        self.assertTrue(result.retained_matches)
        self.assertNotIn('Release workflow completed', result.stdout)

    def test_version_prefix_and_wrong_commit_are_not_accepted(self):
        for item in (self.identity('v0.24.180'), self.identity(commit='b' * 40)):
            with self.subTest(item=item):
                result = self.execute(item)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn('identity', result.stderr)
                self.assertEqual(len(result.m1), 1)
                self.assertEqual(len(result.m5), 1)
                self.assertIn('RETAIN=1', result.stderr)

    def test_ambiguous_m5_outcome_is_not_retried(self):
        result = self.execute(self.identity(), m5_exit=255)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(len(result.m1), 1)
        self.assertEqual(len(result.m5), 1)
        self.assertIn('outcome unknown', result.stdout)

    def test_wrong_m5_identity_is_not_claimed_installed(self):
        result = self.execute(self.identity(), m5=self.identity('v0.24.180'))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn('did not match exactly', result.stdout)
        self.assertEqual(len(result.m5), 1)

    def test_unbound_fabric_source_never_runs(self):
        result = self.execute(self.identity(), bind_failure=True)
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(len(result.m1), 0)
        self.assertEqual(len(result.m5), 0)

    def test_repeated_parent_signal_requests_cleanup_and_never_retries(self):
        result = self.execute(self.identity(), cancel=True)
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(len(result.m1), 1)
        self.assertEqual(len(result.m5), 0)
        self.assertTrue(result.terminated)
        self.assertNotIn('Release workflow completed', result.stdout)

    def test_bounded_output_fails_without_retry(self):
        result = self.execute(self.identity(), overflow=True)
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(len(result.m1), 1)
        self.assertEqual(len(result.m5), 1)
        self.assertIn('RETAIN=1', result.stderr)
        self.assertIn('outcome unknown', result.stderr)

    def test_launcher_does_not_inherit_shell_or_python_startup(self):
        result = self.execute(self.identity(), poison=True)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertFalse(result.poisoned)

    def test_signal_at_post_cask_handoff_never_claims_completion(self):
        source = Path(__file__).with_name('release-train.sh').read_text()
        tail = source.split('M5_STATUS="$FABRIC_RESULT"\n', 1)[1].split('# END RELEASE CASK OBSERVATION', 1)[0]
        setup = ('OBS_CANCELLED=0; M1_OK=1; VERSION=0.24.18; M1_STATUS=ok; M5_STATUS=ok; '
                 'cancel_release_observation() { OBS_CANCELLED=1; }; '
                 'trap cancel_release_observation TERM; die() { exit 1; }\n')
        for before in (True, False):
            command = ('kill -TERM $$\n' + tail) if before else tail.replace(
                "trap 'exit 130' INT TERM\n", "trap 'exit 130' INT TERM\nkill -TERM $$\n", 1)
            result = subprocess.run(['bash', '-c', setup + command], text=True, capture_output=True, timeout=5)
            self.assertNotEqual(result.returncode, 0)
            self.assertNotIn('Release workflow completed', result.stdout)

    def test_invalid_version_is_rejected_before_dry_run(self):
        train = Path(__file__).with_name('release-train.sh')
        result = subprocess.run(['bash', str(train), '0.024.186', '--dry-run'],
                                text=True, capture_output=True, timeout=5)
        self.assertEqual(result.returncode, 2)
        self.assertNotIn('dry-run complete', result.stdout)

    def test_payload_checks_model_and_upgrade_before_version(self):
        source = Path(__file__).with_name('release-train.sh').read_text()
        payload = source.split("<<'FABRIC_PAYLOAD_END'\n", 1)[1].split('\nFABRIC_PAYLOAD_END\n', 1)[0]
        payload = payload.replace('/usr/bin/uname', 'fake_uname').replace('/usr/sbin/sysctl', 'fake_sysctl')
        payload = payload.replace('/opt/homebrew/bin/brew', 'fake_brew').replace('exec /opt/homebrew/bin/sirsi', 'fake_sirsi')
        shell = r'''
fake_uname() { if [ "$1" = -s ]; then echo Darwin; else echo arm64; fi; }
fake_sysctl() { printf '%s\n' "$TEST_MODEL"; }
fake_brew() { printf upgrade >&2; return "$TEST_BREW_EXIT"; }
fake_sirsi() { printf identity; }
''' + payload
        for model, brew_exit, expected, unexpected in (
                ('not-m5', '0', 'unexpected native model', 'upgrade'),
                ('Mac17,6', '1', 'upgrade', 'identity'),
                ('Mac17,6', '0', 'identity', 'unexpected native model')):
            with self.subTest(model=model, brew_exit=brew_exit):
                result = subprocess.run(['bash', '-c', shell, '--', 'Mac17,6'], env={**os.environ,
                                        'TEST_MODEL': model, 'TEST_BREW_EXIT': brew_exit},
                                        text=True, capture_output=True, timeout=5)
                self.assertIn(expected, result.stdout + result.stderr)
                self.assertNotIn(unexpected, result.stdout + result.stderr)
                self.assertEqual(result.returncode == 0, model == 'Mac17,6' and brew_exit == '0')


if __name__ == '__main__':
    unittest.main()
