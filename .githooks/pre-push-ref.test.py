#!/usr/bin/env python3
"""Exercise the real pre-push hook in disposable repositories with inert tools."""
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest

ROOT = Path(__file__).resolve().parent.parent
REAL_GIT = shutil.which('git')
ZERO = '0' * 40


class HookRefs(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(prefix='prepush-refs-')
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        self.repo = self.root / 'repo'
        self.repo.mkdir()
        self.bin = self.root / 'bin'
        self.bin.mkdir()
        self.env = {'PATH': str(self.bin) + ':/usr/bin:/bin', 'HOME': str(self.root),
                    'MAAT_GATE_LOCK': 'off', 'MAAT_ADVISE': 'off', 'MAAT_BUILD_RULES': 'off',
                    'MAAT_RAILS_LOCK': str(self.root / 'no-window'),
                    'GIT_CONFIG_NOSYSTEM': '1', 'GIT_CONFIG_GLOBAL': '/dev/null',
                    'TEST_GIT': REAL_GIT, 'TEST_LOG': str(self.root / 'tools.log')}
        self.git('init', '-q', '-b', 'main')
        self.git('config', 'user.name', 'Fixture')
        self.git('config', 'user.email', 'fixture@example.invalid')
        self.git('config', 'core.hooksPath', '/dev/null')
        self.git('config', 'maintenance.auto', 'false')  # no detached git after a commit
        (self.repo / 'VERSION').write_text('1\n')
        (self.repo / 'README').write_text('one\n')
        self.commit('initial')
        self.base = self.git('rev-parse', 'HEAD').stdout.strip()
        self.git('update-ref', 'refs/remotes/origin/main', self.base)
        (self.repo / 'VERSION').write_text('2\n')
        self.commit('version')
        self.version = self.git('rev-parse', 'HEAD').stdout.strip()
        (self.repo / 'README').write_text('two\n')
        self.commit('ordinary')
        self.head = self.git('rev-parse', 'HEAD').stdout.strip()
        for name in ('pre-push', 'gate-lock.sh', 'gate-advise.sh'):
            (self.repo / '.githooks').mkdir(exist_ok=True)
            shutil.copy(ROOT / '.githooks' / name, self.repo / '.githooks' / name)
        self.script('git', '''#!/bin/sh
if [ "$1" = diff ] && [ "${FAIL_DIFF:-}" = 1 ]; then echo "injected diff failure" >&2; exit 71; fi
if [ "$1" = diff ] && [ "${FAIL_DIFF:-}" = all ] && [ "$#" = 4 ]; then echo "injected all-files diff failure" >&2; exit 72; fi
if [ "$1" = log ] && [ "${FAIL_HISTORY:-}" = 1 ]; then echo "injected history failure" >&2; exit 73; fi
if [ "$1" = rev-parse ] && [ "${2:-}" = --is-shallow-repository ] && [ "${FAIL_SHALLOW:-}" = 1 ]; then exit 74; fi
if [ "$1" = rev-parse ] && [ "${2:-}" = --is-shallow-repository ] && [ "${CLAIM_SHALLOW:-}" = 1 ]; then echo true; exit 0; fi
exec "$TEST_GIT" "$@"
''')
        self.script('go', '#!/bin/sh\nprintf "go %s\\n" "$*" >> "$TEST_LOG"\nexit 0\n')
        self.script('gofmt', '#!/bin/sh\nexit 0\n')
        # The hook asks gh for the last CI result. The real one calls GitHub and writes
        # $HOME/.local/state/gh, which can race the cleanup of this fixture.
        self.script('gh', '#!/bin/sh\nprintf "gh %s\\n" "$*" >> "$TEST_LOG"\nexit 1\n')

    def script(self, name, content):
        path = self.bin / name
        path.write_text(content)
        path.chmod(0o755)

    def git(self, *args):
        return subprocess.run([REAL_GIT, '-C', str(self.repo), *args], env=self.env,
                              text=True, capture_output=True, check=True)

    def commit(self, message):
        self.git('add', '.')
        self.git('commit', '-qm', message)

    def line(self, local, old, remote='refs/heads/feature', ref='refs/heads/feature'):
        return f'{ref} {local} {remote} {old}\n'

    def hook(self, data, **extra):
        env = dict(self.env, **extra)
        return subprocess.run(['/bin/bash', str(self.repo / '.githooks/pre-push'), 'origin', 'fixture'],
                              cwd=self.repo, env=env, input=data, text=True, capture_output=True, timeout=20)

    def test_multiple_content_refs_refused_in_both_orders(self):
        version_ref = self.line(self.head, self.base, remote='refs/heads/release')
        ordinary = self.line(self.head, self.version)
        for data in (version_ref + ordinary, ordinary + version_ref):
            result = self.hook(data)
            self.assertNotEqual(result.returncode, 0, result.stdout + result.stderr)
            self.assertIn('multiple content refs', result.stderr)
        self.assertFalse((self.root / 'tools.log').exists())

    def test_single_version_escalates_and_single_ordinary_passes(self):
        result = self.hook(self.line(self.head, self.base))
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn('depth: deep', result.stdout)
        self.assertIn('go test -race -short ./...', (self.root / 'tools.log').read_text())
        result = self.hook(self.line(self.head, self.base), MAAT_DEPTH='fast')
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn('depth: deep', result.stdout)
        for remote in ('refs/heads/main', 'refs/heads/release/v2'):
            result = self.hook(self.line(self.head, self.base, remote=remote), MAAT_DEPTH='fast')
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            self.assertIn('depth: deep', result.stdout)
        result = self.hook(self.line(self.head, self.version))
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn('depth: fast', result.stdout)

    def test_missing_invalid_objects_refuse(self):
        missing = 'f' * 40
        for data in (self.line(self.head, missing), self.line(missing, self.base), self.line('invalid', self.base)):
            result = self.hook(data)
            self.assertNotEqual(result.returncode, 0, result.stdout + result.stderr)

    def test_failed_diff_and_history_refuse(self):
        result = self.hook(self.line(self.head, self.base), FAIL_DIFF='1')
        self.assertNotEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn('change detection failed', result.stderr)
        result = self.hook(self.line(self.head, self.base), FAIL_DIFF='all')
        self.assertNotEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn('change detection failed', result.stderr)
        result = self.hook(self.line(self.head, self.base), FAIL_HISTORY='1')
        self.assertNotEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn('VERSION history detection failed', result.stderr)

    def test_version_change_then_revert_still_escalates(self):
        (self.repo / 'VERSION').write_text('1\n')
        self.git('add', 'VERSION')
        self.git('commit', '-qm', 'revert version')
        reverted = self.git('rev-parse', 'HEAD').stdout.strip()
        result = self.hook(self.line(reverted, self.base))
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn('depth: deep', result.stdout)

    def test_new_branch_base_and_unavailable_base(self):
        result = self.hook(self.line(self.head, ZERO))
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn('depth: deep', result.stdout)
        self.git('update-ref', '-d', 'refs/remotes/origin/main')
        result = self.hook(self.line(self.head, ZERO))
        self.assertNotEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn('cannot determine a comparison base', result.stderr)

    def test_tag_deletion_and_mixed_push(self):
        tag = self.line(self.head, ZERO, remote='refs/tags/v2', ref='refs/tags/v2')
        delete = self.line(ZERO, self.base, remote='refs/heads/old', ref='(delete)')
        result = self.hook(tag + delete)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn('nothing to check', result.stdout)
        result = self.hook(tag + self.line(self.head, self.base) + delete)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn('depth: deep', result.stdout)
        result = self.hook(self.line(self.head, self.base, ref='refs/tags/v2'))
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn('depth: deep', result.stdout)

    def test_non_checkout_commit_refused(self):
        result = self.hook(self.line(self.version, self.base))
        self.assertNotEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn('not checked out', result.stderr)

    def shallow_clone(self, depth):
        for n in range(3):
            (self.repo / 'README').write_text(f'more {n}\n')
            self.commit(f'more {n}')
        shallow = self.root / 'shallow'
        subprocess.run([REAL_GIT, 'clone', '-q', f'--depth={depth}', self.repo.as_uri(), str(shallow)],
                       env=self.env, text=True, capture_output=True, check=True)
        self.repo = shallow
        (shallow / '.githooks').mkdir(exist_ok=True)
        for name in ('pre-push', 'gate-lock.sh', 'gate-advise.sh'):
            shutil.copy(ROOT / '.githooks' / name, shallow / '.githooks' / name)
        self.assertEqual(self.git('rev-parse', '--is-shallow-repository').stdout.strip(), 'true')
        return self.git('rev-parse', 'HEAD').stdout.strip()

    def test_shallow_clone_with_complete_range_allowed(self):
        head = self.shallow_clone(3)
        base = self.git('rev-parse', 'HEAD~1').stdout.strip()
        result = self.hook(self.line(head, base))
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)

    def test_shallow_clone_range_reaching_boundary_refused(self):
        head = self.shallow_clone(2)
        self.git('-c', 'protocol.file.allow=always', 'fetch', '-q', '--depth=1', 'origin', self.base)
        result = self.hook(self.line(head, self.base))
        self.assertNotEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn('shallow Git history', result.stderr)

    def test_shallow_without_a_boundary_list_refused(self):
        data = self.line(self.head, self.version)
        result = self.hook(data, CLAIM_SHALLOW='1')  # shallow file missing
        self.assertIn('shallow Git history', result.stderr)
        self.assertNotEqual(result.returncode, 0)
        (self.repo / '.git' / 'shallow').write_text('')
        result = self.hook(data, CLAIM_SHALLOW='1')  # shallow file empty
        self.assertIn('shallow Git history', result.stderr)
        self.assertNotEqual(result.returncode, 0)

    def test_unknown_history_completeness_refuses(self):
        result = self.hook(self.line(self.head, self.base), FAIL_SHALLOW='1')
        self.assertNotEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn('cannot determine whether Git history is shallow', result.stderr)

    def test_real_shallow_history_refused_even_when_version_walk_is_empty(self):
        source = self.root / 'history-source'
        source.mkdir()
        self.repo = source
        self.git('init', '-q', '-b', 'main')
        self.git('config', 'user.name', 'Fixture')
        self.git('config', 'user.email', 'fixture@example.invalid')
        self.git('config', 'core.hooksPath', '/dev/null')
        (source / 'README').write_text('base\n')
        self.commit('base without version')
        base = self.git('rev-parse', 'HEAD').stdout.strip()
        (source / 'VERSION').write_text('1\n')
        self.commit('introduce version')
        (source / 'VERSION').unlink()
        self.git('add', '-u')
        self.git('commit', '-qm', 'revert version')
        (source / 'README').write_text('after\n')
        self.commit('later change')
        shallow = self.root / 'shallow'
        subprocess.run([REAL_GIT, 'clone', '-q', '--depth=1', source.as_uri(), str(shallow)],
                       env=self.env, text=True, capture_output=True, check=True)
        self.repo = shallow
        self.git('-c', 'protocol.file.allow=always', 'fetch', '-q', '--depth=1', 'origin', base)
        self.assertEqual(self.git('rev-parse', '--is-shallow-repository').stdout.strip(), 'true')
        head = self.git('rev-parse', 'HEAD').stdout.strip()
        self.assertEqual(self.git('log', '--full-history', '--format=%H', base + '..' + head,
                                  '--', 'VERSION').stdout.strip(), '')
        (shallow / '.githooks').mkdir()
        for name in ('pre-push', 'gate-lock.sh', 'gate-advise.sh'):
            shutil.copy(ROOT / '.githooks' / name, shallow / '.githooks' / name)
        result = self.hook(self.line(head, base))
        self.assertNotEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn('shallow Git history', result.stderr)
        tag = self.line(head, ZERO, remote='refs/tags/v1', ref='refs/tags/v1')
        deletion = self.line(ZERO, base, remote='refs/heads/old', ref='(delete)')
        result = self.hook(tag + deletion)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn('nothing to check', result.stdout)


if __name__ == '__main__':
    unittest.main(verbosity=2)
