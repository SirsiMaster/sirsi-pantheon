#!/usr/bin/env python3
"""Bound a read-only gh observation; emit no partial stdout on failure.

An optional, caller-owned cancellation marker is checked before spawn, while
waiting, and after signal handlers are restored. Keep it present until the
caller has reconciled the observation.
Group cleanup cannot prove the exit of descendants that leave that group.
A successful group signal does not prove all group members have terminated
by the time the observer returns.
"""
import ctypes
import os
from pathlib import Path
import selectors
import signal
import subprocess
import sys
import threading
import time

MAX_OUTPUT = 8 * 1024 * 1024
GH = str(Path.home() / '.sirsi/fleet-bin/gh')
WAITID = all(hasattr(os, x) for x in ('waitid', 'P_PID', 'WEXITED', 'WNOHANG', 'WNOWAIT'))

# Keep the session leader alive after gh exits. On macOS, signaling a group
# containing only an exited leader can return EPERM, indistinguishable from
# a group with inaccessible members. The private pipe carries gh's real exit
# status before the still-live leader and its group are terminated.
SUPERVISOR = r'''
import os, signal, subprocess, sys
fd = int(sys.argv[1])
try:
    child = subprocess.Popen(sys.argv[2:], close_fds=True)
    os.close(1)
    status = str(child.wait()).encode('ascii') + b'\n'
except OSError:
    try:
        os.close(1)
    except OSError:
        pass
    status = b'error\n'
os.write(fd, status)
os.close(fd)
while True:
    signal.pause()
'''


def exited(pid):
    if WAITID:
        return os.waitid(os.P_PID, pid, os.WEXITED | os.WNOHANG | os.WNOWAIT) is not None
    # Darwin's Python 3.12 omits waitid. Fail before spawn on other platforms.
    libc = ctypes.CDLL(None, use_errno=True)
    libc.waitid.argtypes = [ctypes.c_int, ctypes.c_uint, ctypes.c_void_p, ctypes.c_int]
    libc.waitid.restype = ctypes.c_int
    info = ctypes.create_string_buffer(256)
    if libc.waitid(1, pid, info, 0x01 | 0x04 | 0x20) != 0:
        raise OSError(ctypes.get_errno(), 'waitid failed')
    observed = ctypes.c_int.from_buffer(info, 12).value
    if observed not in (0, pid):
        raise OSError('waitid returned a different child')
    return observed == pid


def cancelled(cancel_file):
    if cancel_file is None:
        return False
    if not os.fspath(cancel_file):
        raise ValueError('empty cancellation marker path')
    try:
        os.lstat(cancel_file)
    except FileNotFoundError:
        return False
    return True


def observe(timeout, args, cancel_file=None):
    if (not 0 < timeout <= 300 or not args or
            threading.current_thread() is not threading.main_thread() or threading.active_count() != 1 or
            signal.getsignal(signal.SIGCHLD) != signal.SIG_DFL or
            (not WAITID and sys.platform != 'darwin')):
        return 126, b''
    deadline = time.monotonic() + timeout
    pending, previous = [], {}
    for sig in (signal.SIGINT, signal.SIGTERM):
        previous[sig] = signal.getsignal(sig)
        signal.signal(sig, lambda number, _frame: pending.append(number))
    process = None
    status_read = status_write = None
    outcome = (126, b'')
    cleanup_unverified = False
    try:
        if pending or cancelled(cancel_file):
            outcome = (130, b'')
        else:
            outcome = None
        if outcome is not None:
            return outcome
        env = dict(os.environ)
        env['PATH'] = '/usr/bin:/bin:/usr/sbin:/sbin:/opt/homebrew/bin'
        for name in ('GH_TOKEN', 'GITHUB_TOKEN', 'GH_ENTERPRISE_TOKEN', 'GITHUB_ENTERPRISE_TOKEN'):
            env.pop(name, None)
        status_read, status_write = os.pipe()
        process = subprocess.Popen([sys.executable, '-B', '-c', SUPERVISOR, str(status_write), GH, *args],
                                   stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, env=env,
                                   pass_fds=(status_write,), start_new_session=True)
        os.close(status_write)
        status_write = None
        data = bytearray()
        status_data = bytearray()
        try:
            with selectors.DefaultSelector() as selector:
                selector.register(process.stdout, selectors.EVENT_READ, 'output')
                selector.register(status_read, selectors.EVENT_READ, 'status')
                while selector.get_map():
                    if pending or cancelled(cancel_file):
                        raise InterruptedError('cancelled')
                    remaining = deadline - time.monotonic()
                    if remaining <= 0:
                        raise TimeoutError('timed out')
                    for key, _ in selector.select(min(0.2, remaining)):
                        chunk = os.read(key.fd, 65536)
                        if not chunk:
                            selector.unregister(key.fileobj)
                        elif key.data == 'output':
                            data.extend(chunk)
                            if len(data) > MAX_OUTPUT:
                                raise ValueError('output exceeded limit')
                        else:
                            status_data.extend(chunk)
                            if len(status_data) > 16:
                                raise ValueError('invalid gh status')
            if not status_data.endswith(b'\n') or not status_data[:-1].lstrip(b'-').isdigit():
                raise ValueError('invalid gh status')
            gh_code = int(status_data[:-1])
            if exited(process.pid):
                raise OSError('session leader exited before cleanup')
        except (OSError, ValueError, TimeoutError, InterruptedError) as error:
            # Keep the leader unreaped until after group signaling, preventing
            # a reused PID from naming an unrelated process group.
            denied = False
            try:
                os.killpg(process.pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
            except PermissionError:
                denied = True
                try:
                    os.kill(process.pid, signal.SIGKILL)
                except (ProcessLookupError, PermissionError):
                    pass
            try:
                process.wait(timeout=5)
            except subprocess.TimeoutExpired:
                denied = True
            # Even a successful group signal cannot prove an escaped child is
            # gone. Callers must reconcile instead of automatically retrying.
            if denied:
                cleanup_unverified = True
                outcome = (126, b'')
            elif isinstance(error, InterruptedError) or pending:
                outcome = (130, b'')
            elif isinstance(error, OSError) and not isinstance(error, TimeoutError):
                outcome = (126, b'')
            else:
                outcome = (124, b'')
        else:
            # EOF does not imply descendants exited: the session leader is
            # deliberately still alive while we signal its owned group.
            try:
                os.killpg(process.pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
            except OSError:
                cleanup_unverified = True
                try:
                    os.kill(process.pid, signal.SIGKILL)
                except OSError:
                    pass
            process.wait(timeout=5)
            # 125: gh itself failed and its group was cleaned up like a success,
            # so a read-only caller may repeat it. Everything else stays 124/126.
            if cleanup_unverified:
                outcome = (126, b'')
            else:
                outcome = (0, bytes(data)) if gh_code == 0 else (125, b'')
    except (OSError, ValueError, subprocess.TimeoutExpired):
        outcome = (126, b'')
    finally:
        for fd in (status_read, status_write):
            if fd is not None:
                os.close(fd)
        if process is not None and process.stdout is not None:
            process.stdout.close()
        old = signal.pthread_sigmask(signal.SIG_BLOCK, {signal.SIGINT, signal.SIGTERM})
        try:
            for sig, handler in previous.items():
                signal.signal(sig, handler)
        finally:
            signal.pthread_sigmask(signal.SIG_SETMASK, old)
    try:
        if pending or cancelled(cancel_file):
            return (126, b'') if cleanup_unverified else (130, b'')
    except (OSError, ValueError):
        return 126, b''
    return outcome


def main():
    try:
        args = sys.argv[1:]
        cancel_file = None
        if args and args[0] == '--cancel-file':
            if len(args) < 4 or not args[1]:
                raise ValueError('cancellation marker, timeout and gh arguments required')
            cancel_file, args = args[1], args[2:]
        if len(args) < 2:
            raise ValueError('timeout and gh arguments required')
        code, output = observe(float(args[0]), args[1:], cancel_file=cancel_file)
    except (ValueError, OverflowError):
        code, output = 126, b''
    if code == 0:
        sys.stdout.buffer.write(output)
    else:
        print('GitHub observation failed or was interrupted; reconcile before retry', file=sys.stderr)
    return code


if __name__ == '__main__':
    sys.exit(main())
