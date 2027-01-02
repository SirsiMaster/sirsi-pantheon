"""Pin the CI workflow's concurrency groups against real event scenarios."""

from pathlib import Path
import re
import unittest


WORKFLOW = Path(__file__).resolve().parent.parent / ".github/workflows/ci.yml"


def policy_groups(text, event, ref, run_id):
    """Evaluate the supported GitHub expression subset; reject policy drift."""
    section = re.search(r"(?ms)^concurrency:\n(.*?)(?=^\S|\Z)", text)
    if not section:
        raise ValueError("workflow concurrency missing")
    group = re.search(r"(?m)^  group: (.+)$", section.group(1))
    cancel = re.search(r"(?m)^  cancel-in-progress: (.+)$", section.group(1))
    if not group or not cancel or cancel.group(1) != "true":
        raise ValueError("PR supersession must remain enabled")

    context = {"github.workflow": "CI — Sirsi Pantheon", "github.event_name": event,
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
        cls.workflow = WORKFLOW.read_text()

    def key(self, event, ref, run_id):
        return policy_groups(self.workflow, event, ref, run_id)

    def test_pushes_never_share_a_group_even_when_pending(self):
        for ref in ("refs/heads/main", "refs/heads/develop"):
            with self.subTest(ref=ref):
                self.assertEqual(len({self.key("push", ref, n) for n in (101, 102, 103)}), 3)

    def test_newer_runs_of_same_pr_supersede_but_other_prs_do_not(self):
        first = self.key("pull_request", "refs/pull/42/merge", 101)
        self.assertEqual(first, self.key("pull_request", "refs/pull/42/merge", 102))
        self.assertNotEqual(first, self.key("pull_request", "refs/pull/43/merge", 103))
        self.assertNotEqual(first, self.key("push", "refs/heads/main", 101))

    def test_old_ref_only_policy_fails_the_push_isolation_control(self):
        old = "concurrency:\n  group: ${{ github.workflow }}-${{ github.ref }}\n  cancel-in-progress: true\n"
        self.assertEqual(policy_groups(old, "push", "refs/heads/main", 101),
                         policy_groups(old, "push", "refs/heads/main", 102))

    def test_policy_test_is_a_required_ci_step(self):
        self.assertIn("run: python3 -B scripts/test_ci_concurrency.py", self.workflow)


if __name__ == "__main__":
    unittest.main()
