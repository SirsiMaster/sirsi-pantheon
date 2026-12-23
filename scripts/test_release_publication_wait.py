"""Exercise publication polling without a tag, network, or workflow dispatch."""
from pathlib import Path
import json
import os
import subprocess
import sys
import tempfile
import time
import unittest


class PublicationWaitTest(unittest.TestCase):
    sha = 'a' * 40

    def runs(self, *entries):
        return json.dumps([{'total_count': len(entries), 'workflow_runs': list(entries)}], separators=(',', ':'))

    def run_entry(self, **changes):
        entry = {'id': 123, 'event': 'push', 'head_branch': 'v1.2.3', 'head_sha': self.sha,
                 'path': '.github/workflows/release.yml', 'run_attempt': 1,
                 'repository': {'full_name': 'SirsiMaster/sirsi-pantheon'},
                 'head_repository': {'full_name': 'SirsiMaster/sirsi-pantheon'},
                 'status': 'in_progress', 'conclusion': None}
        entry.update(changes)
        return entry

    def test_parent_only_sigterm_cancels_child_and_stops(self):
        source = Path(__file__).with_name("release-train.sh").read_text()
        block = 'OBS_CANCEL="";' + source.split('OBS_CANCEL="";', 1)[1].split('\nRID=""', 1)[0]
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            ready = root / 'ready'
            gh = root / 'gh'
            gh.write_text('#!/bin/sh\nprintf "%s" "$$" > "$TEST_READY"\nprintf partial\nexec sleep 10\n')
            gh.chmod(0o755)
            helper = Path(__file__).with_name('release-gh-observe.py').read_text()
            helper = helper.replace("GH = str(Path.home() / '.sirsi/fleet-bin/gh')", 'GH = ' + repr(str(gh)))
            script = block + '\ngh_timed 10 run list; rc=$?; printf "result=%s output=%s\\n" "$rc" "${OBS_RESPONSE-}"; exit "$rc"\n'
            process = subprocess.Popen(['bash', '-c', script], env={**os.environ, 'GH_OBSERVER': helper, 'TEST_READY': str(ready)},
                                       text=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
            try:
                deadline = time.monotonic() + 3
                while not ready.exists() and time.monotonic() < deadline:
                    time.sleep(0.02)
                self.assertTrue(ready.exists(), 'fake gh did not start')
                child = int(ready.read_text())
                process.terminate()
                out, err = process.communicate(timeout=4)
                self.assertEqual(process.returncode, 130, err)
                self.assertNotIn('partial', out)
                with self.assertRaises(ProcessLookupError):
                    os.kill(child, 0)
            finally:
                if process.poll() is None:
                    process.kill()
                    process.wait()

    def test_repeated_parent_signals_keep_marker_until_helper_exits(self):
        source = Path(__file__).with_name('release-train.sh').read_text()
        block = 'OBS_CANCEL="";' + source.split('OBS_CANCEL="";', 1)[1].split('\nRID=""', 1)[0]
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            ready = root / 'ready'
            seen = root / 'seen'
            result = root / 'result'
            helper = '''import os,sys,time
marker=sys.argv[2]
open(os.environ["TEST_READY"],"w").close()
while not os.path.exists(marker): time.sleep(.01)
open(os.environ["TEST_SEEN"],"w").close()
time.sleep(.4)
present = os.path.exists(marker)
open(os.environ["TEST_RESULT"],"w").write(str(present))
sys.exit(130 if present else 7)
'''
            script = block + '\ngh_timed 10 api; exit $?\n'
            process = subprocess.Popen(['bash', '-c', script], env={**os.environ, 'GH_OBSERVER': helper,
                                       'TEST_READY': str(ready), 'TEST_SEEN': str(seen), 'TEST_RESULT': str(result)},
                                       stdout=subprocess.PIPE, stderr=subprocess.PIPE)
            try:
                deadline = time.monotonic() + 3
                while not ready.exists() and time.monotonic() < deadline:
                    time.sleep(.01)
                self.assertTrue(ready.exists())
                process.terminate()
                while not seen.exists() and time.monotonic() < deadline:
                    time.sleep(.01)
                self.assertTrue(seen.exists())
                signaled = time.monotonic()
                process.terminate()
                process.communicate(timeout=3)
                self.assertEqual(process.returncode, 130)
                self.assertGreater(time.monotonic() - signaled, .25)
                self.assertEqual(result.read_text(), 'True')
            finally:
                if process.poll() is None:
                    process.kill()
                    process.wait()

    def test_signal_at_install_handoff_never_starts_install(self):
        source = Path(__file__).with_name('release-train.sh').read_text()
        handoff = source.split('[ "$release_complete" = 1 ]', 1)[1].split('# BEGIN RELEASE CASK OBSERVATION', 1)[0]
        handoff = handoff.split('\n', 1)[1]
        self.assertIn('trap cancel_release_observation INT TERM', source)
        setup = 'OBS_CANCELLED=0; OBS_SIGNAL_COUNT=0; OBS_CANCEL=""; cancel_release_observation() { OBS_CANCELLED=1; }; trap cancel_release_observation TERM; die() { exit 1; }\n'
        result = subprocess.run(['bash', '-c', setup + 'kill -TERM $$\n' + handoff + '\necho INSTALL_STARTED\n'],
                                text=True, capture_output=True)
        self.assertNotEqual(result.returncode, 0)
        self.assertNotIn('INSTALL_STARTED', result.stdout)

    def run_wait(self, list_results, rounds=3):
        source = Path(__file__).with_name("release-train.sh").read_text()
        block = source.split('RID=""\nobserve_release_run() {', 1)[1]
        block = 'RID=""\nobserve_release_run() {' + block.split('# BEGIN RELEASE CASK OBSERVATION', 1)[0]
        helper = 'read_fails=0\nread_retry() {' + source.split('read_fails=0\nread_retry() {', 1)[1].split('\n}\n', 1)[0] + '\n}\n'
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (root / "list").write_text("\n".join(list_results) + "\n")
            script = r'''
VERSION=1.2.3
OBS_CANCELLED=0
MERGED_SHA=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
QUALIFIER="$(cat "$TEST_QUALIFIER")"
die() { echo "STOP: $*" >&2; exit 1; }
seq() { local i; for ((i=1; i<=ROUNDS; i++)); do echo "$i"; done; }
sleep() { :; }
gh_timed() {
  [ "$1" = 30 ] && [ "$2" = api ] && [ "$3" = --hostname ] && [ "$4" = github.com ] &&
  [ "$5" = --paginate ] && [ "$6" = --slurp ] &&
  [ "$7" = 'repos/SirsiMaster/sirsi-pantheon/actions/workflows/release.yml/runs?branch=v1.2.3&per_page=100' ] || return 1
  printf x >> "$TEST_ROOT/calls"
  file="$TEST_ROOT/list"
  value="$(head -n 1 "$file")"
  tail -n +2 "$file" > "$file.next"; mv "$file.next" "$file"
  case "$value" in FAIL) return 125;; ERROR) return 3;; UNKNOWN) return 126;; CANCELLED) return 130;; esac
  OBS_RESPONSE="$value"
}
''' + helper + block + '\necho "FINISHED:$RID"\n'
            result = subprocess.run(["bash", "-c", script], env={"ROUNDS": str(rounds), "TEST_ROOT": directory, "TEST_QUALIFIER": str(Path(__file__).with_name('release-train-qualify.py').resolve())},
                                    text=True, capture_output=True, check=False)
            calls = root / 'calls'
            result.calls = len(calls.read_text()) if calls.exists() else 0
            return result

    def test_delayed_discovery_and_success(self):
        result = self.run_wait([self.runs(), self.runs(self.run_entry()),
                                self.runs(self.run_entry()), self.runs(self.run_entry(status='completed', conclusion='success'))])
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("FINISHED:123", result.stdout)

    def test_missing_run_requires_reconciliation(self):
        result = self.run_wait([self.runs(), self.runs(), self.runs()])
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("reconcile the existing tag", result.stderr)

    def test_failed_or_unfinished_run_requires_reconciliation(self):
        for responses in ([self.runs(self.run_entry(status='completed', conclusion='failure'))],
                          [self.runs(self.run_entry()), self.runs(self.run_entry()), self.runs(self.run_entry())]):
            with self.subTest(responses=responses):
                result = self.run_wait([self.runs(self.run_entry()), *responses])
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("run 123", result.stderr)
                self.assertIn("reconcile", result.stderr)

    def test_wrong_run_identity_never_passes(self):
        changes = ({'event': 'workflow_dispatch'}, {'head_sha': 'b' * 40},
                   {'head_branch': 'v1.2.4'}, {'path': '.github/workflows/other.yml'},
                   {'run_attempt': 2}, {'run_attempt': True},
                   {'repository': {'full_name': 'other/repo'}},
                   {'head_repository': {'full_name': 'other/repo'}})
        for change in changes:
            with self.subTest(change=change):
                result = self.run_wait([self.runs(self.run_entry(**change))])
                self.assertNotEqual(result.returncode, 0)
                self.assertIn('identity', result.stderr)

    def test_duplicate_or_replaced_run_requires_reconciliation(self):
        duplicate = self.run_wait([self.runs(self.run_entry(), self.run_entry(id=456))])
        self.assertNotEqual(duplicate.returncode, 0)
        replaced = self.run_wait([self.runs(self.run_entry()), self.runs(self.run_entry(id=456))])
        self.assertNotEqual(replaced.returncode, 0)
        self.assertIn('changed', replaced.stderr)

    def test_disappearing_run_requires_reconciliation(self):
        result = self.run_wait([self.runs(self.run_entry()), self.runs()])
        self.assertNotEqual(result.returncode, 0)
        self.assertIn('no longer uniquely observed', result.stderr)

    def test_rerun_cannot_be_accepted_as_original_attempt(self):
        result = self.run_wait([self.runs(self.run_entry()),
                                self.runs(self.run_entry(run_attempt=2, status='completed', conclusion='success'))])
        self.assertNotEqual(result.returncode, 0)
        self.assertIn('identity', result.stderr)

    def test_incomplete_paginated_discovery_is_not_absence(self):
        incomplete = json.dumps([{'total_count': 2, 'workflow_runs': [self.run_entry()]}], separators=(',', ':'))
        result = self.run_wait([incomplete, self.runs(self.run_entry()),
                                self.runs(self.run_entry(status='completed', conclusion='success'))])
        self.assertEqual(result.returncode, 0, result.stderr)

    def test_uncertain_cleanup_or_cancellation_never_starts_another_observation(self):
        for failure in ('ERROR', 'UNKNOWN', 'CANCELLED'):
            with self.subTest(failure=failure):
                result = self.run_wait([failure, self.runs(self.run_entry())])
                self.assertNotEqual(result.returncode, 0)
                self.assertEqual(result.calls, 1)
                self.assertIn('reconcile', result.stderr)

    def test_failed_reads_retry_and_six_in_a_row_stop(self):
        running = self.runs(self.run_entry())
        done = self.runs(self.run_entry(status='completed', conclusion='success'))
        # First line is discovery; the rest feed the long wait.
        for results in (['FAIL', running, 'FAIL', done], [running, *['FAIL'] * 5, running, *['FAIL'] * 5, done]):
            with self.subTest(results=len(results)):
                result = self.run_wait(results, rounds=20)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertIn('FINISHED:123', result.stdout)
        result = self.run_wait([running, *['FAIL'] * 6, done], rounds=20)
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(result.calls, 7)
        self.assertIn('STOP: release run 123 identity changed or conflicts', result.stderr)
        result = self.run_wait([*['FAIL'] * 6, running], rounds=20)
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(result.calls, 6)
        self.assertIn('STOP: release run identity is conflicting or invalid', result.stderr)

    def test_empty_reply_is_never_a_pass(self):
        result = self.run_wait([self.runs(self.run_entry()), '', self.runs(self.run_entry())])
        self.assertNotEqual(result.returncode, 0)
        self.assertNotIn('FINISHED', result.stdout)

    def test_release_wait_outlasts_the_workflow_job_limits(self):
        import re
        train = Path(__file__).with_name("release-train.sh").read_text()
        workflow = (Path(__file__).parent.parent / ".github/workflows/release.yml").read_text()
        rounds = re.search(r"release_complete=0\n(?:#.*\n)*for _ in \$\(seq 1 (\d+)\); do", train)
        jobs = re.split(r"(?m)^  ([A-Za-z0-9_-]+):\n", workflow.split("\njobs:\n", 1)[1])
        jobs = dict(zip(jobs[1::2], jobs[2::2]))
        self.assertIn("bump-cask", jobs)

        def path_minutes(name):
            # Every job needs its own bound, or GitHub's 6-hour default applies.
            limit = re.search(r"(?m)^    timeout-minutes: (\d+)$", jobs[name])
            self.assertIsNotNone(limit, name)
            needs = re.search(r"(?m)^    needs: (.+)$", jobs[name])
            before = re.findall(r"[A-Za-z0-9_-]+", needs.group(1)) if needs else []
            return int(limit.group(1)) + max(map(path_minutes, before), default=0)

        self.assertGreaterEqual(int(rounds.group(1)) * 10, max(map(path_minutes, jobs)) * 60)


if __name__ == "__main__":
    unittest.main()
