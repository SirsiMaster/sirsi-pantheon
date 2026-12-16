"""Exercise publication polling without a tag, network, or workflow dispatch."""
from pathlib import Path
import json
import os
import subprocess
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

    def test_hung_cli_is_killed(self):
        source = Path(__file__).with_name("release-train.sh").read_text()
        helper = 'gh_timed() {' + source.split('gh_timed() {', 1)[1].split('\nRID=""', 1)[0]
        with tempfile.TemporaryDirectory() as directory:
            gh = Path(directory) / 'gh'
            gh.write_text('#!/bin/sh\nexec sleep 10\n')
            gh.chmod(0o755)
            start = time.monotonic()
            result = subprocess.run(['bash', '-c', helper + '\ngh_timed 0.1 run list'],
                                    env={**os.environ, 'PATH': directory + os.pathsep + os.environ['PATH']},
                                    text=True, capture_output=True, check=False, timeout=3)
            self.assertEqual(result.returncode, 124)
            self.assertLess(time.monotonic() - start, 3)
            self.assertIn('timed out', result.stderr)

    def run_wait(self, list_results):
        source = Path(__file__).with_name("release-train.sh").read_text()
        block = source.split('RID=""\nobserve_release_run() {', 1)[1]
        block = 'RID=""\nobserve_release_run() {' + block.split('export PATH=/opt/homebrew/bin:$PATH', 1)[0]
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (root / "list").write_text("\n".join(list_results) + "\n")
            script = r'''
VERSION=1.2.3
MERGED_SHA=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
QUALIFIER="$(cat "$TEST_QUALIFIER")"
die() { echo "STOP: $*" >&2; exit 1; }
seq() { printf '1\n2\n3\n'; }
sleep() { :; }
gh_timed() {
  [ "$1" = 30 ] && [ "$2" = api ] && [ "$3" = --hostname ] && [ "$4" = github.com ] &&
  [ "$5" = --paginate ] && [ "$6" = --slurp ] &&
  [ "$7" = 'repos/SirsiMaster/sirsi-pantheon/actions/workflows/release.yml/runs?branch=v1.2.3&per_page=100' ] || return 1
  file="$TEST_ROOT/list"
  value="$(head -n 1 "$file")"
  tail -n +2 "$file" > "$file.next"; mv "$file.next" "$file"
  [ "$value" != ERROR ] || return 1
  printf '%s\n' "$value"
}
''' + block + '\necho "FINISHED:$RID"\n'
            return subprocess.run(["bash", "-c", script], env={"TEST_ROOT": directory, "TEST_QUALIFIER": str(Path(__file__).with_name('release-train-qualify.py').resolve())},
                                  text=True, capture_output=True, check=False)

    def test_delayed_discovery_and_transient_api_failure(self):
        result = self.run_wait(["ERROR", self.runs(), self.runs(self.run_entry()), "ERROR",
                                self.runs(self.run_entry()), self.runs(self.run_entry(status='completed', conclusion='success'))])
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("FINISHED:123", result.stdout)

    def test_missing_run_requires_reconciliation(self):
        result = self.run_wait([self.runs(), "ERROR", self.runs()])
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("reconcile the existing tag", result.stderr)

    def test_failed_or_unfinished_run_requires_reconciliation(self):
        for responses in ([self.runs(self.run_entry(status='completed', conclusion='failure'))],
                          ["ERROR", self.runs(self.run_entry()), self.runs(self.run_entry())]):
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


if __name__ == "__main__":
    unittest.main()
