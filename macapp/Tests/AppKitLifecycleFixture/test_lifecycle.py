#!/usr/bin/env python3
"""Run with python3 test_lifecycle.py. Requires a usable macOS GUI session.

Only temporary files and child processes created by this test are touched.
The marker models unquarantine, not the production marker or its security checks.
"""
import pathlib
import select
import subprocess
import sys
import tempfile
import unittest

HERE = pathlib.Path(__file__).resolve().parent


def line(process, timeout=8):
    ready, _, _ = select.select([process.stdout], [], [], timeout)
    if not ready:
        raise AssertionError(f"timed out waiting for child output; exit={process.poll()}")
    result = process.stdout.readline()
    if not result:
        raise AssertionError(f"child closed output; exit={process.poll()}")
    return result.rstrip(b"\n").decode()


class Lifecycle(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.temp = tempfile.TemporaryDirectory(prefix="pantheon-appkit-fixture-")
        cls.root = pathlib.Path(cls.temp.name)
        cls.binary = cls.root / "fixture"
        subprocess.run(["/usr/bin/xcrun", "swiftc", str(HERE / "Fixture.swift"), "-o", str(cls.binary)], check=True, timeout=60)

    @classmethod
    def tearDownClass(cls):
        cls.temp.cleanup()

    def setUp(self):
        self.lock = self.root / self.id().split('.')[-1]
        self.marker = self.lock.with_suffix('.marker')
        self.marker.write_text('quarantined')
        self.children = []

    def tearDown(self):
        for child in self.children:
            if child.poll() is None:
                child.kill()
            child.communicate(timeout=5)

    def launch(self, mode):
        child = subprocess.Popen([str(self.binary), mode, str(self.lock)], stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE, bufsize=0)
        self.children.append(child)
        self.assertEqual(line(child), 'locked')
        return child

    def send(self, child, command):
        child.stdin.write((command + '\n').encode()); child.stdin.flush()

    def contender(self):
        # A separate process represents unquarantine. Its only mutation is to the
        # unique test marker after acquiring the same exclusive flock.
        code = ('import fcntl,sys; f=open(sys.argv[1],"r+"); '
                'print("waiting",flush=True); fcntl.flock(f,fcntl.LOCK_EX); '
                'open(sys.argv[2],"w").write("unquarantined"); print("acquired",flush=True)')
        child = subprocess.Popen([sys.executable, '-u', '-c', code, str(self.lock), str(self.marker)], stdout=subprocess.PIPE, stderr=subprocess.PIPE, bufsize=0)
        self.children.append(child)
        self.assertEqual(line(child), 'waiting')
        return child

    def assert_blocked(self, contender):
        self.assertFalse(select.select([contender.stdout], [], [], .3)[0], 'contender acquired while fixture held lock')
        self.assertEqual(self.marker.read_text(), 'quarantined')

    def test_normal_termination(self):
        app = self.launch('normal'); other = self.contender(); self.assert_blocked(other)
        self.send(app, 'terminate')
        self.assertEqual(line(app), 'should-terminate')
        self.assertEqual(line(app), 'will-terminate'); self.assert_blocked(other)
        self.assertEqual(app.wait(timeout=8), 0)
        self.assertEqual(line(other), 'acquired'); self.assertEqual(other.wait(timeout=8), 0)
        self.assertEqual(self.marker.read_text(), 'unquarantined')

    def test_canceled_termination(self):
        app = self.launch('cancel'); other = self.contender(); self.assert_blocked(other)
        self.send(app, 'terminate')
        self.assertEqual(line(app), 'should-terminate'); self.assertEqual(line(app), 'canceled')
        self.assertEqual(line(other), 'acquired'); self.assertEqual(other.wait(timeout=8), 0)
        self.assertIsNone(app.poll()); self.assertEqual(self.marker.read_text(), 'unquarantined')
        self.send(app, 'quit'); self.assertEqual(app.wait(timeout=8), 0)

    def test_delayed_termination(self):
        app = self.launch('delay'); other = self.contender(); self.assert_blocked(other)
        self.send(app, 'terminate')
        self.assertEqual(line(app), 'should-terminate'); self.assertEqual(line(app), 'delayed')
        self.assert_blocked(other); self.assertIsNone(app.poll())
        self.assertEqual(line(app), 'reply-allow'); self.assertEqual(line(app), 'will-terminate'); self.assert_blocked(other)
        self.assertEqual(app.wait(timeout=8), 0)
        self.assertEqual(line(other), 'acquired'); self.assertEqual(other.wait(timeout=8), 0)
        self.assertEqual(self.marker.read_text(), 'unquarantined')


if __name__ == '__main__':
    unittest.main(verbosity=2)
