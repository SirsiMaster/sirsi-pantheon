"""Source-contract tests only: never compile, sign, notarize or contact a router."""
from pathlib import Path
import hashlib
import os
import re
import subprocess
import tempfile
import textwrap
import unittest
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[2]
SELECTOR = ROOT / 'scripts/maat/release-supervisor.sh'
RUN = '/bin/bash scripts/maat/release-supervisor.sh run --agent'
PROTECTED_SUPERVISOR_SHA = '70503f210929537a4755e57aa6cc1733ab4aef2b46576f5bc11d0ea36f7298c3'
PROTECTED_SOURCE = 'scripts/maat/release-snapshots/admitted-run-70503f210929.py'


def copy_selector(repo):
    selector = repo / 'scripts/maat/release-supervisor.sh'
    selector.parent.mkdir(parents=True, exist_ok=True)
    selector.write_bytes(SELECTOR.read_bytes())


class ReleaseAdmissionContract(unittest.TestCase):
    def test_all_releases_delegate_without_importing_signing_material(self):
        source = (ROOT / '.github/workflows/release.yml').read_text()
        self.assertIn("PANTHEON_CI_PRIVATE_CACHE_ONLY: '1'", source)
        delegated = source.split('      - name: Select delegated signing client', 1)[1].split('      - name:', 1)[0]
        self.assertIn('if: github.run_attempt == 1', delegated)
        self.assertIn('PANTHEON_SIGNING_EXECUTION=remote-service', delegated)
        for forbidden in ('secrets.MACOS_CERTIFICATE', 'secrets.KEYCHAIN_PWD', 'secrets.APPLE_APP_PASSWORD',
                          'secrets.APOLLO_CI_INFERENCE_READ_KEY', 'secrets.APOLLO_CI_MERCURY_READ_KEY',
                          'security create-keychain', 'security import certificate.p12'):
            self.assertNotIn(forbidden, source)
        self.assertLess(source.index('      - name: Verify v164 release supervisor before reserving a draft'),
                        source.index('      - name: Reserve exact source-bound release draft'))
        for name in ('Verify v164 signer before reserving a draft', 'Verify delegated signer before reserving a draft'):
            signer = source.split('      - name: ' + name, 1)[1].split('      - name:', 1)[0]
            self.assertIn('cmp -s "$HOME/sirsi-sign/bin/sirsi-signd.sh" tools/signing/sirsi-signd.sh', signer)
            self.assertIn('launchctl print', signer)
            self.assertLess(source.index('      - name: ' + name),
                            source.index('      - name: Reserve exact source-bound release draft'))

    def _assert_tap_token_stays_hosted(self, source):
        head, jobs = source.split('\njobs:\n', 1)
        self.assertNotIn('HOMEBREW_TAP_TOKEN', head)
        holders = [block for block in re.split(r'(?m)^(?=  [A-Za-z0-9_-]+:$)', jobs)
                   if 'HOMEBREW_TAP_TOKEN }}' in block]
        self.assertEqual(len(holders), 1)
        self.assertEqual(re.findall(r'(?m)^    runs-on:.*$', holders[0]), ['    runs-on: ubuntu-latest'])
        for wholesale in ('secrets: inherit', 'toJSON(secrets', 'secrets['):
            self.assertNotIn(wholesale, source)

    def test_tap_token_never_reaches_a_self_hosted_job(self):
        source = (ROOT / '.github/workflows/release.yml').read_text()
        self._assert_tap_token_stays_hosted(source)
        for mutant in (
            source.replace('runs-on: ubuntu-latest\n    needs: prepare-cask',
                           'runs-on: [self-hosted, macOS, ARM64, m1]\n    needs: prepare-cask'),
            source.replace('GH_TOKEN: ${{ secrets.GITHUB_TOKEN }}\n          TAG_NAME',
                           'GH_TOKEN: ${{ secrets.HOMEBREW_TAP_TOKEN }}\n          TAG_NAME'),
        ):
            self.assertNotEqual(mutant, source)
            with self.assertRaises(AssertionError):
                self._assert_tap_token_stays_hosted(mutant)

    def test_publish_job_refuses_unexpected_cask_bytes(self):
        source = (ROOT / '.github/workflows/release.yml').read_text()
        block = source.split('      - name: Verify the handed-off cask bytes', 1)[1].split('      - name:', 1)[0]
        shell = textwrap.dedent(block.split('        run: |\n', 1)[1])
        dmg = 'a' * 64
        good = f'cask "sirsi-pantheon" do\n  version "1.2.3"\n  sha256 "{dmg}"\nend\n'
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            # Linux sha256sum stand-in so the fixture also runs on a bare Mac.
            shim = root / 'sha256sum'
            shim.write_text('#!/bin/sh\nexec shasum -a 256 "$@"\n')
            shim.chmod(0o700)

            def run(body, **changes):
                (root / 'sirsi-pantheon.rb').write_text(body)
                env = dict(PATH=directory + ':/usr/bin:/bin', GITHUB_REF_NAME='v1.2.3', VERSION='1.2.3',
                           SHA256=dmg, CASK_SHA256=hashlib.sha256(body.encode()).hexdigest())
                env.update(changes)
                return subprocess.run(['/bin/bash', '-euo', 'pipefail', '-c', shell], cwd=root, env=env,
                                      capture_output=True, text=True, timeout=10).returncode

            self.assertEqual(run(good), 0)
            self.assertNotEqual(run(good, CASK_SHA256='b' * 64), 0)
            self.assertNotEqual(run(good, SHA256='b' * 64), 0)
            self.assertNotEqual(run(good, VERSION='1.2.4'), 0)
            self.assertNotEqual(run(good, GITHUB_REF_NAME='v1.2.4'), 0)
            self.assertNotEqual(run(good.replace('"1.2.3"', '"9.9.9"')), 0)
            self.assertNotEqual(run(good + '  version "9.9.9"\n'), 0)
            self.assertNotEqual(run(good + '  sha256 :no_check\n'), 0)

    def test_private_modcache_is_release_only_and_checked_before_reservation(self):
        source = (ROOT / '.github/workflows/release.yml').read_text()
        menubar = source.index('\n  menubar:\n')
        names = ['Setup Go', 'Use release-only module cache',
                 'Verify private modules in release module cache before reserving a draft',
                 'Reserve exact source-bound release draft']
        at = [source.index('      - name: ' + name, menubar) for name in names]
        self.assertEqual(at, sorted(at))
        env = source[at[1]:at[2]]
        self.assertIn('echo "GOMODCACHE=$(bash scripts/release-prime-modcache.sh --print-dir)" >> "$GITHUB_ENV"', env)
        preflight = source[at[2]:at[3]].split('      - name:', 2)[1]
        self.assertIn('bash scripts/ci-private-sdk.sh bash scripts/release-check-modcache.sh', preflight)
        self.assertIn('if: github.run_attempt == 1', preflight)

    def test_v164_excludes_npm_before_job_starts(self):
        source = (ROOT / '.github/workflows/release.yml').read_text()
        block = source.split('\n  publish-npm:\n', 1)[1]
        # Require the exact job-level full-ref fence, not a step-level skip.
        conditions = [line for line in block.splitlines() if line.startswith('    if:')]
        self.assertEqual(conditions, ["    if: ${{ github.ref != 'refs/tags/v0.24.164' && github.ref != 'refs/tags/v0.24.165' }}"])

    def test_v164_protects_runtime_and_holds_before_draft(self):
        source = (ROOT / '.github/workflows/release.yml').read_text()
        verify = source.index('/bin/bash scripts/maat/release-supervisor.sh verify')
        reserve = source.index('      - name: Reserve exact source-bound release draft')
        self.assertLess(verify, reserve)
        selector = SELECTOR.read_text()
        self.assertIn('runtime=/usr/local/libexec/sirsi-pantheon/release-runtimes/v0.24.164', selector)
        self.assertIn('== 0:444:1', selector)
        self.assertIn('--scope fabric --protected-cli', selector)
        # This is the selector's protected-route pin, not the current checkout's
        # hash. It does not establish what is enrolled on the host. Preserve
        # both hash gates and signatures; enrollment needs its own evidence.
        self.assertIn('supervisor_sha=' + PROTECTED_SUPERVISOR_SHA, selector)
        self.assertEqual(hashlib.sha256((ROOT / PROTECTED_SOURCE).read_bytes()).hexdigest(), PROTECTED_SUPERVISOR_SHA)
        self.assertIn('pin "$source_path" "$supervisor_sha"', selector)
        self.assertIn('pin "$supervisor" "$supervisor_sha"', selector)
        self.assertIn('pin "$python" 295b2fd03b2b05f12b6f4887d70dbf43e5358173f8eec0909c121c9bdec2756f', selector)
        self.assertIn('pin "$framework/Python3" 6d3f7badc96687779a34b0bb10b74800b69cd97f7cda4a39a41a35e5d7175d01', selector)
        self.assertIn('pin "$cli" 84a1458f7b85557d91b43063f073fe5b65eb682453546078e82bb85030119688', selector)
        self.assertIn("codesign --verify --strict -R='anchor apple'", selector)
        self.assertIn('certificate leaf[subject.OU] = "9D382WV988"', selector)
        self.assertEqual(source.count(RUN + ' codex-pantheon'), 4)

    def test_protected_source_selected_only_for_exact_protected_versions(self):
        # Run the selector's actual branch prefix. Stop before host checks so
        # this fixture cannot impersonate or exercise a release runner.
        selector = SELECTOR.read_text()
        prefix = selector.split('    [[ ${PANTHEON_RUNNER_NAME', 1)[0]
        script = prefix + '\nfi\nprintf "%s" "$source_path"\n'
        for ref, version, expected in (
            ('refs/tags/v0.24.164', '0.24.164', PROTECTED_SOURCE),
            ('refs/tags/v0.24.165', '0.24.165', PROTECTED_SOURCE),
            ('refs/tags/v0.24.999', '0.24.999', 'scripts/maat/admitted-run.py'),
            ('refs/tags/v0.24.165', '0.24.164', None),
        ):
            with self.subTest(ref=ref, version=version):
                result = subprocess.run(['/bin/bash', '-c', script, 'fixture', 'verify'],
                    env={'GITHUB_REF': ref, 'BUILD_VERSION': version},
                    capture_output=True, text=True, timeout=5)
                if expected is None:
                    self.assertNotEqual(result.returncode, 0)
                else:
                    self.assertEqual(result.returncode, 0, result.stderr)
                    self.assertEqual(result.stdout, expected)

    def test_current_release_source_requires_matching_installed_supervisor(self):
        # Exercise the actual non-protected selector with the current supervisor
        # bytes, but never execute the supervisor or contact a release service.
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            source = root / 'scripts/maat/admitted-run.py'
            source.parent.mkdir(parents=True)
            source.write_bytes((ROOT / 'scripts/maat/admitted-run.py').read_bytes())
            installed = root / '.local/bin/sirsi-maat-run'
            installed.parent.mkdir(parents=True)
            installed.write_bytes(source.read_bytes())
            installed.chmod(0o700)
            env = {'HOME': directory, 'GITHUB_REF': 'refs/tags/v0.24.999', 'BUILD_VERSION': '0.24.999'}
            command = ['/bin/bash', str(SELECTOR), 'verify']
            result = subprocess.run(command, cwd=root, env=env, capture_output=True, text=True, timeout=5)
            self.assertEqual(result.returncode, 0, result.stderr)
            installed.write_bytes(source.read_bytes() + b'\n# mismatch\n')
            result = subprocess.run(command, cwd=root, env=env, capture_output=True, text=True, timeout=5)
            self.assertEqual(result.returncode, 1)
            self.assertIn('does not match release source', result.stderr)

    def test_protected_route_pin_function_rejects_tamper_and_symlink(self):
        selector = SELECTOR.read_text()
        pin = 'pin() {' + selector.split('    pin() {', 1)[1].split('\n    for parent in ', 1)[0]
        script = 'set -euo pipefail\nfail() { exit 1; }\n' + pin + '\npin "$1" "$2"\n'
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            source = root / 'source'
            source.write_bytes((ROOT / PROTECTED_SOURCE).read_bytes())
            digest = PROTECTED_SUPERVISOR_SHA
            def check(path):
                return subprocess.run(['/bin/bash', '-c', script, 'fixture', str(path), digest],
                                      capture_output=True, text=True, timeout=5).returncode
            self.assertEqual(check(source), 0)
            source.write_bytes(b'tampered')
            self.assertNotEqual(check(source), 0)
            source.write_bytes((ROOT / PROTECTED_SOURCE).read_bytes())
            alias = root / 'alias'
            alias.symlink_to(source)
            self.assertNotEqual(check(alias), 0)

    def test_v164_cannot_fall_through_to_legacy_on_unqualified_context(self):
        # The existing alias is a tripwire. Actual platform/tool checks and
        # the real supervisor are never reached in these two controls.
        with tempfile.TemporaryDirectory() as home:
            root = Path(home)
            legacy = root / '.local/bin/sirsi-maat-run'
            legacy.parent.mkdir(parents=True)
            legacy.write_text('#!/bin/bash\nexit 63\n')
            legacy.chmod(0o700)
            copy_selector(root)
            (root / 'scripts/maat/admitted-run.py').write_bytes(legacy.read_bytes())
            env = {'HOME': home, 'GITHUB_REF': 'refs/tags/v0.24.164', 'BUILD_VERSION': '0.24.164'}
            cmd = ['/bin/bash', str(SELECTOR), 'run', '--unused']
            for version, message in [('0.24.162', 'tag/version disagree'),
                                     ('0.24.164', 'qualified runner context required')]:
                with self.subTest(version=version):
                    result = subprocess.run(cmd, cwd=root, env=dict(env, BUILD_VERSION=version),
                                            capture_output=True, text=True, timeout=5)
                    self.assertEqual(result.returncode, 1, result.stderr)
                    self.assertIn(message, result.stderr)

    def test_both_native_payloads_are_inside_one_maintained_supervisor(self):
        source = (ROOT / '.github/workflows/release.yml').read_text()
        block = source.split('      - name: Build + sign + notarize', 1)[1].split('      - name:', 1)[0]
        self.assertNotIn('python3 scripts/maat/admitted-run.py', block)
        start = block.index(RUN)
        self.assertIn('--agent codex-pantheon', block[start:])
        self.assertIn('--register-executor', block[start:])
        self.assertIn('--cpu-cores 1 --timeout 1500 -- /bin/bash -euo pipefail -c', block[start:])
        payload = block[start:].split("-c '\n", 1)[1].split("\n            '", 1)[0]
        for script in ('build-dmg.sh', 'build-pkg.sh'):
            self.assertEqual(block.count('bash scripts/ci-private-sdk.sh scripts/' + script), 1)
            self.assertIn('bash scripts/ci-private-sdk.sh scripts/' + script, payload)
        for mask in ('GOMAXPROCS: "1"', 'GOFLAGS: "-p=1"', 'PANTHEON_BUILD_JOBS: "1"'):
            self.assertIn(mask, block)

    def test_swift_uses_validated_explicit_job_mask(self):
        source = (ROOT / 'scripts/build-dmg.sh').read_text()
        self.assertIn('PANTHEON_BUILD_JOBS="${PANTHEON_BUILD_JOBS:-1}"', source)
        self.assertIn('swift build -c release --jobs "${PANTHEON_BUILD_JOBS}"', source)
        self.assertIn('PANTHEON_BUILD_JOBS must be an integer from 1 to 64', source)

    def test_native_bash_actual_unset_valid_and_invalid_job_arguments(self):
        source = (ROOT / 'scripts/build-dmg.sh').read_text()
        # Execute the actual bounded argument section only. The shell function
        # stands in for Swift; no compiler, signer, router or model is invoked.
        section = source.split('PANTHEON_BUILD_JOBS="${PANTHEON_BUILD_JOBS:-1}"', 1)[1]
        section = 'PANTHEON_BUILD_JOBS="${PANTHEON_BUILD_JOBS:-1}"' + section.split('\ncp ', 1)[0]
        shell = 'PROJECT_ROOT="$1"; swift() { printf "<%s>" "$@"; };\n' + section
        for value, status, expected in [(None,0,'<build><-c><release><--jobs><1>'),
                                         ('1',0,'<build><-c><release><--jobs><1>'),
                                         ('64',0,'<build><-c><release><--jobs><64>'),
                                         ('0',64,None),('65',64,None),('x',64,None)]:
            environment = dict(os.environ)
            environment.pop('PANTHEON_BUILD_JOBS', None)
            if value is not None:
                environment['PANTHEON_BUILD_JOBS'] = value
            with self.subTest(value=value):
                result = subprocess.run(['/bin/bash','-euo','pipefail','-c',shell,'fixture',str(ROOT)],
                    env=environment, capture_output=True, text=True, timeout=5)
                self.assertEqual(result.returncode,status,result.stderr)
                if expected is not None:
                    self.assertEqual(result.stdout,expected)
                else:
                    self.assertNotIn('<build>',result.stdout)

    def test_workflow_contract_rejects_missing_or_unbounded_supervision(self):
        source = (ROOT / '.github/workflows/release.yml').read_text()
        mutations = [source.replace('--register-executor', '--no-executor'),
                     source.replace('--cpu-cores 1', '--cpu-cores 8'),
                     source.replace('PANTHEON_BUILD_JOBS: "1"', 'PANTHEON_BUILD_JOBS: "8"'),
                     source.replace(RUN,
                                    'python3 scripts/maat/admitted-run.py --agent'),
                     source.replace(RUN, 'sirsi-maat-run --agent')]
        for candidate in mutations:
            with self.subTest(candidate=candidate), patch.object(Path, 'read_text', return_value=candidate):
                with self.assertRaises((AssertionError, ValueError)):
                    self.test_both_native_payloads_are_inside_one_maintained_supervisor()

    def test_actual_release_shell_uses_installed_pair_with_space_containing_home(self):
        source = (ROOT / '.github/workflows/release.yml').read_text()
        block = source.split('      - name: Build + sign + notarize', 1)[1].split('      - name:', 1)[0]
        shell = textwrap.dedent(block.split('        run: |\n', 1)[1])
        with tempfile.TemporaryDirectory(prefix='release home with spaces ') as home:
            helper = Path(home) / '.local/bin/sirsi-maat-run'
            helper.parent.mkdir(parents=True)
            # Capture arguments only; do not execute the build/signing payload.
            helper.write_text('#!/bin/bash\nprintf "<%s>" "$@"\nexit 63\n')
            helper.chmod(0o700)
            repo = Path(home) / 'fixture-repo'
            reviewed = repo / 'scripts/maat/admitted-run.py'
            reviewed.parent.mkdir(parents=True)
            reviewed.write_bytes(helper.read_bytes())
            copy_selector(repo)
            env = dict(os.environ, HOME=home, GITHUB_REF='refs/tags/v0.24.162',
                       BUILD_VERSION='0.24.162', GITHUB_RUN_ID='fixture',
                       GITHUB_RUN_ATTEMPT='1', PANTHEON_SIGNING_EXECUTION='remote-service')
            result = subprocess.run(['/bin/bash', '-euo', 'pipefail', '-c', shell],
                                    cwd=repo, env=env, capture_output=True, text=True, timeout=5)
            self.assertEqual(result.returncode, 63, result.stderr)
            self.assertIn('<--register-executor>', result.stdout)
            self.assertIn('<--cpu-cores><1><--timeout><1500>', result.stdout)
            self.assertIn('<pantheon-release-fixture-1>', result.stdout)
            self.assertIn('scripts/build-dmg.sh', result.stdout)
            self.assertIn('scripts/build-pkg.sh', result.stdout)

            reviewed.write_text('different reviewed supervisor\n')
            result = subprocess.run(['/bin/bash', '-euo', 'pipefail', '-c', shell],
                                    cwd=repo, env=env, capture_output=True, text=True, timeout=5)
            self.assertEqual(result.returncode, 1)
            self.assertEqual(result.stdout, '')
            self.assertIn('does not match release source', result.stderr)

    def test_direct_signing_is_rejected_before_supervision(self):
        source = (ROOT / '.github/workflows/release.yml').read_text()
        block = source.split('      - name: Build + sign + notarize', 1)[1].split('      - name:', 1)[0]
        shell = textwrap.dedent(block.split('        run: |\n', 1)[1])
        with tempfile.TemporaryDirectory() as home:
            env = dict(os.environ, HOME=home, PANTHEON_SIGNING_EXECUTION='direct')
            result = subprocess.run(['/bin/bash', '-euo', 'pipefail', '-c', shell],
                                    env=env, capture_output=True, text=True, timeout=5)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn('delegated signing is required', result.stderr)
            self.assertEqual(result.stdout, '')

    def test_missing_installed_supervisor_never_runs_payload(self):
        source = (ROOT / '.github/workflows/release.yml').read_text()
        block = source.split('      - name: Build + sign + notarize', 1)[1].split('      - name:', 1)[0]
        shell = textwrap.dedent(block.split('        run: |\n', 1)[1])
        with tempfile.TemporaryDirectory(prefix='release absent pair ') as home:
            copy_selector(Path(home))
            env = dict(os.environ, HOME=home, GITHUB_RUN_ID='fixture',
                       GITHUB_REF='refs/tags/v0.24.162', BUILD_VERSION='0.24.162',
                       GITHUB_RUN_ATTEMPT='1', PANTHEON_SIGNING_EXECUTION='remote-service')
            result = subprocess.run(['/bin/bash', '-euo', 'pipefail', '-c', shell],
                                    env=env, capture_output=True, text=True, timeout=5)
            self.assertEqual(result.returncode, 1, result.stderr)
            self.assertEqual(result.stdout, '')

    def test_custody_phases_invoke_bound_supervisor_before_payload(self):
        source = (ROOT / '.github/workflows/release.yml').read_text()
        phases = (
            ('Preserve exact first-attempt publication inputs', 'pantheon-custody-create-fixture-1', 'create'),
            ('Restore and verify retained inputs for publication', 'pantheon-custody-restore-fixture-1', 'restore'),
        )
        with tempfile.TemporaryDirectory(prefix='custody home with spaces ') as home:
            root = Path(home)
            repo = root / 'repo'
            reviewed = repo / 'scripts/maat/admitted-run.py'
            reviewed.parent.mkdir(parents=True)
            helper = root / '.local/bin/sirsi-maat-run'
            helper.parent.mkdir(parents=True)
            capture = '#!/bin/bash\nprintf "<%s>" "$@"\nexit 63\n'
            helper.write_text(capture)
            helper.chmod(0o700)
            reviewed.write_text(capture)
            copy_selector(repo)
            bindir = root / 'bin'
            bindir.mkdir()
            git = bindir / 'git'
            git.write_text('#!/bin/bash\nprintf "%s\\n" 0123456789abcdef0123456789abcdef01234567\n')
            git.chmod(0o700)
            tmp = root / 'tmp'
            tmp.mkdir()
            env = dict(os.environ, HOME=home, PATH=str(bindir) + os.pathsep + os.environ.get('PATH', ''),
                       RUNNER_TEMP=str(tmp), GITHUB_RUN_ID='fixture', GITHUB_RUN_ATTEMPT='1',
                       GITHUB_SHA='fixture', GITHUB_WORKSPACE=str(repo),
                       GITHUB_REF='refs/tags/v1.2.3', BUILD_VERSION='1.2.3',
                       PANTHEON_GUARD_ATTEMPT=str(root / 'guard'), PANTHEON_RELEASE_CUSTODY=str(root / 'custody'))
            for name, work, verb in phases:
                with self.subTest(phase=name):
                    block = source.split('      - name: ' + name, 1)[1].split('      - name:', 1)[0]
                    shell = textwrap.dedent(block.split('        run: |\n', 1)[1])
                    result = subprocess.run(['/bin/bash', '-euo', 'pipefail', '-c', shell],
                                            cwd=repo, env=env, capture_output=True, text=True, timeout=5)
                    self.assertEqual(result.returncode, 63, result.stderr)
                    self.assertIn('<--register-executor>', result.stdout)
                    self.assertIn('<' + work + '>', result.stdout)
                    self.assertIn('<' + verb + '>', result.stdout)


if __name__ == '__main__':
    unittest.main()
