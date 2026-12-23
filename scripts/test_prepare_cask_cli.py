import hashlib
import importlib.util
import json
import os
from pathlib import Path
import plistlib
import subprocess
import tempfile
import textwrap
import unittest
from unittest import mock
import zipfile

SCRIPT = Path(__file__).with_name('prepare-cask-cli.py')
spec = importlib.util.spec_from_file_location('prepare_cask_cli', SCRIPT)
subject = importlib.util.module_from_spec(spec)
spec.loader.exec_module(subject)


class PrepareCaskCLITest(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.source = self.root / 'custody'
        self.source.mkdir()
        self.output = self.root / 'out'
        self.output.mkdir()
        self.version = '0.24.183'
        self.commit = 'a' * 40
        self.names = [f'SirsiPantheon-{self.version}-arm64.dmg',
                      f'SirsiPantheon-{self.version}-arm64.pkg',
                      f'SirsiPantheon-{self.version}-arm64-pretoolguard.dmg',
                      'payload-manifest.json', 'Pantheon.app.zip']
        for name in self.names[:-1]:
            (self.source / name).write_bytes(('fixture:' + name).encode())
        self.archive()
        self.write_record()
        self.public = self.root / 'published.dmg'
        self.public.write_bytes((self.source / self.names[0]).read_bytes())
        self.calls = []

    def archive(self, version=None, extra=None):
        with zipfile.ZipFile(self.source / self.names[-1], 'w') as z:
            z.writestr('Pantheon.app/Contents/Info.plist', plistlib.dumps({
                'CFBundleIdentifier': 'ai.sirsi.pantheon',
                'CFBundleShortVersionString': version or self.version}))
            z.writestr('Pantheon.app/Contents/MacOS/sirsi', b'fixture, not executable')
            if extra:
                z.writestr(extra, b'unsafe')

    def write_record(self, commit=None, version=None):
        record = {'commit': commit or self.commit, 'version': version or self.version,
                  'sha256': {n: hashlib.sha256((self.source / n).read_bytes()).hexdigest() for n in self.names}}
        (self.source / 'custody.json').write_text(json.dumps(record))

    def run_process(self, args, **kwargs):
        self.calls.append(args)
        if args[0] == '/usr/bin/ditto':
            with zipfile.ZipFile(args[-2]) as z:
                z.extractall(args[-1])
        elif args[0] == '/usr/bin/codesign':
            self.assertIn('9D382WV988', args[args.index('-R') + 1])
            self.assertIn('certificate leaf[field.1.2.840.113635.100.6.1.13] exists', args[args.index('-R') + 1])
        else:
            self.fail('unexpected process')

    def prepare(self):
        with mock.patch.object(subject.subprocess, 'run', side_effect=self.run_process):
            return subject.prepare(self.source, self.output, self.version, self.commit, self.public)

    def test_success_requires_app_and_cli_signatures(self):
        cli = self.prepare()
        self.assertEqual(cli, self.output / 'Pantheon.app/Contents/MacOS/sirsi')
        self.assertEqual([c[0] for c in self.calls], ['/usr/bin/ditto', '/usr/bin/codesign', '/usr/bin/codesign'])
        self.assertIn('identifier "ai.sirsi.pantheon"', self.calls[1][self.calls[1].index('-R') + 1])
        self.assertIn('identifier "sirsi"', self.calls[2][self.calls[2].index('-R') + 1])

    def test_wrong_commit_or_version_refused_before_extraction(self):
        for kwargs in ({'commit': 'b' * 40}, {'version': '0.24.184'}):
            with self.subTest(kwargs=kwargs):
                self.write_record(**kwargs)
                with self.assertRaises(ValueError):
                    self.prepare()
                self.assertEqual(self.calls, [])

    def test_missing_or_tampered_custody_refused(self):
        for mutate in ('missing', 'tampered', 'public_mismatch'):
            with self.subTest(mutate=mutate):
                target = self.source / self.names[1]
                original = target.read_bytes()
                if mutate == 'missing':
                    target.unlink()
                elif mutate == 'tampered':
                    target.write_bytes(b'altered')
                else:
                    self.public.write_bytes(b'different public bytes')
                with self.assertRaises((OSError, ValueError)):
                    self.prepare()
                self.assertEqual(self.calls, [])
                target.write_bytes(original)
                self.public.write_bytes((self.source / self.names[0]).read_bytes())

    def test_valid_digest_cannot_authorize_unsafe_archive(self):
        self.archive(extra='../escape')
        self.write_record()
        with self.assertRaises(RuntimeError):
            self.prepare()
        self.assertEqual(self.calls, [])

    def test_bundle_version_and_signature_fail_closed(self):
        self.archive(version='0.24.184')
        self.write_record()
        with self.assertRaises(ValueError):
            self.prepare()
        self.assertEqual(len(self.calls), 1)

    def test_signature_failure_is_not_ignored(self):
        def fail_signature(args, **kwargs):
            if args[0] == '/usr/bin/codesign':
                raise subprocess.CalledProcessError(1, args)
            self.run_process(args, **kwargs)
        with mock.patch.object(subject.subprocess, 'run', side_effect=fail_signature):
            with self.assertRaises(subprocess.CalledProcessError):
                subject.prepare(self.source, self.output, self.version, self.commit, self.public)

    def test_cli_signature_failure_is_not_ignored(self):
        def fail_cli(args, **kwargs):
            if args[0] == '/usr/bin/codesign' and args[-1].endswith('/sirsi'):
                raise subprocess.CalledProcessError(1, args)
            self.run_process(args, **kwargs)
        with mock.patch.object(subject.subprocess, 'run', side_effect=fail_cli):
            with self.assertRaises(subprocess.CalledProcessError):
                subject.prepare(self.source, self.output, self.version, self.commit, self.public)

    def test_missing_cli_or_extra_manifest_entry_refused(self):
        record = json.loads((self.source / 'custody.json').read_text())
        record['sha256']['unexpected'] = 'b' * 64
        (self.source / 'custody.json').write_text(json.dumps(record))
        with self.assertRaises(ValueError):
            self.prepare()
        self.assertEqual(self.calls, [])
        with zipfile.ZipFile(self.source / self.names[-1], 'w') as z:
            z.writestr('Pantheon.app/Contents/Info.plist', plistlib.dumps({
                'CFBundleIdentifier': 'ai.sirsi.pantheon', 'CFBundleShortVersionString': self.version}))
        self.write_record()
        with self.assertRaises(OSError):
            self.prepare()
        self.assertEqual([c[0] for c in self.calls], ['/usr/bin/ditto'])

    def test_workflow_keeps_same_run_custody_and_all_three_cask_checks(self):
        workflow = (SCRIPT.parent.parent / '.github/workflows/release.yml').read_text()
        prepare = workflow.split('  prepare-cask:', 1)[1].split('  bump-cask:', 1)[0]
        publish = workflow.split('  bump-cask:', 1)[1].split('  publish-npm:', 1)[0]
        self.assertIn('name: pantheon-release-custody-${{ github.run_id }}', prepare)
        self.assertIn('scripts/prepare-cask-cli.py', prepare)
        self.assertEqual(prepare.count('cask-release render'), 1)
        self.assertEqual(prepare.count('cask-release verify'), 1)
        # Hosted checks: exact bytes from source before the PUT and on read-back.
        check = '"$RUNNER_TEMP/cask-check" "$VERSION" "$SHA256" '
        self.assertEqual(publish.count(check), 2)
        self.assertLess(publish.index(check + 'sirsi-pantheon.rb'), publish.index('-X PUT'))
        self.assertLess(publish.index('-X PUT'), publish.index(check + 'published-cask.rb'))
        self.assertNotIn('go run ./cmd/sirsi cask-release', prepare + publish)

class CaskReadBackTest(unittest.TestCase):
    """Runs the publish step's own shell against a fake gh, cask check and sleep."""
    commit = 'c' * 40

    def publish(self, stale_reads):
        workflow = (SCRIPT.parent.parent / '.github/workflows/release.yml').read_text()
        step = workflow.split('- name: Publish and read back Casks/', 1)[1].split('  publish-npm:', 1)[0]
        script = textwrap.dedent(step.split('        run: |\n', 1)[1])
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            fakes = {
                'gh': f"""#!/bin/bash
echo "$*" >> calls
case "$*" in
  *"-X PUT"*) echo {self.commit} ;;
  *"--jq .sha"*) echo oldblob ;;
  *) reads=$(grep -c -- '--jq .content' calls)
     if (( reads <= {stale_reads} )); then echo old | base64; else base64 < sirsi-pantheon.rb; fi ;;
esac
""",
                'cask-check': '#!/bin/bash\ncmp -s "$3" sirsi-pantheon.rb\n',
                'sleep': '#!/bin/bash\n',
            }
            for name, body in fakes.items():
                (root / name).write_text(body)
                (root / name).chmod(0o755)
            (root / 'sirsi-pantheon.rb').write_text('cask\n')
            env = {'PATH': f'{root}:{os.environ["PATH"]}', 'RUNNER_TEMP': temp,
                   'VERSION': '1.0.0', 'SHA256': 'a' * 64, 'GH_TOKEN': 'fake'}
            done = subprocess.run(['bash', '-c', script], cwd=root, env=env, capture_output=True, text=True, timeout=60)
            calls = (root / 'calls').read_text().splitlines()
        self.assertEqual(sum('-X PUT' in c for c in calls), 1)
        return done, [c for c in calls if '--jq .content' in c]

    def test_stale_reads_are_retried_at_the_commit_then_the_branch(self):
        done, reads = self.publish(stale_reads=2)
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertEqual(['?ref=' + self.commit in c for c in reads], [True, True, True, False])

    def test_a_cask_that_never_matches_still_fails(self):
        done, reads = self.publish(stale_reads=10 ** 6)
        self.assertNotEqual(done.returncode, 0)
        self.assertIn('still does not match', done.stderr)
        self.assertEqual(len(reads), 7)


if __name__ == '__main__':
    unittest.main()
