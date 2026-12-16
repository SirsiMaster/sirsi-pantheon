"""Exercise publication polling without a tag, network, or workflow dispatch."""
from pathlib import Path
import subprocess
import tempfile
import unittest


class PublicationWaitTest(unittest.TestCase):
    def run_wait(self, list_results, view_results):
        source = Path(__file__).with_name("release-train.sh").read_text()
        block = source.split('RID=""\nfor _ in $(seq 1 90); do', 1)[1]
        block = 'RID=""\nfor _ in $(seq 1 90); do' + block.split('export PATH=/opt/homebrew/bin:$PATH', 1)[0]
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (root / "list").write_text("\n".join(list_results) + "\n")
            (root / "view").write_text("\n".join(view_results) + "\n")
            script = r'''
VERSION=1.2.3
die() { echo "STOP: $*" >&2; exit 1; }
seq() { printf '1\n2\n3\n'; }
sleep() { :; }
gh() {
  if [ "$2" = list ]; then file="$TEST_ROOT/list"; else file="$TEST_ROOT/view"; fi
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
