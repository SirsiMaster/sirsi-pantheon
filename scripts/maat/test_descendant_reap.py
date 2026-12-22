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
          f'p=subprocess.Popen([sys.executable,"-c",{SLEEP!r}],start_new_session=True)\n'
          'open(sys.argv[1],"w").write(str(p.pid))\n'
          'time.sleep(float(sys.argv[2]))\n')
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
        if self.pidfile.exists():
            pid = int(self.pidfile.read_text())
            if identity(pid):
                os.kill(pid, signal.SIGKILL)

    def sleeper_alive(self):
        return identity(int(self.pidfile.read_text())) is not None

    def fabric(self, program, seconds, timeout):
        record = {}
        command = [sys.executable, '-c', program, str(self.pidfile), str(seconds)]
        code = runner.supervise(command, 'm5', 'lane', 'thread', 'work', timeout, Backend(admission()), record)
        return code, record

    def local(self, seconds, timeout):
        folder = self.root/'evidence'/('0'*32)
        folder.mkdir(parents=True)
        record = {'argv_sha256': 'fixture'}
        command = [sys.executable, '-c', ESCAPE, str(self.pidfile), str(seconds)]
        with mock.patch.object(runner, 'quiet_window_notice', return_value=(None, False)):
            code = runner.supervise_local(command, timeout, record, folder, lambda: None)
        return code, record

    def assert_ended(self, record):
        self.assertFalse(self.sleeper_alive(), record)
        self.assertIn(int(self.pidfile.read_text()), record['escaped_descendants']['ended'])
        self.assertIsNone(self.bystander.poll(), 'unrelated process was harmed')

    def test_fabric_time_limit_ends_setsid_child(self):
        code, record = self.fabric(ESCAPE, 40, 2)
        self.assertEqual(code, 78)
        self.assert_ended(record)

    def test_fabric_time_limit_ends_recorded_orphan(self):
        code, record = self.fabric(ORPHAN, 0, 5)
        self.assertEqual(code, 78)
        self.assert_ended(record)

    def test_local_time_limit_ends_setsid_child(self):
        code, record = self.local(40, 2)
        self.assertEqual(code, 78)
        self.assert_ended(record)

    def test_local_cancel_ends_setsid_child(self):
        def cancel(*_):
            raise InterruptedError('Supervisor interrupted')
        previous = signal.signal(signal.SIGALRM, cancel)
        self.addCleanup(signal.signal, signal.SIGALRM, previous)
        signal.setitimer(signal.ITIMER_REAL, 2)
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

    def test_wrapper_ancestors_and_load_bearing_are_not_signalled(self):
        tracker = runner.DescendantTracker(mock.Mock(pid=self.bystander.pid, returncode=0))
        tracker.load_bearing = {self.bystander.pid}
        for pid in (os.getpid(), os.getppid(), self.bystander.pid):
            tracker.known[pid] = identity(pid)
        with mock.patch.object(runner.os, 'kill') as kill:
            result = tracker.end()
        kill.assert_not_called()
        self.assertEqual(len(result['skipped']), 3, result)


if __name__ == '__main__':
    unittest.main()
