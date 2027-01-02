"""Pin exact-merge workflow concurrency and trigger contracts."""

import importlib.util
from pathlib import Path
import re
import unittest


ROOT = Path(__file__).resolve().parent.parent
CI = ".github/workflows/ci.yml"
CANON = ".github/workflows/docs-canon-check.yml"
SECRETS = ".github/workflows/gitleaks.yml"


def workflow(path):
    return (ROOT / path).read_text()


def policy_groups(text, event, ref, run_id):
    """Evaluate the supported GitHub expression subset; reject policy drift."""
    section = re.search(r"(?ms)^concurrency:\n(.*?)(?=^\S|\Z)", text)
    if not section:
        raise ValueError("workflow concurrency missing")
    group = re.search(r"(?m)^  group: (.+)$", section.group(1))
    cancel = re.search(r"(?m)^  cancel-in-progress: (.+)$", section.group(1))
    if not group or not cancel or cancel.group(1) != "true":
        raise ValueError("PR supersession must remain enabled")

    name = re.search(r"(?m)^name: (.+)$", text)
    if not name:
        raise ValueError("workflow name missing")
    context = {"github.workflow": name.group(1), "github.event_name": event,
               "github.ref": ref, "github.run_id": str(run_id)}

    def expression(match):
        value = match.group(1).strip()
        if value in context:
            return context[value]
        if value == "github.event_name == 'pull_request' && github.ref || github.run_id":
            return ref if event == "pull_request" else str(run_id)
        raise ValueError(f"unreviewed concurrency expression: {value}")

    key = re.sub(r"\$\{\{(.*?)\}\}", expression, group.group(1))
    if "${{" in key:
        raise ValueError("malformed concurrency expression")
    return key


class CIConcurrencyPolicy(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.workflows = {path: workflow(path) for path in (CI, CANON, SECRETS)}

    def key(self, path, event, ref, run_id):
        return policy_groups(self.workflows[path], event, ref, run_id)

    def test_exact_merge_workflow_inventory_matches_release_qualifier(self):
        spec = importlib.util.spec_from_file_location("qualifier", ROOT / "scripts/release-train-qualify.py")
        qualifier = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(qualifier)
        self.assertEqual(set(qualifier.PUSH_WORKFLOWS), {CI, CANON, SECRETS})
        self.assertEqual(set(qualifier.NOTES_PUSH_WORKFLOWS), {CANON, SECRETS})

    def test_pushes_never_share_a_group_even_when_pending(self):
        for path in (CI, CANON):
            for ref in ("refs/heads/main", "refs/heads/develop"):
                with self.subTest(path=path, ref=ref):
                    self.assertEqual(len({self.key(path, "push", ref, n) for n in (101, 102, 103)}), 3)

    def test_newer_runs_of_same_pr_supersede_but_other_prs_do_not(self):
        for path in (CI, CANON):
            with self.subTest(path=path):
                first = self.key(path, "pull_request", "refs/pull/42/merge", 101)
                self.assertEqual(first, self.key(path, "pull_request", "refs/pull/42/merge", 102))
                self.assertNotEqual(first, self.key(path, "pull_request", "refs/pull/43/merge", 103))
                self.assertNotEqual(first, self.key(path, "push", "refs/heads/main", 101))
        self.assertNotEqual(self.key(CI, "push", "refs/heads/main", 101),
                            self.key(CANON, "push", "refs/heads/main", 101))

    def test_old_ref_only_policy_fails_the_push_isolation_control(self):
        for path in (CI, CANON):
            old = self.workflows[path].replace(
                "${{ github.workflow }}-${{ github.event_name }}-${{ github.event_name == 'pull_request' && github.ref || github.run_id }}",
                "${{ github.workflow }}-${{ github.ref }}")
            self.assertNotEqual(old, self.workflows[path])
            self.assertEqual(policy_groups(old, "push", "refs/heads/main", 101),
                             policy_groups(old, "push", "refs/heads/main", 102))

    def test_secrets_scan_has_no_workflow_or_job_concurrency(self):
        # GitHub's default is independent runs; adding any group needs review.
        self.assertNotRegex(self.workflows[SECRETS], r"(?m)^\s*concurrency\s*:")
        for path in (CI, CANON):
            with self.subTest(path=path):
                self.assertNotRegex(self.workflows[path], r"(?m)^ +concurrency\s*:")

    def test_push_and_pr_trigger_filters_are_unchanged(self):
        for path, filter_line in ((CI, "paths-ignore: ['docs/**', '**/*.md', '.thoth/**']"),
                                  (CANON, "paths: ['docs/**', '**/*.md', '.thoth/**']"),
                                  (SECRETS, None)):
            with self.subTest(path=path):
                section = re.search(r"(?ms)^on:\n(.*?)(?=^\S|\Z)", self.workflows[path])
                self.assertIsNotNone(section)
                trigger = section.group(1)
                actual = [line.rstrip() for line in trigger.splitlines()
                          if line.strip() and not line.lstrip().startswith("#")]
                expected = []
                for event in ("push", "pull_request"):
                    expected.extend([f"  {event}:", "    branches: [main, develop]"])
                    if filter_line:
                        expected.append("    " + filter_line)
                    block = re.search(rf"(?ms)^  {event}:\n(.*?)(?=^  \S|\Z)", trigger)
                    self.assertIsNotNone(block)
                    self.assertIn("    branches: [main, develop]", block.group(1))
                    if filter_line:
                        self.assertIn("    " + filter_line, block.group(1))
                    else:
                        self.assertNotRegex(block.group(1), r"(?m)^    paths(?:-ignore)?:")
                if path == SECRETS:
                    expected.extend(["  workflow_dispatch:", "  schedule:",
                                     "    - cron: '0 9 * * 1'   # Mondays 09:00 UTC"])
                self.assertEqual(actual, expected)

    def test_policy_test_is_a_required_ci_step(self):
        for path in (CI, CANON):
            self.assertIn("python3 -B scripts/test_ci_concurrency.py", self.workflows[path])


if __name__ == "__main__":
    unittest.main()
