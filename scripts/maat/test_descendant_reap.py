"""Time limit/cancel end payload descendants that left the group; real short-lived processes."""
import importlib.util
import os
from pathlib import Path
import signal
import subprocess
import sys
import tempfile
import time
import unittest
from unittest import mock

spec = importlib.util.spec_from_file_location('reap_runner', Path(__file__).with_name('admitted-run.py'))
runner = importlib.util.module_from_spec(spec)
spec.loader.exec_module(runner)
from test_admitted_run import Backend, admission  # noqa: E402  (same directory)

SLEEP = 'import time;time.sleep(40)'
# argv: pidfile, seconds the payload stays alive. Leaves one setsid sleeper.
ESCAPE = ('import subprocess,sys,time\n'
          f'p=subprocess.Popen([sys.executable,"-c",{SLEEP!r},sys.argv[1]],start_new_session=True)\n'
          'open(sys.argv[1],"w").write(str(p.pid))\n'
          'time.sleep(float(sys.argv[2]))\n'
          'sys.exit(int(sys.argv[3]) if len(sys.argv)>3 else 0)\n')
# argv: dir, then script paths. Each script is started detached; the payload then stays.
SPAWN = ('import subprocess,sys,time\n'
         'for script in sys.argv[2:]:\n'
         '    subprocess.Popen([sys.executable,script,sys.argv[1]],start_new_session=True)\n'
         'time.sleep(40)\n')
# A script that records its pid and its own child's pid, both under its file name.
TREE = ('import os,subprocess,sys,time\n'
        f'p=subprocess.Popen([sys.executable,"-c",{SLEEP!r},sys.argv[1]])\n'
        'base=os.path.join(sys.argv[1],os.path.basename(sys.argv[0]))\n'
        'open(base+".pid","w").write(str(os.getpid()))\n'
        'open(base+".child","w").write(str(p.pid))\n'
        'time.sleep(40)\n')
# The setsid middle process exits after 2.5 s, re-parenting its sleeper to pid 1.
ORPHAN = ('import subprocess,sys,time\n'
          f'subprocess.Popen([sys.executable,"-c",{ESCAPE!r},sys.argv[1],"2.5"],start_new_session=True)\n'
          'time.sleep(40)\n')


def identity(pid):
    try:
        row = runner.native_process_info(pid)
    except runner.Refused:
        return None
    return row.start_sec, row.start_usec


@unittest.skipUnless(sys.platform == 'darwin', 'libproc process tree')
class DescendantReapTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.pidfile = self.root/'pid'
        self.addCleanup(self.stop_own_sleeper)
        self.bystander = subprocess.Popen([sys.executable, '-c', SLEEP], start_new_session=True)
        self.addCleanup(self.bystander.wait)
        self.addCleanup(self.bystander.kill)

    def stop_own_sleeper(self):
        for path in (self.pidfile, *self.root.glob('*.pid'), *self.root.glob('*.child')):
            if path.is_file():
                pid = int(path.read_text())
                argv = identity(pid) and runner.native_command(pid)[1]
                if argv and str(self.root) in ' '.join(argv):
                    os.kill(pid, signal.SIGKILL)

    def sleeper_alive(self):
        return identity(int(self.pidfile.read_text())) is not None

    def fabric(self, program, seconds, timeout):
        record = {}
        command = [sys.executable, '-c', program, str(self.pidfile), str(seconds)]
        code = runner.supervise(command, 'm5', 'lane', 'thread', 'work', timeout, Backend(admission()), record)
        return code, record

    def local(self, seconds, timeout, exit_code=0):
        folder = self.root/'evidence'/('0'*32)
        folder.mkdir(parents=True)
        record = {'argv_sha256': 'fixture'}
        command = [sys.executable, '-c', ESCAPE, str(self.pidfile), str(seconds), str(exit_code)]
        with mock.patch.object(runner, 'quiet_window_notice', return_value=(None, False)):
            code = runner.supervise_local(command, timeout, record, folder, lambda: None)
        return code, record

    def assert_ended(self, record):
        self.assertFalse(self.sleeper_alive(), record)
        self.assertIn(int(self.pidfile.read_text()), record['escaped_descendants']['ended'])
        self.assertIsNone(self.bystander.poll(), 'unrelated process was harmed')

    def test_fabric_time_limit_ends_setsid_child(self):
        code, record = self.fabric(ESCAPE, 40, 3)
        self.assertEqual(code, 78)
        self.assert_ended(record)

    def test_fabric_time_limit_ends_recorded_orphan(self):
        code, record = self.fabric(ORPHAN, 0, 5)
        self.assertEqual(code, 78)
        self.assert_ended(record)

    def test_local_time_limit_ends_setsid_child(self):
        code, record = self.local(40, 3)
        self.assertEqual(code, 78)
        self.assert_ended(record)

    def test_local_cancel_ends_setsid_child(self):
        def cancel(*_):
            raise InterruptedError('Supervisor interrupted')
        previous = signal.signal(signal.SIGALRM, cancel)
        self.addCleanup(signal.signal, signal.SIGALRM, previous)
        signal.setitimer(signal.ITIMER_REAL, 3)
        code, record = self.local(40, 30)
        self.assertEqual(code, 78)
        self.assert_ended(record)

    def test_fabric_normal_exit_leaves_detached_child(self):
        code, record = self.fabric(ESCAPE, 1.5, 20)
        self.assertEqual(code, 0, record)
        self.assertTrue(self.sleeper_alive())
        self.assertNotIn('escaped_descendants', record)

    def test_local_normal_exit_leaves_detached_child(self):
        code, record = self.local(1.5, 20)
        self.assertEqual(code, 0, record)
        self.assertTrue(self.sleeper_alive())
        self.assertNotIn('escaped_descendants', record)

    def test_recycled_pid_with_another_start_time_is_not_signalled(self):
        tracker = runner.DescendantTracker(mock.Mock(pid=self.bystander.pid, returncode=0))
        start = identity(self.bystander.pid)
        tracker.known[self.bystander.pid] = (start[0] - 1, start[1])
        with mock.patch.object(runner.os, 'kill') as kill:
            result = tracker.end()
        kill.assert_not_called()
        self.assertEqual(result, dict(ended=[], skipped=[
            dict(pid=self.bystander.pid, reason='pid reused: start time differs')]))

    def test_local_failed_exit_leaves_detached_child(self):
        code, record = self.local(1.5, 20, exit_code=3)
        self.assertEqual(code, 3, record)
        self.assertTrue(self.sleeper_alive())
        self.assertNotIn('escaped_descendants', record)

    def test_wrapper_and_pid_one_are_not_signalled(self):
        tracker = runner.DescendantTracker(mock.Mock(pid=self.bystander.pid, returncode=0))
        tracker.known[os.getpid()] = identity(os.getpid())
        with mock.patch.object(runner.os, 'kill') as kill:
            result = tracker.end(grace=0)
        self.assertNotIn(os.getpid(), [call.args[0] for call in kill.call_args_list])
        self.assertIn(dict(pid=os.getpid(), reason='wrapper or pid 1'), result['skipped'])
        self.assertIn(1, tracker.protected)

    def test_load_bearing_pidfile_written_after_the_tracker_started(self):
        home = self.root/'home'
        (home/'.sirsi').mkdir(parents=True)
        for name in ('gemma-server.pid', 'gemma-worker.pid', 'router-informer.pid'):
            with self.subTest(name=name), mock.patch.object(runner.Path, 'home', return_value=home):
                tracker = runner.DescendantTracker(mock.Mock(pid=self.bystander.pid, returncode=0))
                (home/'.sirsi'/name).write_text(str(self.bystander.pid))
                tracker.known[self.bystander.pid] = identity(self.bystander.pid)
                with mock.patch.object(runner.os, 'kill') as kill:
                    result = tracker.end(grace=0)
                (home/'.sirsi'/name).unlink()
                kill.assert_not_called()
                self.assertEqual(result['skipped'], [
                    dict(pid=self.bystander.pid, reason='load-bearing service pidfile')])

    def test_lane_session_and_its_child_survive_while_a_plain_sibling_ends(self):
        for name in ('claude', 'worker.py'):
            (self.root/name).write_text(TREE)
        command = [sys.executable, '-c', SPAWN, str(self.root), str(self.root/'claude'), str(self.root/'worker.py')]
        record = {}
        code = runner.supervise(command, 'm5', 'lane', 'thread', 'work', 4, Backend(admission()), record)
        self.assertEqual(code, 78)
        pid = {key: int((self.root/key).read_text())
               for key in ('claude.pid', 'claude.child', 'worker.py.pid', 'worker.py.child')}
        self.assertTrue(identity(pid['claude.pid']), record)
        self.assertTrue(identity(pid['claude.child']), record)
        self.assertFalse(identity(pid['worker.py.pid']), record)
        self.assertFalse(identity(pid['worker.py.child']), record)
        self.assertEqual(record['escaped_descendants']['skipped'], [
            dict(pid=pid['claude.pid'], reason='lane or fabric process')])

    def test_lane_names(self):
        python = '/opt/x/Python.app/Contents/MacOS/Python'
        for executable, argv in (
                ('/u/.local/share/claude/versions/2.1.0', ['claude', '--print']),
                ('/opt/bin/node', ['node', '/lib/@anthropic-ai/claude-code/cli.js']),
                ('/lib/@openai/codex/vendor/codex-aarch64-apple-darwin', ['codex', 'exec']),
                ('/u/.local/bin/sirsi', ['sirsi', 'router', 'wake-loop']),
                ('/bin/bash', ['bash', '/u/.local/bin/sirsi-gemma-worker.sh']),
                ('/bin/zsh', ['/bin/zsh', '-lc', 'exec "$@"', '/bin/zsh', 'claude', '--print']),
                (None, None), ('/bin/sleep', [])):
            with self.subTest(executable=executable, argv=argv):
                self.assertTrue(runner.lane_identity(executable, argv))
        for executable, argv in (
                ('/bin/sleep', ['sleep', '40']), (python, [python, '-c', 'pass']),
                (python, [python, '/private/tmp/claude-501/x/build.py']),
                (python, [python, '/u/.local/bin/sirsi-maat-run'])):
            with self.subTest(executable=executable, argv=argv):
                self.assertFalse(runner.lane_identity(executable, argv))

    def test_unexpected_observe_error_keeps_the_payload_and_signals_nothing(self):
        real = runner._native_group_pids
        def broken(group, listpids, kind=2):
            if kind == 6:
                raise RuntimeError('injected')
            return real(group, listpids, kind)
        with mock.patch.object(runner, '_native_group_pids', broken):
            code, record = self.fabric(ESCAPE, 1.5, 20)
            self.assertEqual((code, record['status']), (0, 'success'), record)
            self.assertEqual(record['descendant_tracking_error'], 'injected')
            self.stop_own_sleeper()
            code, record = self.fabric(ESCAPE, 40, 3)
        self.assertEqual(code, 78)
        self.assertTrue(self.sleeper_alive(), record)
        self.assertNotIn('escaped_descendants', record)
        self.assertEqual(record['descendant_tracking_error'], 'injected')

    def test_observe_lets_a_cancel_through(self):
        tracker = runner.DescendantTracker(mock.Mock(pid=self.bystander.pid, returncode=0))
        with mock.patch.object(tracker, '_snapshot', side_effect=InterruptedError('cancel')), \
                self.assertRaises(InterruptedError):
            tracker.observe(force=True)


if __name__ == '__main__':
    unittest.main()
