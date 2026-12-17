"""Exercise the actual CI aggregate script with each test outcome."""

import os
from pathlib import Path
import re
import subprocess
import unittest


class SwiftGateContract(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        workflow = (Path(__file__).resolve().parent.parent / ".github/workflows/ci.yml").read_text()
        swift_job = re.search(r"(?ms)^  test-swift:\n(.*?)(?=^  [a-z][a-z0-9-]*:\n|\Z)", workflow)
        if not swift_job or "runs-on: macos-26-intel" not in swift_job.group(1) or "persist-credentials: false" not in swift_job.group(1):
            raise AssertionError("Swift tests must use a hosted Mac")
        if "continue-on-error" in swift_job.group(1) or not re.search(
                r"(?m)^        run: swift test --jobs 2 .* -Xswiftc -strict-concurrency=complete$",
                swift_job.group(1)):
            raise AssertionError("Swift suite must run with complete concurrency checking and no failure exemption")
        for key in ("APOLLO_CI_INFERENCE_READ_KEY", "APOLLO_CI_MERCURY_READ_KEY"):
            if f"{key}: ''" not in swift_job.group(1):
                raise AssertionError(f"Swift job must not inherit {key}")
        job = re.search(r"(?ms)^  test:\n(.*?)(?=^  [a-z][a-z0-9-]*:\n|\Z)", workflow)
        if not job:
            raise AssertionError("aggregate Test job missing")
        section = job.group(1)
        if not re.search(r"(?m)^    needs: \[[^\]]*\btest-swift\b[^\]]*\]$", section):
            raise AssertionError("aggregate Test must depend on Swift")
        if "SWIFT_RESULT: ${{ needs.test-swift.result }}" not in section:
            raise AssertionError("aggregate Test must read the Swift job outcome")
        step = section.split("      - name: Require every test part\n", 1)[1]
        block = step.split("        run: |\n", 1)[1].split("\n      - ", 1)[0]
        cls.script = "\n".join(line[10:] for line in block.splitlines())

    def run_gate(self, go="success", extras="success", swift="success"):
        env = dict(os.environ, GO_RESULT=go, EXTRAS_RESULT=extras, SWIFT_RESULT=swift)
        return subprocess.run(["bash", "-c", self.script], env=env, capture_output=True, text=True).returncode

    def test_only_all_success_passes(self):
        self.assertEqual(self.run_gate(), 0)
        for name in ("go", "extras", "swift"):
            for result in ("failure", "cancelled", "skipped", ""):
                with self.subTest(job=name, result=result):
                    self.assertNotEqual(self.run_gate(**{name: result}), 0)


if __name__ == "__main__":
    unittest.main()
