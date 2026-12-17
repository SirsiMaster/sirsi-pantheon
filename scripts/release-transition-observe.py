#!/usr/bin/env python3
"""Collect and check a notes transition; never claim or publish a release."""
import importlib.util
import hashlib
import ctypes
import json
import os
from pathlib import Path
import re
import selectors
import signal
import subprocess
import sys
import threading
import time
from datetime import datetime, timezone

sys.dont_write_bytecode = True
spec = importlib.util.spec_from_file_location("release_train_qualify", Path(__file__).with_name("release-train-qualify.py"))
qualifier = importlib.util.module_from_spec(spec)
spec.loader.exec_module(qualifier)

REPO = "SirsiMaster/sirsi-pantheon"
GH = str(Path.home() / ".sirsi/fleet-bin/gh")
MAX_RESPONSE = 8 * 1024 * 1024
MAX_TOTAL_SERIALIZED = 32 * 1024 * 1024
TRUSTED_PATH = "/usr/bin:/bin:/usr/sbin:/sbin:/opt/homebrew/bin"
CLEANUP_WAIT_SECONDS = 5
HAS_OS_WAITID = all(hasattr(os, name) for name in ('waitid', 'P_PID', 'WEXITED', 'WNOHANG', 'WNOWAIT'))


class ObservationCancelled(Exception):
    pass


def cancel_observation(_signum, _frame):
    raise ObservationCancelled("observation cancelled")


def defer_cancellation():
    pending = []
    previous = {}
    try:
        for sig in (signal.SIGINT, signal.SIGTERM):
            previous[sig] = signal.getsignal(sig)
            signal.signal(sig, lambda number, _frame: pending.append(number))
    except BaseException:
        for sig, handler in previous.items():
            signal.signal(sig, handler)
        raise
    return previous, pending


def restore_cancellation(previous):
    # Restore both dispositions as one cancellation boundary. Blocking only
    # this calling thread here does not change the already-started child.
    old_mask = signal.pthread_sigmask(signal.SIG_BLOCK, {signal.SIGINT, signal.SIGTERM})
    try:
        for sig, handler in previous.items():
            signal.signal(sig, handler)
    finally:
        signal.pthread_sigmask(signal.SIG_SETMASK, old_mask)


def child_exited_without_reaping(pid):
    if HAS_OS_WAITID:
        return os.waitid(os.P_PID, pid, os.WEXITED | os.WNOHANG | os.WNOWAIT) is not None
    if sys.platform != 'darwin':
        raise ValueError("non-reaping child observation is unsupported")
    # Python 3.12 on macOS does not expose waitid. Darwin's SDK defines
    # P_PID=1, WNOHANG=1, WEXITED=4, WNOWAIT=0x20 and si_pid at offset 12.
    libc = ctypes.CDLL(None, use_errno=True)
    libc.waitid.argtypes = [ctypes.c_int, ctypes.c_uint, ctypes.c_void_p, ctypes.c_int]
    libc.waitid.restype = ctypes.c_int
    info = ctypes.create_string_buffer(256)
    if libc.waitid(1, pid, info, 0x01 | 0x04 | 0x20) != 0:
        raise OSError(ctypes.get_errno(), "waitid failed")
    observed = ctypes.c_int.from_buffer(info, 12).value
    if observed not in (0, pid):
        raise ValueError("waitid returned a different child")
    return observed == pid


def api(endpoint, timeout=45):
    if threading.current_thread() is not threading.main_thread() or threading.active_count() != 1:
        raise ValueError("GitHub observation requires a single-threaded main process")
    if signal.getsignal(signal.SIGCHLD) != signal.SIG_DFL:
        raise ValueError("GitHub observation requires default child-reaping behavior")
    env = dict(os.environ)
    env["PATH"] = TRUSTED_PATH
    for name in ("GH_TOKEN", "GITHUB_TOKEN", "GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN"):
        env.pop(name, None)
    deadline = time.monotonic() + timeout
    chunks, size = [], 0
    previous, pending = defer_cancellation()
    try:
        process = subprocess.Popen([GH, "api", "--hostname", "github.com", "--paginate", "--slurp", endpoint],
                                   stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, env=env,
                                   start_new_session=True)
    except BaseException:
        restore_cancellation(previous)
        raise
    try:
        try:
            if pending:
                raise ObservationCancelled("observation cancelled during spawn")
            with selectors.DefaultSelector() as selector:
                selector.register(process.stdout, selectors.EVENT_READ)
                while True:
                    if pending:
                        raise ObservationCancelled("observation cancelled")
                    remaining = deadline - time.monotonic()
                    if remaining <= 0:
                        raise ValueError("GitHub read timed out")
                    if not selector.select(min(0.2, remaining)):
                        continue
                    chunk = os.read(process.stdout.fileno(), 65536)
                    if not chunk:
                        break
                    size += len(chunk)
                    if size > MAX_RESPONSE:
                        raise ValueError("GitHub read exceeded response limit")
                    chunks.append(chunk)
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                raise ValueError("GitHub read timed out")
            # Observe exit without reaping. A cancellation at any point in
            # this protected block must still have an unreused group ID.
            while True:
                if pending:
                    raise ObservationCancelled("observation cancelled")
                if child_exited_without_reaping(process.pid):
                    break
                remaining = deadline - time.monotonic()
                if remaining <= 0:
                    raise ValueError("GitHub read timed out")
                time.sleep(min(0.02, remaining))
        except (ValueError, OSError, subprocess.TimeoutExpired, KeyboardInterrupt, ObservationCancelled):
            # The direct child may have exited while a descendant still holds
            # stdout. Do not reap the group leader before attempting cleanup:
            # its unreaped PID cannot be reused for an unrelated group.
            denied = False
            try:
                os.killpg(process.pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
            except PermissionError:
                denied = True
                if process.poll() is None:
                    try:
                        process.kill()
                    except ProcessLookupError:
                        pass
                    except PermissionError:
                        denied = True
            try:
                process.wait(timeout=CLEANUP_WAIT_SECONDS)
            except subprocess.TimeoutExpired:
                denied = True
            if denied:
                raise RuntimeError(f"GitHub read failed; child-group cleanup is unverified (pid {process.pid})")
            if pending:
                raise ObservationCancelled("observation cancelled during cleanup")
            raise
        else:
            # Reap only outside the cleanup handler, after exit was observed.
            # No subsequent exception can signal this numeric group ID.
            exit_code = process.wait(timeout=5)
            if pending:
                raise ObservationCancelled("observation cancelled")
            if exit_code:
                raise ValueError("GitHub read failed")
    finally:
        try:
            restore_cancellation(previous)
        finally:
            process.stdout.close()
    if pending:
        raise ObservationCancelled("observation cancelled")
    value = json.loads(b"".join(chunks))
    if not isinstance(value, list) or not value:
        raise ValueError("GitHub read returned invalid pages")
    return value


def collect(sha, required, read=api):
    prefix = f"repos/{REPO}"
    checks = read(f"{prefix}/commits/{sha}/check-runs?per_page=100")
    statuses = read(f"{prefix}/commits/{sha}/status?per_page=100")
    workflows = read(f"{prefix}/actions/runs?head_sha={sha}&event=push&per_page=100")
    runs = qualifier.flatten(workflows, "workflow_runs")
    if runs == "moving":
        return 2, None
    if runs is None:
        return 1, None
    code, selected = qualifier.select_workflows(runs, sha, None, None, "push", required)
    if code:
        return code, None
    jobs = []
    for path in required:
        run = selected[path]
        if run['run_attempt'] > 20:
            raise ValueError("workflow attempt count exceeds observation limit")
        # Attempt metadata came from the exact selected workflow observation.
        jobs.append([read(f"{prefix}/actions/runs/{run['id']}/attempts/{attempt}/jobs?per_page=100")
                     for attempt in range(1, run['run_attempt'] + 1)])
    documents = [checks, statuses, workflows, *jobs]
    code = qualifier.qualify(sha, None, None, "push", documents, required)
    if code:
        return code, None
    identities = {path: {"run_id": selected[path]["id"], "run_attempt": selected[path]["run_attempt"]}
                  for path in required}
    return 0, {"sha": sha, "workflows": identities, "documents": documents}


def prepared_identity(candidate, version, number, read):
    """Bind a candidate to a merged preparation; this does not grant custody."""
    if not qualifier.OID.fullmatch(candidate) or not re.fullmatch(r"[0-9]+\.[0-9]+\.[0-9]+", version):
        raise ValueError("full candidate and numeric version required")
    if not isinstance(number, int) or isinstance(number, bool) or number <= 0:
        raise ValueError("positive preparation PR number required")
    pages = read(f"repos/{REPO}/pulls/{number}")
    if len(pages) != 1 or not isinstance(pages[0], dict):
        raise ValueError("preparation PR response is invalid")
    pr = pages[0]
    base, head = pr.get('base') or {}, pr.get('head') or {}
    if not isinstance(base, dict) or not isinstance(head, dict) or not isinstance(base.get('repo'), dict) or not isinstance(head.get('repo'), dict):
        raise ValueError("preparation PR references are invalid")
    if (pr.get('number') != number or pr.get('state') != 'closed' or
            pr.get('merged') is not True or not pr.get('merged_at') or
            base.get('ref') != 'main' or (base.get('repo') or {}).get('full_name') != REPO or
            head.get('ref') != f'release/{version}' or (head.get('repo') or {}).get('full_name') != REPO):
        raise ValueError("preparation PR identity is invalid")
    merged, head_sha = pr.get('merge_commit_sha'), head.get('sha')
    if not isinstance(merged, str) or not qualifier.OID.fullmatch(merged) or not isinstance(head_sha, str) or not qualifier.OID.fullmatch(head_sha):
        raise ValueError("preparation PR commit identities are invalid")
    if qualifier.git('cat-file', '-t', head_sha).strip() != b'commit' or qualifier.git('rev-parse', f'{head_sha}^{{tree}}') != qualifier.git('rev-parse', f'{merged}^{{tree}}'):
        raise ValueError("preparation PR head tree differs from merge")
    raw_merge = qualifier.git('cat-file', 'commit', merged)
    headers, separator, _ = raw_merge.partition(b'\n\n')
    merge_parents = [line[7:] for line in headers.splitlines() if line.startswith(b'parent ')]
    if not separator or len(merge_parents) != 1 or not re.fullmatch(rb'[0-9a-f]{40}', merge_parents[0]):
        raise ValueError("preparation must be a single-parent merge commit")
    raw_diff = qualifier.git('diff-tree', '--no-commit-id', '-r', '--raw', '-z', '--no-renames',
                             '--no-ext-diff', merge_parents[0].decode('ascii'), merged, '--')
    fields = raw_diff.split(b'\0')
    if not fields or fields[-1] != b'' or (len(fields) - 1) % 2:
        raise ValueError("invalid preparation diff")
    changed = set()
    for i in range(0, len(fields) - 1, 2):
        header, path = fields[i:i + 2]
        match = re.fullmatch(rb':([0-7]{6}) ([0-7]{6}) [0-9a-f]{40} [0-9a-f]{40} ([A-Z])', header)
        if not match or path in changed:
            raise ValueError("invalid preparation change")
        modes = match.groups()
        if path in (b'VERSION', qualifier.ROOT, qualifier.CANON):
            valid = modes == (b'100644', b'100644', b'M')
        else:
            valid = bool(qualifier.FRAGMENT.fullmatch(path) and path != b'changelog.d/README.md' and
                         modes == (b'100644', b'000000', b'D'))
        if not valid:
            raise ValueError("preparation contains non-release changes")
        changed.add(path)
    if not {b'VERSION', qualifier.ROOT, qualifier.CANON}.issubset(changed) or len(changed) < 4:
        raise ValueError("preparation release changes are incomplete")
    current = candidate
    for _ in range(5000):
        if qualifier.git('cat-file', '-t', current).strip() != b'commit':
            raise ValueError("candidate ancestry is not commits")
        if current == merged:
            break
        raw = qualifier.git('cat-file', 'commit', current)
        headers, separator, _ = raw.partition(b'\n\n')
        parents = [line[7:] for line in headers.splitlines() if line.startswith(b'parent ')]
        if not separator or not parents or not re.fullmatch(rb'[0-9a-f]{40}', parents[0]):
            raise ValueError("preparation merge is not on first-parent history")
        current = parents[0].decode('ascii')
    else:
        raise ValueError("preparation ancestry exceeds limit")
    for commit in (merged, candidate):
        if qualifier.git('ls-tree', commit, '--', 'VERSION') != b'100644 blob ' + qualifier.git('rev-parse', f'{commit}:VERSION').strip() + b'\tVERSION\n':
            raise ValueError("VERSION is not a regular file")
        if qualifier.git('show', f'{commit}:VERSION') != (version + '\n').encode('ascii'):
            raise ValueError("prepared version differs from candidate")
    return {'number': number, 'head': head_sha, 'merge': merged, 'candidate': candidate,
            'version': version, 'pr_observation': pr,
            'scope': 'current-pr-head-tree-and-first-parent-version-and-diff-only; not merge-time review'}


def observe(parent, candidate, read=None, preparation=None):
    started = datetime.now(timezone.utc).isoformat()
    transition = qualifier.classify(parent, candidate)
    if read is None:
        deadline = time.monotonic() + 120
        total = 0

        def read(endpoint):
            nonlocal total
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                raise ValueError("GitHub observation exceeded its time limit")
            value = api(endpoint, timeout=min(45, remaining))
            total += len(json.dumps(value, separators=(",", ":")).encode())
            if total > MAX_TOTAL_SERIALIZED:
                raise ValueError("GitHub observation exceeded its aggregate data limit")
            return value
    identity = prepared_identity(candidate, *preparation, read) if preparation else None
    code, old = collect(parent, qualifier.PUSH_WORKFLOWS, read)
    if code:
        return code, {"stage": "code-parent"}
    code, new = collect(candidate, qualifier.NOTES_PUSH_WORKFLOWS, read)
    if code:
        return code, {"stage": "notes-candidate"}
    return 0, {"schema": "pantheon.release-notes-transition-observation.v1", "repository": REPO,
               "started_at": started, "finished_at": datetime.now(timezone.utc).isoformat(),
               "transition": transition, "preparation": identity, "code_parent": old, "notes_candidate": new,
               "scope": "non-atomic read-only-source-and-checks; not note review, custody, signing or publication"}


def main():
    if len(sys.argv) not in (5, 9) or sys.argv[3] != "--output" or (len(sys.argv) == 9 and sys.argv[5:6] != ['--version']) or (len(sys.argv) == 9 and sys.argv[7:8] != ['--prepared-pr']):
        raise ValueError("usage: release-transition-observe.py PARENT CANDIDATE --output NEW_PRIVATE_FILE [--version VERSION --prepared-pr NUMBER]")
    preparation = None
    if len(sys.argv) == 9:
        if not re.fullmatch(r'[1-9][0-9]*', sys.argv[8]):
            raise ValueError("positive preparation PR number required")
        preparation = (sys.argv[6], int(sys.argv[8]))
    previous = signal.signal(signal.SIGTERM, cancel_observation)
    try:
        code, result = observe(*sys.argv[1:3], preparation=preparation)
    finally:
        signal.signal(signal.SIGTERM, previous)
    if code == 0:
        payload = (json.dumps(result, sort_keys=True, separators=(",", ":")) + "\n").encode()
        fd = os.open(sys.argv[4], os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600)
        with os.fdopen(fd, "wb") as output:
            output.write(payload)
            output.flush()
            os.fsync(output.fileno())
        print(json.dumps({"output": sys.argv[4], "sha256": hashlib.sha256(payload).hexdigest(),
                          "scope": result["scope"]}, sort_keys=True))
    else:
        state = "pending" if code == 2 else "refused"
        print(f"release transition observation: {result['stage']} checks {state}", file=sys.stderr)
    return code


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (KeyboardInterrupt, ObservationCancelled):
        print("release transition observation cancelled", file=sys.stderr)
        sys.exit(130)
    except (ValueError, OSError, RuntimeError, subprocess.TimeoutExpired, json.JSONDecodeError) as error:
        print(f"release transition observation failed: {error}", file=sys.stderr)
        sys.exit(1)
