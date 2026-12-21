"""Exercise the real ancestry check using local disposable Git repositories."""
import os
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

    def test_gate_precedes_testflight_deployment(self):
        workflow = (SCRIPT.parent.parent / '.github/workflows/ios.yml').read_text()
        testflight = workflow[workflow.index('  testflight:\n'):]
        self.assertIn('fetch-depth: 0', testflight)
        self.assertLess(testflight.index('bash scripts/check-release-main-ancestry.sh "$GITHUB_SHA"'),
                        testflight.index('run: fastlane beta'))


if __name__ == '__main__':
    unittest.main(verbosity=2)
