"""Local scope warns (never silently runs through) another agent's quiet window. Fakes only."""
import contextlib
import importlib.util
import io
import json
import os
from pathlib import Path
import tempfile
import unittest
from unittest import mock

spec = importlib.util.spec_from_file_location('quiet_warn_runner', Path(__file__).with_name('admitted-run.py'))
runner = importlib.util.module_from_spec(spec)
spec.loader.exec_module(runner)

BOOKING = {'id': 'res-123', 'holder': 'mercury', 'regime': 'quiet', 'est_end': '2026-12-21T15:21:00Z'}


class QuietLocalWarnTests(unittest.TestCase):
    def test_reader_only_returns_a_deferring_current_booking(self):
        for status, current, want in (
                (97, BOOKING, BOOKING),
                (0, BOOKING, None),
                (97, None, None)):
            with self.subTest(status=status, current=current):
                result = mock.Mock(returncode=status, stdout=json.dumps({'current': current}))
                with mock.patch.object(runner.shutil, 'which', return_value='/fixture/sirsi'), \
                        mock.patch.object(runner.subprocess, 'run', return_value=result):
                    self.assertEqual(runner.quiet_reader('m5'), want)

    def run_local(self, reader, enforce=False):
        child = mock.Mock(pid=12345)
        child.wait.return_value = 0
        env = {'SIRSI_ROUTER_URL': 'https://unreachable.invalid'}
        if enforce:
            env['SIRSI_MAAT_QUIET_ENFORCE_LOCAL'] = '1'
        err = io.StringIO()
        with tempfile.TemporaryDirectory() as raw, \
                mock.patch.dict(os.environ, {'HOME': raw, **env}, clear=True), \
                mock.patch.object(runner.sys, 'argv', ['sirsi-maat-run', '--scope', 'local', '--agent', 'ra', '--work', 'quiet-fixture', '--', '/owned/fake-work']), \
                mock.patch.object(runner.signal, 'signal'), \
                mock.patch.object(runner.socket, 'gethostname', return_value='m5'), \
                mock.patch.object(runner, 'quiet_reader', reader, create=True), \
                mock.patch.object(runner, 'process_identity', return_value=(os.getpid(), 'fixture-start')), \
                mock.patch.object(runner, 'local_wait_terminal', side_effect=lambda c, t: c.wait(timeout=t)), \
                mock.patch.object(runner, 'local_bind_owned_child', side_effect=lambda c, b: None), \
                mock.patch.object(runner, 'local_owned_identity', return_value=mock.Mock(uid=1, real_uid=1, group=1)), \
                mock.patch.object(runner, 'release_local_child'), \
                mock.patch.object(runner, 'local_stop_owned'), \
                mock.patch.object(runner.subprocess, 'Popen', return_value=child) as spawn, \
                contextlib.redirect_stderr(err):
            code = runner.main()
            terminal = json.loads(next(Path(raw).glob('.sirsi/evidence/maat-runs/*/terminal.json')).read_text())
        return code, spawn, err.getvalue(), terminal

    def test_active_booking_by_another_agent_warns_and_still_runs(self):
        code, spawn, err, terminal = self.run_local(lambda host: BOOKING)
        self.assertEqual(code, 0)
        spawn.assert_called_once()
        for part in ('mercury', '15:21Z', 'res-123', 'm5', 'NOT deferred (warn-first)'):
            self.assertIn(part, err)
        self.assertIn('res-123', terminal['quiet_window_notice'])

    def test_enforce_switch_refuses(self):
        code, spawn, err, terminal = self.run_local(lambda host: BOOKING, enforce=True)
        self.assertNotEqual(code, 0)
        spawn.assert_not_called()
        self.assertIn('mercury', err)
        self.assertIn('res-123', terminal['quiet_window_notice'])

    def test_no_booking_no_warning(self):
        code, spawn, err, terminal = self.run_local(lambda host: None)
        self.assertEqual(code, 0)
        self.assertNotIn('quiet window', err)
        self.assertNotIn('quiet_window_notice', terminal)

    def test_own_booking_is_not_a_warning(self):
        code, _, err, _ = self.run_local(lambda host: dict(BOOKING, holder='ra'))
        self.assertEqual(code, 0)
        self.assertNotIn('quiet window active', err)

    def test_unreachable_reader_warns_could_not_check_and_runs_even_when_enforced(self):
        def down(host):
            raise OSError('router unreachable')
        code, spawn, err, terminal = self.run_local(down, enforce=True)
        self.assertEqual(code, 0)
        spawn.assert_called_once()
        self.assertIn('could not check', err)
        self.assertIn('could not check', terminal['quiet_window_notice'])

    def test_refused_text_in_booking_does_not_enable_enforcement(self):
        for field in ('id', 'holder'):
            with self.subTest(field=field):
                code, spawn, err, terminal = self.run_local(lambda host: dict(BOOKING, **{field: 'REFUSED-fixture'}))
                self.assertEqual(code, 0)
                spawn.assert_called_once()
                self.assertIn('REFUSED-fixture', terminal['quiet_window_notice'])

    def test_refused_text_in_reader_failure_stays_fail_open(self):
        def down(host):
            raise OSError('connection REFUSED by fixture')
        for enforce in (False, True):
            with self.subTest(enforce=enforce):
                code, spawn, err, terminal = self.run_local(down, enforce=enforce)
                self.assertEqual(code, 0)
                spawn.assert_called_once()
                self.assertIn('REFUSED', terminal['quiet_window_notice'])


if __name__ == '__main__':
    unittest.main()
