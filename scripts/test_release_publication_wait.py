"""Exercise publication polling without a tag, network, or workflow dispatch."""
from pathlib import Path
import os
import subprocess
import tempfile
import time
import unittest


class PublicationWaitTest(unittest.TestCase):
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

    def run_wait(self, list_results, view_results):
        source = Path(__file__).with_name("release-train.sh").read_text()
        block = source.split('RID=""\nfor _ in $(seq 1 12); do', 1)[1]
        block = 'RID=""\nfor _ in $(seq 1 12); do' + block.split('export PATH=/opt/homebrew/bin:$PATH', 1)[0]
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (root / "list").write_text("\n".join(list_results) + "\n")
            (root / "view").write_text("\n".join(view_results) + "\n")
            script = r'''
VERSION=1.2.3
die() { echo "STOP: $*" >&2; exit 1; }
seq() { printf '1\n2\n3\n'; }
sleep() { :; }
gh_timed() {
  if [ "$3" = list ]; then file="$TEST_ROOT/list"; else file="$TEST_ROOT/view"; fi
  value="$(head -n 1 "$file")"
  tail -n +2 "$file" > "$file.next"; mv "$file.next" "$file"
  [ "$value" != ERROR ] || return 1
  printf '%s\n' "$value"
}
''' + block + '\necho "FINISHED:$RID"\n'
            return subprocess.run(["bash", "-c", script], env={"TEST_ROOT": directory},
                                  text=True, capture_output=True, check=False)

    def test_delayed_discovery_and_transient_api_failure(self):
        result = self.run_wait(["ERROR", "", "123"], ["ERROR", "in_progress ", "completed success"])
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("FINISHED:123", result.stdout)

    def test_missing_run_requires_reconciliation(self):
        result = self.run_wait(["", "ERROR", ""], [])
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("reconcile the existing tag", result.stderr)

    def test_failed_or_unfinished_run_requires_reconciliation(self):
        for responses in (["completed failure"], ["ERROR", "in_progress ", "in_progress "]):
            with self.subTest(responses=responses):
                result = self.run_wait(["123"], responses)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("run 123", result.stderr)
                self.assertIn("reconcile", result.stderr)


if __name__ == "__main__":
    unittest.main()
