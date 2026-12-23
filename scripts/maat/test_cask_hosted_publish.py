"""Hosted cask publish controls: real shell steps and source check, fake gh only."""
from pathlib import Path
import hashlib
import os
import subprocess
import tempfile
import textwrap
import unittest

ROOT = Path(__file__).resolve().parents[2]


class HostedCaskPublish(unittest.TestCase):
    def test_hosted_cask_job_does_not_trust_the_prepare_job(self):
        # Run the publish job's real shell steps with the real source check and
        # fake gh. The fake M1 hands over digests that match whatever it sends.
        source = (ROOT / '.github/workflows/release.yml').read_text()
        job = source.split('\n  bump-cask:\n', 1)[1].split('\n  publish-npm:\n', 1)[0]
        token = job.index('secrets.HOMEBREW_TAP_TOKEN')
        self.assertLess(job.index('go build '), token)
        self.assertNotIn('go ', job[token:])

        def step(name):
            block = job.split('      - name: ' + name, 1)[1].split('      - name:', 1)[0]
            return textwrap.dedent(block.split('        run: |\n', 1)[1])

        shells = [step(name) for name in ('Verify the handed-off cask bytes', 'Verify the public DMG digest',
                                          'Publish and read back Casks/sirsi-pantheon.rb')]
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            subprocess.run(['go', 'build', '-o', str(root / 'cask-check'), './tools/cask-check'], cwd=ROOT,
                           env=dict(os.environ, GOPROXY='off', GOFLAGS='-mod=readonly -p=2', GOWORK='off'),
                           check=True, capture_output=True, timeout=300)
            shim = root / 'sha256sum'  # Linux tool stand-in for a bare Mac.
            shim.write_text('#!/bin/sh\nexec shasum -a 256 "$@"\n')
            sleeps = root / 'sleep'  # Counts the retry pauses without taking them.
            sleeps.write_text('#!/bin/sh\necho "$1" >> slept\n')
            sleeps.chmod(0o700)
            gh = root / 'gh'
            # Like GitHub: the PUT answers --jq with the new commit, and a read takes
            # either that commit as ?ref= or the default branch. Anything else fails.
            gh.write_text('''#!/bin/bash
commit=cccccccccccccccccccccccccccccccccccccccc
file=repos/SirsiMaster/homebrew-tools/contents/Casks/sirsi-pantheon.rb
case "$*" in
  "release download"*) mkdir -p "${@: -1}"; printf dmg > "${@: -1}/SirsiPantheon-0.1.0-arm64.dmg" ;;
  "api $file -X PUT "*"--jq .commit.sha") echo put >> put; echo $commit ;;
  "api $file --jq .sha") echo blob ;;
  "api $file?ref=$commit --jq .content" | "api $file --jq .content") base64 < "${SERVED:-sirsi-pantheon.rb}" ;;
  *) exit 9 ;;
esac
''')
            shim.chmod(0o700)
            gh.chmod(0o700)
            dmg = hashlib.sha256(b'dmg').hexdigest()
            # Canonical bytes for this tuple, rendered by the package the check imports.
            template = (ROOT / 'internal/caskrelease/cask.go').read_text()
            body = template.split('return []byte(fmt.Sprintf(`', 1)[1].split('`, in.Version', 1)[0]
            good = body % ('0.1.0', dmg, '', '')  # 0.1.0 predates both guarded blocks.

            def run(cask, served=None, **changes):
                (root / 'put').unlink(missing_ok=True)
                (root / 'slept').unlink(missing_ok=True)
                (root / 'sirsi-pantheon.rb').write_text(cask)
                env = dict(PATH=directory + ':/usr/bin:/bin', RUNNER_TEMP=directory, GITHUB_REF_NAME='v0.1.0',
                           TAG_NAME='v0.1.0', VERSION='0.1.0', SHA256=dmg,
                           CASK_SHA256=hashlib.sha256(cask.encode()).hexdigest())
                env.update(changes)
                if served is not None:
                    (root / 'served.rb').write_text(served)
                    env['SERVED'] = 'served.rb'
                for shell in shells:
                    done = subprocess.run(['/bin/bash', '-euo', 'pipefail', '-c', shell], cwd=root, env=env,
                                          capture_output=True, text=True, timeout=30)
                    if done.returncode:
                        break
                puts = (root / 'put').read_text().count('put') if (root / 'put').exists() else 0
                self.assertLessEqual(puts, 1)
                return done.returncode == 0, puts == 1, done.stdout + done.stderr

            def refused(reason, *args, **changes):
                ok, put, output = run(*args, **changes)
                self.assertEqual((ok, put), (False, False), output)
                self.assertIn(reason, output)

            extra = good.replace('  app "Pantheon.app"\n', '  app "Pantheon.app"\n  system "id"\n')
            self.assertNotEqual(extra, good)
            ok, put, output = run(good)
            self.assertEqual((ok, put), (True, True), output)
            self.assertFalse((root / 'slept').exists())
            # Each bad input is refused before any write, by the check meant for it.
            refused('cask-check: cask bytes do not match', extra)
            refused('sirsi-pantheon.rb: FAILED', good, CASK_SHA256='b' * 64)
            refused('public DMG differs', good, SHA256='b' * 64)
            refused('public DMG differs', good.replace(dmg, 'b' * 64), SHA256='b' * 64)
            refused('cask version differs from tag', good, GITHUB_REF_NAME='v0.1.1')
            # Written, but never served back correctly: refused by cask-check on every read.
            ok, put, output = run(good, served=extra)
            self.assertEqual((ok, put), (False, True), output)
            self.assertIn('cask-check: cask bytes do not match', output)
            self.assertIn('published cask still does not match', output)
            self.assertEqual((root / 'slept').read_text().split(), ['10'] * 6)

if __name__ == '__main__':
    unittest.main()
