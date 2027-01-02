"""Check the source-level fork guard; platform runner policy is separate."""
from pathlib import Path
import os
import re
import subprocess
import unittest

ROOT = Path(__file__).resolve().parent.parent
GUARD = "github.event_name != 'pull_request' || github.event.pull_request.head.repo.full_name == github.repository"


def jobs(text):
    return {m.group(1): m.group(2) for m in re.finditer(
        r'(?ms)^  ([a-zA-Z0-9_-]+):\n(.*?)(?=^  [a-zA-Z0-9_-]+:\n|\Z)', text)}


def guard_accepts(event, head, repo):
    return event != 'pull_request' or bool(head) and head == repo


class ForkRunnerPolicy(unittest.TestCase):
    def test_every_pr_reachable_self_hosted_job_has_exact_job_guard(self):
        text = (ROOT / '.github/workflows/ci.yml').read_text()
        self.assertIn('  pull_request:', text)
        found = {name: body for name, body in jobs(text).items()
                 if re.search(r'(?m)^    runs-on:.*self-hosted', body)}
        self.assertEqual(set(found), {'test-go', 'test-extras', 'build'})
        for name, body in found.items():
            with self.subTest(job=name):
                self.assertTrue('    if: ${{ ' + GUARD + ' }}\n' in body,
                                f'{name} lacks the job-level fork guard')
        aggregate = jobs(text)['test']
        self.assertIn('    if: always()', aggregate)
        self.assertIn('[ "$GO_RESULT" = success ] && [ "$EXTRAS_RESULT" = success ]', aggregate)

    def test_guard_refuses_fork_and_missing_head_but_allows_trusted_events(self):
        repo = 'SirsiMaster/sirsi-pantheon'
        for event, head, expected in [('pull_request', 'other/fork', False),
                                      ('pull_request', '', False),
                                      ('pull_request', repo, True),
                                      ('push', '', True)]:
            with self.subTest(event=event, head=head):
                self.assertEqual(guard_accepts(event, head, repo), expected)

    def test_aggregate_refuses_skipped_and_failed_shards(self):
        aggregate = jobs((ROOT / '.github/workflows/ci.yml').read_text())['test']
        step = aggregate.split('      - name: Require every test part\n', 1)[1]
        script = step.split('        run: |\n', 1)[1].split('\n      - ', 1)[0]
        script = '\n'.join(line[10:] for line in script.splitlines())
        for go, extras, swift, expected in [('success', 'success', 'success', 0),
                                            ('skipped', 'skipped', 'success', 1),
                                            ('success', 'failure', 'success', 1),
                                            ('success', 'success', 'cancelled', 1)]:
            env = dict(os.environ, GO_RESULT=go, EXTRAS_RESULT=extras, SWIFT_RESULT=swift)
            result = subprocess.run(['bash', '-c', script], env=env, capture_output=True, check=False)
            with self.subTest(go=go, extras=extras, swift=swift):
                self.assertEqual(result.returncode, expected)

    def test_policy_is_checked_in_ci(self):
        self.assertIn('python3 -B scripts/test_ci_fork_runner_policy.py',
                      (ROOT / '.github/workflows/ci.yml').read_text())


if __name__ == '__main__':
    unittest.main()
