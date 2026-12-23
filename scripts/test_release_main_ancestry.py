"""Exercise the real ancestry check using local disposable Git repositories."""
import os
import re
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest

SCRIPT = Path(__file__).with_name('check-release-main-ancestry.sh')


class ReleaseAncestry(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(prefix='pantheon-ancestry-')
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        self.origin = self.root / 'origin.git'
        self.work = self.root / 'work'
        self.git('init', '--bare', str(self.origin), cwd=self.root)
        self.git('init', '-b', 'main', str(self.work), cwd=self.root)
        self.git('config', 'user.name', 'fixture')
        self.git('config', 'user.email', 'fixture@example.invalid')
        (self.work / 'file').write_text('first\n')
        self.git('add', 'file')
        self.git('commit', '-m', 'first')
        self.first = self.git('rev-parse', 'HEAD').stdout.strip()
        self.git('remote', 'add', 'origin', str(self.origin))
        self.git('push', 'origin', 'main')

    def git(self, *args, cwd=None):
        return subprocess.run(['git', *args], cwd=cwd or self.work,
                              check=True, text=True, capture_output=True)

    def check(self, commit):
        env = dict(os.environ, GIT_TERMINAL_PROMPT='0')
        return subprocess.run(['bash', str(SCRIPT), commit], cwd=self.work,
                              text=True, capture_output=True, env=env, timeout=20)

    def test_main_commit_passes(self):
        result = self.check(self.first)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn('accepted', result.stdout)

    def test_annotated_tag_object_peels_to_checked_out_commit(self):
        self.git('tag', '-a', 'v1.0.0', '-m', 'fixture')
        tag_object = self.git('rev-parse', 'v1.0.0^{tag}').stdout.strip()
        result = self.check(tag_object)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn('event=' + self.first, result.stdout)

    def test_divergent_commit_refused(self):
        self.git('checkout', '-b', 'side')
        (self.work / 'file').write_text('side\n')
        self.git('commit', '-am', 'side')
        result = self.check(self.git('rev-parse', 'HEAD').stdout.strip())
        self.assertNotEqual(result.returncode, 0)
        self.assertIn('not on fetched main', result.stderr)

    def test_checkout_mismatch_and_missing_object_refused(self):
        self.git('commit', '--allow-empty', '-m', 'next')
        for commit in (self.first, 'f' * 40):
            with self.subTest(commit=commit):
                self.assertNotEqual(self.check(commit).returncode, 0)

    def test_fetch_failure_refused(self):
        self.git('remote', 'set-url', 'origin', str(self.root / 'missing.git'))
        self.assertNotEqual(self.check(self.first).returncode, 0)

    def test_fresh_main_not_stale_local_tracking_ref(self):
        self.git('commit', '--allow-empty', '-m', 'next')
        next_commit = self.git('rev-parse', 'HEAD').stdout.strip()
        self.git('push', 'origin', 'main')
        # Deliberately rewind the local tracking ref after main has advanced.
        self.git('update-ref', 'refs/remotes/origin/main', self.first)
        result = self.check(next_commit)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn('main=' + next_commit, result.stdout)

    def test_historical_ancestor_passes_after_main_advances(self):
        self.git('commit', '--allow-empty', '-m', 'next')
        self.git('push', 'origin', 'main')
        self.git('checkout', '--detach', self.first)
        result = self.check(self.first)
        self.assertEqual(result.returncode, 0, result.stderr)

    def test_stale_positive_tracking_ref_does_not_accept_side_commit(self):
        self.git('checkout', '-b', 'side')
        self.git('commit', '--allow-empty', '-m', 'side')
        side = self.git('rev-parse', 'HEAD').stdout.strip()
        self.git('update-ref', 'refs/remotes/origin/main', side)
        result = self.check(side)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn('not on fetched main', result.stderr)

    def test_git_comparison_failure_is_not_misreported_as_non_ancestry(self):
        bindir = self.root / 'bin'
        bindir.mkdir()
        git = shutil.which('git')
        self.assertIsNotNone(git)
        wrapper = bindir / 'git'
        wrapper.write_text('#!/bin/bash\nif [ "$1" = merge-base ]; then exit 2; fi\n'
                           + 'exec "' + git + '" "$@"\n')
        wrapper.chmod(0o755)
        env = dict(os.environ, PATH=str(bindir) + os.pathsep + os.environ['PATH'],
                   GIT_TERMINAL_PROMPT='0')
        result = subprocess.run(['bash', str(SCRIPT), self.first], cwd=self.work,
                                text=True, capture_output=True, env=env, timeout=20)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn('comparison failed (git exit 2)', result.stderr)
        self.assertNotIn('not on fetched main', result.stderr)

    def test_gate_precedes_native_release_and_draft(self):
        workflow = (SCRIPT.parent.parent / '.github/workflows/release.yml').read_text()
        self.assertLess(workflow.index('bash scripts/check-release-main-ancestry.sh "$GITHUB_SHA"'),
                        workflow.index('  menubar:\n'))
        self.assertIn('    needs: release\n', workflow)
        self.assertLess(workflow.index('bash scripts/check-release-main-ancestry.sh "$GITHUB_SHA"'),
                        workflow.index('scripts/reserve-release-draft.py'))

    def assert_attempt_guard(self, workflow, job, following_job, side_effect, label, checkout, needs, effect_conditions):
        start = workflow.index('  ' + job + ':\n')
        end = workflow.index('  ' + following_job + ':\n', start) if following_job else len(workflow)
        section = workflow[start:end]
        def step(marker):
            self.assertIn(marker, section, job)
            at = section.index(marker)
            following = section.find('\n      - ', at + len(marker))
            return section[at:following if following >= 0 else len(section)].rstrip()
        guard = '      - name: ' + label + '\n        run: bash scripts/check-release-main-ancestry.sh "$GITHUB_SHA"'
        self.assertEqual(step('      - name: ' + label + '\n'), guard, job)
        self.assertEqual(step(checkout.split('\n', 1)[0] + '\n'), checkout, job)
        self.assertEqual(len(re.findall(r'(?m)^[ \t]*(?:-[ \t]*)?uses:[ \t]*actions/checkout@', section)), 1, job)
        if needs:
            self.assertIn('    needs: ' + needs + '\n', section[:section.index('    steps:')], job)
        self.assertLess(section.index(checkout), section.index(guard))
        self.assertLess(section.index(guard), section.index(side_effect))
        for step_name, expected in effect_conditions:
            body = step('      - name: ' + step_name + '\n')
            conditions = re.findall(r'(?m)^        if:\s*(.*)$', body)
            self.assertEqual(conditions, expected, step_name)

    def test_each_publication_job_checks_its_own_attempt(self):
        workflow = (SCRIPT.parent.parent / '.github/workflows/release.yml').read_text()
        named_checkout = '      - name: Checkout\n        uses: actions/checkout@v4\n        with:\n          fetch-depth: 0'
        cask_checkout = '      - uses: actions/checkout@v4\n        with:\n          ref: ${{ github.ref }}\n          fetch-depth: 0'
        for job, following, effect, label, checkout, needs, effects in [
            ('release', 'menubar', 'bash scripts/ci-private-sdk.sh go build ./cmd/sirsi', 'Verify release commit is on main', named_checkout, None, [('Verify portable engine sources compile', [])]),
            ('menubar', 'prepare-cask', 'scripts/reserve-release-draft.py', 'Verify native attempt commit is on main', named_checkout, 'release', [('Reserve exact source-bound release draft', ['github.run_attempt == 1']), ('Build + sign + notarize DMG and PKG (arm64 — Apple silicon)', ['github.run_attempt == 1']), ('Stage draft and verify exact signed release assets before publication', [])]),
            ('prepare-cask', 'bump-cask', 'cask-release render', 'Verify cask attempt commit is on main', cask_checkout, 'menubar', [('Render and verify the canonical cask bytes', [])]),
            ('bump-cask', 'publish-npm', '-X PUT', 'Verify cask publish commit is on main', cask_checkout, 'prepare-cask', [('Publish and read back Casks/sirsi-pantheon.rb in homebrew-tools', [])]),
            ('publish-npm', None, 'npm publish --provenance', 'Verify npm attempt commit is on main', named_checkout, 'release', [('Publish thoth-init (skip if this version is already on npm)', [])]),
        ]:
            with self.subTest(job=job):
                args = (job, following, effect, label, checkout, needs, effects)
                self.assert_attempt_guard(workflow, *args)
                guard = '      - name: ' + label + '\n        run: bash scripts/check-release-main-ancestry.sh "$GITHUB_SHA"'
                for changed in [
                    guard.replace('run: bash', 'run: echo removed # bash'),
                    guard + '\n        if: ${{ false }}',
                    guard + '\n        continue-on-error: true',
                    guard.replace('        run:', '        # run:'),
                    guard + '\n      - uses: actions/checkout@v4',
                ]:
                    with self.assertRaises(AssertionError):
                        self.assert_attempt_guard(workflow.replace(guard, changed, 1), *args)
                start = workflow.index('  ' + job + ':\n')
                end = workflow.index('  ' + following + ':\n', start) if following else len(workflow)
                section = workflow[start:end]
                for changed in [checkout.replace('          fetch-depth: 0', '          fetch-depth: 1'),
                                checkout + '\n          ref: refs/heads/main']:
                    mutant = workflow[:start] + section.replace(checkout, changed, 1) + workflow[end:]
                    with self.assertRaises(AssertionError):
                        self.assert_attempt_guard(mutant, *args)
                if job in ('prepare-cask', 'bump-cask'):
                    changed = checkout.replace('ref: ${{ github.ref }}', 'ref: refs/heads/main')
                    mutant = workflow[:start] + section.replace(checkout, changed, 1) + workflow[end:]
                    with self.assertRaises(AssertionError):
                        self.assert_attempt_guard(mutant, *args)
                if needs:
                    mutant = workflow[:start] + section.replace('    needs: ' + needs, '    needs: wrong', 1) + workflow[end:]
                    with self.assertRaises(AssertionError):
                        self.assert_attempt_guard(mutant, *args)
                for step_name, _ in effects:
                    marker = '      - name: ' + step_name + '\n'
                    mutant = workflow.replace(marker, marker + '        if: always()\n', 1)
                    with self.assertRaises(AssertionError):
                        self.assert_attempt_guard(mutant, *args)

    def test_gate_precedes_testflight_deployment(self):
        workflow = (SCRIPT.parent.parent / '.github/workflows/ios.yml').read_text()
        testflight = workflow[workflow.index('  testflight:\n'):]
        self.assertIn('fetch-depth: 0', testflight)
        self.assertLess(testflight.index('bash scripts/check-release-main-ancestry.sh "$GITHUB_SHA"'),
                        testflight.index('run: fastlane beta'))


if __name__ == '__main__':
    unittest.main(verbosity=2)
