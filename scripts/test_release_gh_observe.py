"""Offline process controls; no real gh, publication, or signer is run."""
import importlib.util
import os
from pathlib import Path
import shlex
import signal
import subprocess
import sys
import tempfile
import time
import unittest
from unittest import mock

HELPER = Path(__file__).with_name('release-gh-observe.py').resolve()
spec = importlib.util.spec_from_file_location('release_gh_observe', HELPER)
observer = importlib.util.module_from_spec(spec)
spec.loader.exec_module(observer)


class BoundedGHTests(unittest.TestCase):
    def script(self, directory, body):
        path = Path(directory) / 'fake-gh'
        path.write_text('#!/bin/sh\n' + body + '\n')
        path.chmod(0o755)
        return str(path)

    def test_success_and_nonzero_never_leak_partial_failure(self):
        with tempfile.TemporaryDirectory() as directory:
            good = self.script(directory, 'printf complete')
            with mock.patch.object(observer, 'GH', good):
                self.assertEqual(observer.observe(2, ['api']), (0, b'complete'))
            bad = self.script(directory, 'printf partial; exit 7')
            with mock.patch.object(observer, 'GH', bad):
                # A cleaned-up gh failure has its own code: the release wait may repeat it.
                self.assertEqual(observer.observe(2, ['api']), (125, b''))
                with mock.patch.object(observer.os, 'killpg', side_effect=PermissionError):
                    self.assertEqual(observer.observe(2, ['api']), (126, b''))

    def test_success_signals_group_with_redirected_stdout_descendant(self):
        with tempfile.TemporaryDirectory() as directory:
            marker = Path(directory) / 'marker'
            gh = self.script(directory, f'(/bin/sleep 0.5; /usr/bin/touch {shlex.quote(str(marker))}) >/dev/null 2>&1 & printf complete')
            baseline = subprocess.run([gh], capture_output=True, check=True, timeout=2)
            self.assertEqual(baseline.stdout, b'complete')
            deadline = time.monotonic() + 2
            while not marker.exists() and time.monotonic() < deadline:
                time.sleep(0.01)
            self.assertTrue(marker.exists(), 'unsignaled fixture did not finish')

        with tempfile.TemporaryDirectory() as directory:
            marker = Path(directory) / 'marker'
            gh = self.script(directory, f'(/bin/sleep 0.5; /usr/bin/touch {shlex.quote(str(marker))}) >/dev/null 2>&1 & printf complete')
            real_killpg = os.killpg
            signaled = []

            def signal_owned_group(pid, sig):
                self.assertFalse(observer.exited(pid), 'session leader was not alive at cleanup')
                signaled.append(pid)
                return real_killpg(pid, sig)

            with mock.patch.object(observer, 'GH', gh), \
                 mock.patch.object(observer.os, 'killpg', side_effect=signal_owned_group):
                self.assertEqual(observer.observe(2, ['api']), (0, b'complete'))
            self.assertEqual(len(signaled), 1)
            time.sleep(1)
            self.assertFalse(marker.exists(), 'fixture descendant completed after group signal')

    def test_success_group_cleanup_denial_stops_without_output(self):
        with tempfile.TemporaryDirectory() as directory:
            gh = self.script(directory, 'printf complete')
            with mock.patch.object(observer, 'GH', gh), \
                 mock.patch.object(observer.os, 'killpg', side_effect=PermissionError):
                self.assertEqual(observer.observe(2, ['api']), (126, b''))

    def test_cancel_marker_before_spawn_refuses_without_launch(self):
        with tempfile.TemporaryDirectory() as directory:
            marker = Path(directory) / 'cancel'
            marker.touch()
            with mock.patch.object(observer.subprocess, 'Popen') as spawn:
                self.assertEqual(observer.observe(2, ['api'], cancel_file=marker), (130, b''))
                spawn.assert_not_called()

    def test_cancel_marker_during_wait_stops_owned_child(self):
        with tempfile.TemporaryDirectory() as directory:
            marker = Path(directory) / 'cancel'
            gh = self.script(directory, f'/usr/bin/touch "{marker}"; printf partial; exec /bin/sleep 10')
            with mock.patch.object(observer, 'GH', gh):
                self.assertEqual(observer.observe(2, ['api'], cancel_file=marker), (130, b''))

    def test_cancel_marker_does_not_mask_unverified_group_cleanup(self):
        with tempfile.TemporaryDirectory() as directory:
            marker = Path(directory) / 'cancel'
            gh = self.script(directory, f'/usr/bin/touch "{marker}"; exec /bin/sleep 10')
            real_killpg = os.killpg

            def deny_after_fixture_cleanup(pid, sig):
                real_killpg(pid, sig)
                raise PermissionError('fixture denied')

            with mock.patch.object(observer, 'GH', gh), \
                 mock.patch.object(observer.os, 'killpg', side_effect=deny_after_fixture_cleanup):
                self.assertEqual(observer.observe(2, ['api'], cancel_file=marker), (126, b''))

    def test_cancel_marker_after_handler_restoration_discards_output(self):
        with tempfile.TemporaryDirectory() as directory:
            marker = Path(directory) / 'cancel'
            gh = self.script(directory, 'printf complete')
            real_mask = signal.pthread_sigmask
            calls = []

            def mark_at_restore(how, sigs):
                if not calls:
                    calls.append(True)
                    marker.touch()
                return real_mask(how, sigs)

            with mock.patch.object(observer, 'GH', gh), \
                 mock.patch.object(observer.signal, 'pthread_sigmask', side_effect=mark_at_restore):
                self.assertEqual(observer.observe(2, ['api'], cancel_file=marker), (130, b''))
            self.assertTrue(calls)

    def test_signal_during_handler_restoration_discards_output(self):
        with tempfile.TemporaryDirectory() as directory:
            gh = self.script(directory, 'printf complete')
            real_mask = signal.pthread_sigmask
            calls = []

            def signal_at_restore(how, sigs):
                if not calls:
                    calls.append(True)
                    os.kill(os.getpid(), signal.SIGTERM)
                return real_mask(how, sigs)

            with mock.patch.object(observer, 'GH', gh), \
                 mock.patch.object(observer.signal, 'pthread_sigmask', side_effect=signal_at_restore):
                self.assertEqual(observer.observe(2, ['api']), (130, b''))
            self.assertTrue(calls)

    def test_cancel_marker_read_error_stops_before_launch(self):
        with mock.patch.object(observer.os, 'lstat', side_effect=PermissionError('fixture')), \
             mock.patch.object(observer.subprocess, 'Popen') as spawn:
            self.assertEqual(observer.observe(2, ['api'], cancel_file='/fixture/cancel'), (126, b''))
            spawn.assert_not_called()

    def test_requested_python_c_cli_accepts_cancel_file(self):
        with tempfile.TemporaryDirectory() as directory:
            marker = Path(directory) / 'cancel'
            marker.touch()
            result = subprocess.run([sys.executable, '-B', '-c', HELPER.read_text(),
                                     '--cancel-file', str(marker), '2', 'api'],
                                    capture_output=True, check=False, timeout=3)
            self.assertEqual(result.returncode, 130)
            self.assertEqual(result.stdout, b'')

    def test_inherited_pipe_is_bounded_and_partial_output_discarded(self):
        with tempfile.TemporaryDirectory() as directory:
            gh = self.script(directory, 'printf partial; (sleep 10) & exit 0')
            started = time.monotonic()
            with mock.patch.object(observer, 'GH', gh):
                result = observer.observe(0.1, ['api'])
            self.assertEqual(result, (124, b''))
            self.assertLess(time.monotonic() - started, 3)

    def test_oversize_and_denied_group_cleanup_stop(self):
        with tempfile.TemporaryDirectory() as directory:
            gh = self.script(directory, 'printf 123456789; sleep 10')
            with mock.patch.object(observer, 'GH', gh), mock.patch.object(observer, 'MAX_OUTPUT', 4):
                self.assertEqual(observer.observe(2, ['api']), (124, b''))
            real_killpg = os.killpg

            def deny_after_fixture_cleanup(pid, sig):
                real_killpg(pid, sig)
                raise PermissionError('fixture denied')

            with mock.patch.object(observer, 'GH', gh), mock.patch.object(observer.os, 'killpg', side_effect=deny_after_fixture_cleanup):
                self.assertEqual(observer.observe(0.1, ['api']), (126, b''))

    def test_nondefault_reaper_refuses_before_spawn(self):
        with mock.patch.object(observer.signal, 'getsignal', return_value=signal.SIG_IGN), \
             mock.patch.object(observer.subprocess, 'Popen') as spawn:
            self.assertEqual(observer.observe(1, ['api']), (126, b''))
            spawn.assert_not_called()

    def test_child_has_trusted_path_and_no_inherited_tokens(self):
        with tempfile.TemporaryDirectory() as directory:
            gh = self.script(directory, '''test "$PATH" = '/usr/bin:/bin:/usr/sbin:/sbin:/opt/homebrew/bin' || exit 1
test -z "${GH_TOKEN+x}${GITHUB_TOKEN+x}${GH_ENTERPRISE_TOKEN+x}${GITHUB_ENTERPRISE_TOKEN+x}" || exit 2
printf safe''')
            with mock.patch.object(observer, 'GH', gh), mock.patch.dict(os.environ, {
                    'PATH': '/untrusted', 'GH_TOKEN': 'fixture', 'GITHUB_TOKEN': 'fixture'}):
                self.assertEqual(observer.observe(2, ['api']), (0, b'safe'))

    def test_unsupported_nonreaping_runtime_refuses_before_spawn(self):
        with mock.patch.object(observer, 'WAITID', False), mock.patch.object(observer.sys, 'platform', 'unsupported'), \
             mock.patch.object(observer.subprocess, 'Popen') as spawn:
            self.assertEqual(observer.observe(1, ['api']), (126, b''))
            spawn.assert_not_called()

    def test_sigterm_cancels_without_output(self):
        with tempfile.TemporaryDirectory() as directory:
            gh = self.script(directory, 'printf partial; exec sleep 10')
            code = ('import importlib.util,sys; s=importlib.util.spec_from_file_location("g",sys.argv[1]); '
                    'm=importlib.util.module_from_spec(s); s.loader.exec_module(m); '
                    'm.GH=sys.argv[2]; r,_=m.observe(10,["api"]); sys.exit(r)')
            process = subprocess.Popen([sys.executable, '-B', '-c', code, str(HELPER), gh],
                                       stdout=subprocess.PIPE, stderr=subprocess.PIPE)
            try:
                time.sleep(0.2)
                process.send_signal(signal.SIGTERM)
                out, _ = process.communicate(timeout=3)
                self.assertEqual(process.returncode, 130)
                self.assertEqual(out, b'')
            finally:
                if process.poll() is None:
                    process.kill()
                    process.wait()


if __name__ == '__main__':
    unittest.main()
