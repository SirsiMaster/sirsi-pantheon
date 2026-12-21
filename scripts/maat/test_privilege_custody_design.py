"""Synthetic boundary controls; no processes, reservations or signals are touched."""
import importlib.util
import os
from pathlib import Path
import unittest
from unittest import mock

spec = importlib.util.spec_from_file_location('custody_runner', Path(__file__).with_name('admitted-run.py'))
runner = importlib.util.module_from_spec(spec)
spec.loader.exec_module(runner)


class CustodyBoundaryTests(unittest.TestCase):
    def child(self):
        child = mock.Mock(pid=42042, returncode=None)
        child._sirsi_fabric_identity = runner._FabricChildIdentity(
            child, child.pid, os.getpid(), os.getuid(), os.getuid(), child.pid, 'birth')
        return child

    def test_uid_transition_with_unobservable_member_keeps_custody(self):
        child = self.child()
        send, reap = mock.Mock(), mock.Mock()
        # Model a bound ordinary child execing a privileged image: the kernel
        # group observer denies its BSD-info lookup, not a fabricated absence.
        with self.assertRaises(runner.Refused):
            runner.stop(child, observe=lambda _: None, send_group=send, reap=reap,
                        snapshot_group=mock.Mock(side_effect=runner.Refused('elevated member not observable')))
        send.assert_not_called()
        reap.assert_not_called()
        self.assertTrue(child._sirsi_fabric_identity.signals_closed)
        self.assertFalse(child._sirsi_fabric_identity.reaped)

    def test_exec_uid_change_is_not_identity_proof(self):
        child = self.child()
        # Inject a terminal wait receipt with a different nonzero UID. The
        # direct-child binding alone does not authorize accepting that receipt.
        def wait(_kind, pid, pointer, _flags):
            info = pointer._obj
            info.pid = pid
            info.uid = os.getuid() + 1
            info.signo = runner.signal.SIGCHLD
            info.code = 1
            info.status = 0
            return 0
        with mock.patch.object(runner.sys, 'platform', 'darwin'):
            with self.assertRaises(runner.LocalWaitRefused):
                runner.fabric_child_terminal(child, wait)
        self.assertIsNone(child.returncode)
        self.assertFalse(child._sirsi_fabric_identity.reaped)

    def test_reaped_handle_cannot_authorize_reused_pid_or_group(self):
        for state in ('returncode', 'reaped', 'reap_started'):
            with self.subTest(state=state):
                child = self.child()
                if state == 'returncode':
                    child.returncode = 0
                else:
                    setattr(child._sirsi_fabric_identity, state, True)
                send, reap = mock.Mock(), mock.Mock()
                with self.assertRaises(runner.Refused):
                    runner.stop(child, observe=mock.Mock(return_value=None), send_group=send,
                                reap=reap, snapshot_group=mock.Mock())
                send.assert_not_called()
                reap.assert_not_called()

    def test_unobservable_extra_descendant_is_not_empty_group(self):
        child = self.child()
        send, reap = mock.Mock(), mock.Mock()
        with self.assertRaises(runner.Refused):
            runner.stop(child, observe=lambda _: 0, send_group=send, reap=reap,
                        snapshot_group=mock.Mock(side_effect=runner.Refused('incomplete enumeration')))
        send.assert_not_called()
        reap.assert_not_called()


if __name__ == '__main__':
    unittest.main()
