#!/usr/bin/env python3
"""Cooperative native Ma'at launch supervisor, not a security sandbox."""
import argparse
import ctypes
from dataclasses import dataclass
import datetime as dt
import errno
import hashlib
import json
import os
from pathlib import Path
import re
import shlex
import shutil
import signal
import socket
import stat
import subprocess
import sys
import time
import uuid


class Refused(RuntimeError):
    pass


def require_job_safe_command(argv, depth=0):
    """Admission is NOT authority to signal arbitrary jobs.

    Reject known shell/process stop front doors, including shell-wrapped forms.
    This is a cooperative accident guard, not a sandbox for arbitrary programs.
    Supervisor-owned child termination below remains independent of this rule.
    """
    if depth > 12 or not argv:
        raise Refused('Unverifiable stop-command wrapper; use owner-mediated job control')
    if depth == 0:
        require_launchctl_read_only(argv)
    words = list(argv)
    name = Path(words[0]).name
    if name == 'sirsi-maat-run':
        if '--' not in words:
            raise Refused('Supervisor payload separator missing')
        require_job_safe_command(words[words.index('--') + 1:], depth + 1)
        return
    if name in ('pkill', 'killall', 'kill', 'skill', 'fuser'):
        if name == 'kill' and words[1:] in (['-l'], ['-L']):
            return
        raise Refused('Compute admission does not authorize process signals; '
                      'request the exact job from its lifecycle controller, never pattern/PID kill')
    if ((name == 'launchctl' and len(words) > 1 and
         (words[1] in ('bootout', 'unload', 'remove', 'stop', 'kill') or
          (words[1] == 'kickstart' and '-k' in words[2:]))) or
        (name == 'systemctl' and any(word in ('stop', 'restart', 'kill', 'disable')
                                    for word in words[1:])) or
        (name == 'brew' and words[1:2] == ['services'] and
         any(word in ('stop', 'restart', 'kill') for word in words[2:]))):
        raise Refused('Compute admission does not authorize service retirement/restart; '
                      'route the exact service instance to its lifecycle controller')
    if name in ('env', 'command', 'exec', 'nohup', 'sudo', 'timeout'):
        tail = words[1:]
        while tail and (tail[0].startswith('-') or '=' in tail[0]):
            tail.pop(0)
        if name == 'timeout' and tail:
            tail.pop(0)
        require_job_safe_command(tail, depth + 1)
    elif name in ('sh', 'bash', 'zsh', 'dash', 'ksh'):
        if len(words) > 2 and words[1].startswith('-') and 'c' in words[1]:
            lexer = shlex.shlex(words[2], posix=True, punctuation_chars=';&|()<>')
            lexer.whitespace_split = True
            lexer.commenters = '#'
            try:
                tokens = list(lexer)
            except ValueError as error:
                raise Refused('Malformed shell payload') from error
            segment = []
            for token in tokens + [';']:
                if token and set(token) <= set(';&|()<>'):
                    if segment:
                        while segment and '=' in segment[0] and not segment[0].startswith('/'):
                            segment.pop(0)
                        if segment:
                            require_job_safe_command(segment, depth + 1)
                    segment = []
                else:
                    # Grouping and control words introduce a command only at
                    # the start of a segment. Preserve them as arguments elsewhere.
                    if not segment and token in ('{', 'then', 'do', 'else', '!'):
                        continue
                    segment.append(token)


SHELLS = ('sh', 'bash', 'zsh', 'dash', 'ksh')
CONTROL_WORDS = ('{', 'if', 'elif', 'while', 'until', 'then', 'do', 'else', '!', 'time')
HEREDOC = re.compile(r"""<<(-?)[ \t]*\\?(['"]?)([A-Za-z_][\w.-]*)\2""")
SHELL_WORD = re.compile(r"(?:^|[\s/;&|(])(?:sh|bash|zsh|dash|ksh)(?=$|[\s;&|)<])")


def shell_code(body):
    """Shell text without comments or data heredoc bodies; quotes stay intact.

    A heredoc body is kept when its opening line names a shell.
    """
    lines = body.split('\n')
    kept, pending, quote = [], [], ''
    for number, line in enumerate(lines):
        if pending:
            end, dash, feeds_shell = pending[0]
            if (line.lstrip('\t') if dash else line) == end:
                pending.pop(0)
            elif feeds_shell:
                kept.append(line)
            continue
        i = 0
        while i < len(line):
            char = line[i]
            if char == '\\' and quote != "'":
                i += 1
            elif quote:
                quote = '' if char == quote else quote
            elif char in ("'", '"'):
                quote = char
            elif char == '#' and (i == 0 or line[i - 1] in ' \t;&|()'):
                line = line[:i]
                break
            elif line.startswith('<<<', i):
                i += 2
            else:
                match = HEREDOC.match(line, i)
                if match:
                    dash, end = match.group(1), match.group(3)
                    # No terminator (or shift arithmetic): hide nothing.
                    if any(rest.strip() == end for rest in lines[number + 1:]):
                        pending.append((end, dash, bool(SHELL_WORD.search(line))))
                    i = match.end() - 1  # the shared += 1 lands after the delimiter
            i += 1
        kept.append(line)
    return '\n'.join(kept)


def require_launchctl_read_only(argv, depth=0):
    """A payload may use launchctl only for print and list, wrapped or not."""
    if depth > 12 or not argv:
        return
    words = list(argv)
    name = Path(words[0]).name
    if name == 'launchctl':
        if words[1:2] not in (['print'], ['list']):
            raise Refused('Compute admission allows only launchctl print and list; '
                          'route service changes to the lifecycle controller')
    elif name == 'sirsi-maat-run':
        if '--' in words:
            require_launchctl_read_only(words[words.index('--') + 1:], depth + 1)
    elif name in ('env', 'command', 'exec', 'nohup', 'sudo', 'timeout'):
        tail = words[1:]
        while tail and (tail[0].startswith('-') or '=' in tail[0]):
            tail.pop(0)
        if name == 'timeout' and tail:
            tail.pop(0)
        require_launchctl_read_only(tail, depth + 1)
    elif (name in SHELLS and len(words) > 2 and words[1].startswith('-') and
          'c' in words[1] and 'launchctl' in words[2]):
        # Newline is punctuation here: every line starts a command.
        lexer = shlex.shlex(shell_code(words[2].replace('\\' + '\n', ' ')),
                            posix=True, punctuation_chars=';&|()<>' + '\n')
        lexer.whitespace = ' ' + '\t' + '\r'
        lexer.whitespace_split = True
        lexer.commenters = ''
        try:
            tokens = list(lexer)
        except ValueError as error:
            raise Refused('Malformed shell payload') from error
        segment = []
        for token in tokens + [';']:
            if token and set(token) <= set(';&|()<>' + '\n'):
                while segment and (segment[0] in CONTROL_WORDS or
                                   ('=' in segment[0] and not segment[0].startswith('/'))):
                    segment.pop(0)
                require_launchctl_read_only(segment, depth + 1)
                segment = []
            else:
                segment.append(token)


class TransientTransport(Refused):
    """A bounded transport failure; never evidence that a mutation committed."""


class _BSDInfo(ctypes.Structure):
    # Darwin's public sys/proc_info.h: PROC_PIDTBSDINFO (flavor 3).
    _fields_ = [(name, ctypes.c_uint32) for name in (
        'flags', 'status', 'xstatus', 'pid', 'ppid', 'uid', 'gid',
        'ruid', 'rgid', 'svuid', 'svgid', 'reserved')] + [
        ('comm', ctypes.c_char * 16), ('name', ctypes.c_char * 32),
        *[(name, ctypes.c_uint32) for name in (
            'nfiles', 'pgid', 'jobc', 'tdev', 'tpgid')],
        ('nice', ctypes.c_int32), ('start_sec', ctypes.c_uint64),
        ('start_usec', ctypes.c_uint64)]


def native_process_info(pid, include_zombies=False):
    """Existing Darwin public proc_pidinfo metadata; no argv/environment read."""
    if sys.platform != 'darwin' or type(pid) is not int or pid <= 1:
        raise Refused('Native process identity unavailable on this execution host')
    library = ctypes.CDLL('/usr/lib/libproc.dylib', use_errno=True)
    lookup = library.proc_pidinfo
    lookup.argtypes = [ctypes.c_int, ctypes.c_int, ctypes.c_uint64,
                       ctypes.c_void_p, ctypes.c_int]
    lookup.restype = ctypes.c_int
    row = _BSDInfo()
    size = ctypes.sizeof(row)
    # XNU's BSD-info arg=1 explicitly includes the zombie table. Group cleanup
    # needs its unreaped anchor; ordinary live identity reads retain arg=0.
    ctypes.set_errno(0)
    read = lookup(pid, 3, int(include_zombies), ctypes.byref(row), size)
    if read != size or row.pid != pid or row.start_sec <= 0:
        refusal = Refused('Kernel process identity unavailable or changed for PID '+str(pid))
        refusal.denied = read == 0 and ctypes.get_errno() == errno.EPERM
        raise refusal
    return row


def process_identity(pid):
    """Read kernel identity without spawning ps or trusting a cached PID."""
    try:
        row = native_process_info(pid)
    except Refused as refusal:
        if not getattr(refusal, 'denied', False):
            raise
        row = _kinfo_identity(pid, refusal)
    return row.ppid, _process_start(row)


def _kinfo_identity(pid, refusal):
    """Parent and start of another user's process, for identity only.

    macOS 27.3.1 denies proc_pidinfo there (a root sshd sits above every run
    started over SSH); sysctl KERN_PROC_PID, which the Go side reads, still
    answers. Never use this to pick a process to signal.
    """
    library = ctypes.CDLL('/usr/lib/libSystem.B.dylib', use_errno=True)
    lookup = library.sysctl
    lookup.argtypes = [ctypes.POINTER(ctypes.c_int), ctypes.c_uint, ctypes.c_void_p,
                       ctypes.POINTER(ctypes.c_size_t), ctypes.c_void_p, ctypes.c_size_t]
    lookup.restype = ctypes.c_int
    mib = (ctypes.c_int*4)(1, 14, 1, pid)  # CTL_KERN, KERN_PROC, KERN_PROC_PID
    kinfo = ctypes.create_string_buffer(648)  # struct kinfo_proc
    size = ctypes.c_size_t(len(kinfo))
    failed = lookup(mib, 4, kinfo, ctypes.byref(size), None, 0)
    field = lambda offset, width: int.from_bytes(kinfo.raw[offset:offset+width], sys.byteorder, signed=True)
    row = _BSDInfo()
    row.pid, row.ppid = field(40, 4), field(560, 4)
    start = field(0, 8)  # p_starttime seconds
    if failed or size.value != len(kinfo) or row.pid != pid or start <= 0:
        raise refusal
    row.start_sec = start
    return row


def _process_start(row):
    # Match Go time.ANSIC / ps lstart, independent of caller locale.
    stamp = time.localtime(row.start_sec)
    start = ('Mon Tue Wed Thu Fri Sat Sun'.split()[stamp.tm_wday]+' '+
             'Jan Feb Mar Apr May Jun Jul Aug Sep Oct Nov Dec'.split()[stamp.tm_mon-1]+
             f' {stamp.tm_mday:2d} {stamp.tm_hour:02d}:{stamp.tm_min:02d}:{stamp.tm_sec:02d} {stamp.tm_year:04d}')
    return start


def local_resource():
    name = socket.gethostname().split('.')[0].lower()
    names = {'mac': 'm5', 'm5': 'm5', 'm1': 'm1', 'm5-studio': 'studio'}
    if name not in names:
        raise Refused('Host has no enrolled local resource mapping')
    return names[name]


def local_scope_options(args, regime):
    """Local CPU-floor work is not a fabric booking or an offline Ra session."""
    require_local_user()
    if regime != 'build' or args.cpu_cores != 1:
        raise Refused('Local scope supports one cooperative CPU core only; quiet, loaded and shared-resource bookings require fabric admission')
    if args.register_executor or args.iterations != 1 or args.job_timeout is not None:
        raise Refused('Local scope is one foreground job, without fabric executor registration or recurring reservations')


QUIET_ENFORCE_ENV = 'SIRSI_MAAT_QUIET_ENFORCE_LOCAL'


def quiet_reader(host):
    """The existing reader: `sirsi maat should-defer <host> --json` (exit 97 = defer).
    Returns the active reservation dict, or None when clear. Raises on any failure."""
    sirsi = shutil.which('sirsi') or str(Path.home()/'.local/bin/sirsi')
    done = subprocess.run([sirsi, 'maat', 'should-defer', host, '--json'], capture_output=True, text=True, timeout=8)
    if done.returncode not in (0, 97):
        raise RuntimeError('should-defer exit %d' % done.returncode)
    current = json.loads(done.stdout or '{}').get('current')
    return current if done.returncode == 97 and isinstance(current, dict) else None


def quiet_window_notice(agent, reader=None):
    """Warn-first (owner 2026-12-19): local scope never consults the scheduler, so it
    would silently run through another agent's quiet/loaded booking. Fails OPEN."""
    names = {'mac': 'm5', 'm5': 'm5', 'm1': 'm1', 'm5-studio': 'studio'}
    host = names.get(socket.gethostname().split('.')[0].lower())
    if host is None:
        return None, False  # unenrolled host: no booking can name it
    try:
        held = (reader or quiet_reader)(host)
    except Exception as error:
        return "Ma'at: could not check for a quiet window on %s (%s); proceeding (fail-open)." % (host, str(error)[:80]), False
    if not held or not held.get('holder') or held.get('holder') == agent:
        return None, False
    end = str(held.get('est_end') or 'unknown')
    try:
        end = dt.datetime.fromisoformat(end.replace('Z', '+00:00')).astimezone(dt.timezone.utc).strftime('%H:%MZ')
    except ValueError:
        pass
    enforce = os.environ.get(QUIET_ENFORCE_ENV) == '1'
    verdict = ('is REFUSED (%s=1)' % QUIET_ENFORCE_ENV if enforce
               else 'is NOT deferred (warn-first)')
    return (("Ma'at: quiet window active on %s (held by %s until %s, booking %s); this local run %s. "
             "It will compete with a hardware measurement." % (host, held['holder'], end, held.get('id', 'unknown'), verdict)), enforce)


def require_local_user():
    if os.getuid() == 0 or os.geteuid() == 0 or os.getuid() != os.geteuid() or os.getgid() != os.getegid():
        raise Refused('Local CPU scope requires matching ordinary real/effective user and group; elevated execution is not local admission')


def local_transition(folder, record, write=None, sync=None, publish=None, phase=None):
    """Create-only immutable phases; a failed update never truncates intent."""
    phase = phase or ('intent' if record['status'] == 'admitted' else 'running' if record['status'] == 'running' else 'terminal')
    target = folder/(phase+'.json')
    stage = folder/('.'+phase+'-'+uuid.uuid4().hex)
    fd = os.open(stage, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600)
    data = json.dumps(record, sort_keys=True).encode()
    with os.fdopen(fd, 'wb') as output:
        written=(write or (lambda file, value: file.write(value)))(output, data)
        if written!=len(data):raise OSError('Short local receipt write; prior immutable intent retained')
        output.flush()
        (sync or os.fsync)(output.fileno())
        opened = os.fstat(output.fileno())
    # Atomic no-replace publication, unlike rename-overwrite or mode-w updates.
    (publish or (lambda source, destination: os.link(source, destination, follow_symlinks=False)))(stage, target)
    named = stage.lstat()
    if (opened.st_dev, opened.st_ino) != (named.st_dev, named.st_ino):
        raise Refused('Local receipt staging identity changed; retained cleanup debt')
    stage.unlink()
    directory = os.open(folder, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    try:
        os.fsync(directory)
    finally:
        os.close(directory)


LOCAL_RECEIPT_SCHEMA = 'sirsi.maat.local-execution.v1'


def tier1_candidate(command):
    """Routing hint only; the executing Go CLI enforces the closed operation set."""
    path = Path(command[0])
    installed = (str(path) == '/usr/local/libexec/sirsi-pantheon/sirsi'
                 or str(path).endswith('.app/Contents/MacOS/sirsi'))
    if not path.is_absolute() or not installed:
        return False
    try:
        info = path.lstat()
        if not stat.S_ISREG(info.st_mode) or info.st_mode & 0o022 or not info.st_mode & 0o111:
            return False
    except OSError:
        return False
    args = command[1:]
    return (bool(args) and args[0] in ('version', 'vitals', 'diagnose')
            or args[:2] in (['maat', 'triage'], ['maat', 'decisions'], ['maat', 'casebook'], ['thoth', 'status'], ['thoth', 'compact'], ['thoth', 'sync'], ['thoth', 'init'], ['stacklab', 'local'], ['liveness-watch', 'status'])
            or args[:3] == ['liveness-watch', 'run', '--local'])


def select_scope(args, command, regime):
    if args.scope != 'auto':
        return args.scope
    if (args.register_executor or args.iterations != 1 or regime != 'build'
            or args.cpu_cores != 1 or args.job_timeout is not None or not tier1_candidate(command)):
        return 'fabric'
    require_local_user()  # Even the local metadata child must not inherit elevation.
    env = os.environ.copy()
    for key in ('SIRSI_MAAT_EXECUTION_RECEIPT', 'SIRSI_MAAT_LOCAL_EXECUTION_RECEIPT'):
        env.pop(key, None)
    # One bounded local metadata read, never a reachability/error fallback.
    try:
        probe = subprocess.run([command[0], 'version', '--json'], env=env, stdin=subprocess.DEVNULL,
                               capture_output=True, text=True, timeout=5)
        if probe.returncode == 0 and len(probe.stdout)<=65536:
            metadata=json.loads(probe.stdout)
            if isinstance(metadata,dict) and metadata.get('local_admission_schema')==LOCAL_RECEIPT_SCHEMA:
                return 'local'
    except (OSError, ValueError, subprocess.TimeoutExpired):
        pass
    return 'fabric'


def local_group_snapshot(group):
    if sys.platform == 'darwin':
        return native_group_snapshot(group)
    return ps_group_snapshot(group)


def _native_group_pids(group, listpids, kind=2):
    # proc_listpids returns BYTES; its wrapper returns zero on both syscall
    # failure and successful empty result. Clear/check errno on EACH call.
    ctypes.set_errno(0)
    size = listpids(kind, group, None, 0)  # 2 PROC_PGRP_ONLY, 6 PROC_PPID_ONLY
    error = ctypes.get_errno()
    unit = ctypes.sizeof(ctypes.c_int)
    if error or size <= 0 or size % unit or size > (1 << 20) - 64:
        raise Refused('Native process-group sizing unavailable or malformed; no absence inferred')
    capacity = size + 64
    buffer = (ctypes.c_int * (capacity // unit))()
    ctypes.set_errno(0)
    read = listpids(kind, group, buffer, capacity)
    error = ctypes.get_errno()
    if error or read < 0 or read >= capacity or read % unit:
        raise Refused('Native process-group enumeration denied, truncated or malformed; no absence inferred')
    pids = list(buffer[:read // unit])
    if any(pid <= 0 for pid in pids) or len(set(pids)) != len(pids):
        raise Refused('Native process-group PID list malformed; no absence inferred')
    return sorted(pids)


def native_group_snapshot(group):
    """Fresh, bounded Darwin group observation, never a ps-error fallback.

    Same-executor positive control must enumerate our own known-live PID. The
    requested group is enumerated before and after exact BSD-info metadata,
    including zombies, without reading argv/environment or trusting a cache.
    Denial, partial observation and membership drift refuse that observation;
    unresolved uncertainty retains cleanup debt. The kernel API does not
    provide an atomic group snapshot: membership can change between the two
    enumerations, and descendants that leave this process group are outside this
    observation. The double enumeration bounds the race; it does not establish
    complete descendant containment.
    """
    if (sys.platform != 'darwin' or type(group) is not int or not 1 < group <= 0x7fffffff
            or ctypes.sizeof(ctypes.c_int) != 4 or ctypes.sizeof(_BSDInfo) != 136):
        raise Refused('Native process-group observation ABI unavailable')
    library = ctypes.CDLL('/usr/lib/libproc.dylib', use_errno=True)
    listpids = library.proc_listpids
    listpids.argtypes = [ctypes.c_uint32, ctypes.c_uint32, ctypes.c_void_p, ctypes.c_int]
    listpids.restype = ctypes.c_int
    own_pid, own_group = os.getpid(), os.getpgrp()
    def qualify():
        own = native_process_info(own_pid)
        if (own.pid != own_pid or own.pgid != own_group or own.uid != os.getuid()
                or own.ruid != os.getuid() or own.status not in (1, 2, 3, 4)
                or own_pid not in _native_group_pids(own_group, listpids)):
            raise Refused('Native group observer positive control failed; no absence inferred')
    qualify()
    pids = _native_group_pids(group, listpids)
    rows = []
    states = {1: 'I', 2: 'R', 3: 'S', 4: 'T', 5: 'Z'}
    for pid in pids:
        row = native_process_info(pid, include_zombies=True)
        if row.pgid != group or row.status not in states:
            raise Refused('Native group member changed or status unknown; no absence inferred')
        rows.append(dict(pid=row.pid, ppid=row.ppid, pgid=row.pgid,
                         uid=row.uid, status=states[row.status]))
    if _native_group_pids(group, listpids) != pids:
        raise Refused('Native group membership changed during observation; no absence inferred')
    qualify()
    return rows


# Lane sessions and fabric processes are never ended (owner rule), whatever
# started them. Names are what internal/router/wake.go and the registry start:
# claude, codex, sirsi and the sirsi worker scripts, possibly under node or a
# shell. Skipping too much is safe; signalling a lane is not.
_LANE_NAME = re.compile(r'claude|codex|sirsi|(claude|codex)[-_].*|sirsi-(.*-)?(worker|router)\b.*', re.I)
_LANE_DIRS = frozenset(('claude', 'claude-code', 'codex', 'claude.app', 'codex.app'))
_SHELLS = re.compile(r'(ba|z|da|k)?sh|env', re.I)
_INTERPRETERS = re.compile(r'node|bun|deno|python[0-9.]*', re.I)


def lane_identity(executable, argv):
    """True when the executable or the launched script names a lane or fabric process."""
    def names(value):
        parts = value.lower().split('/')
        return bool(_LANE_NAME.fullmatch(parts[-1])) or not _LANE_DIRS.isdisjoint(parts)

    if not executable or not argv:
        return True  # unreadable identity: skip rather than signal
    if names(executable) or names(argv[0]):
        return True
    programs = {executable.rsplit('/', 1)[-1], argv[0].rsplit('/', 1)[-1].lstrip('-')}
    if any(_SHELLS.fullmatch(p) for p in programs):  # includes a login shell about to exec a lane
        return any(names(value) for value in argv[1:])
    if any(_INTERPRETERS.fullmatch(p) for p in programs):
        script = next((value for value in argv[1:] if not value.startswith('-')), None)
        return script is not None and names(script)
    return False


def native_command(pid):
    """Executable path and argv (never the environment); (None, None) if unreadable."""
    library = ctypes.CDLL('/usr/lib/libproc.dylib', use_errno=True)
    buffer = ctypes.create_string_buffer(4096)
    length = library.proc_pidpath(ctypes.c_int(pid), buffer, ctypes.c_uint32(4096))
    if length <= 0:
        return None, None
    executable = os.fsdecode(buffer.raw[:length])
    mib = (ctypes.c_int * 3)(1, 49, pid)  # CTL_KERN, KERN_PROCARGS2
    size = ctypes.c_size_t(1 << 20)
    data = ctypes.create_string_buffer(size.value)
    if ctypes.CDLL(None).sysctl(mib, 3, data, ctypes.byref(size), None, ctypes.c_size_t(0)) or size.value < 4:
        return None, None
    raw = data.raw[:size.value]
    count = int.from_bytes(raw[:4], sys.byteorder)
    rest = raw[4:].partition(b'\0')[2].lstrip(b'\0')  # past the exec path and its padding
    argv = rest.split(b'\0', count)[:count]
    return executable, [os.fsdecode(value) for value in argv]


def load_bearing_pids():
    """internal/guard/loadbearing.go pidfiles, read when needed: a run may write them."""
    pids = set()
    for name in ('gemma-server.pid', 'gemma-worker.pid', 'router-informer.pid'):
        try:
            pids.add(int((Path.home()/'.sirsi'/name).read_text().strip()))
        except InterruptedError:
            raise
        except (OSError, ValueError):
            pass
    return pids


class DescendantTracker:
    """Processes proven to descend from this run's payload, for time limit/cancel.

    A pid is recorded only when seen as a child of the still-unreaped leader, of
    its new-session group, or of an already recorded process. Its kernel start
    time is re-checked before every signal. Lane, fabric and load-bearing
    processes, and everything recorded below them, are never signalled. Darwin
    only. A process whose parent exits before any snapshot sees it, or that a
    system service starts on the payload's behalf, is never recorded.
    """
    def __init__(self, child):
        self.child = child
        self.known = {}  # pid -> (start_sec, start_usec)
        self.parents = {}  # pid -> ppid when first recorded
        self.exempt = {}  # pid -> (start, reason); kept after the process exits
        self.skipped = {}  # pid -> reason
        self.next = 0
        self.failed = None
        self.protected = {1, os.getpid()}

    @staticmethod
    def _info(pid):
        try:
            return native_process_info(pid)
        except Refused:  # exited, zombie or unreadable: never signalled
            return None

    def _exempt(self, pid, start, load_bearing):
        found = self.exempt.get(pid)
        if found and found[0] == start:
            return found[1]
        if pid in load_bearing:
            reason = 'load-bearing service pidfile'
        else:
            executable, argv = native_command(pid)
            if not lane_identity(executable, argv):
                return None
            reason = 'lane or fabric process' if executable and argv else 'identity unreadable'
        self.exempt[pid] = (start, reason)
        return reason

    def observe(self, force=False):
        """Never stops the payload: an unexpected error ends tracking and all signalling."""
        if self.failed or sys.platform != 'darwin' or (not force and time.monotonic() < self.next):
            return
        self.next = time.monotonic() + 1
        try:
            self._snapshot()
        except InterruptedError:  # the wrapper's own cancel
            raise
        except Exception as error:
            self.failed = str(error) or type(error).__name__

    def _snapshot(self):
        listpids = ctypes.CDLL('/usr/lib/libproc.dylib', use_errno=True).proc_listpids
        listpids.argtypes = [ctypes.c_uint32, ctypes.c_uint32, ctypes.c_void_p, ctypes.c_int]
        listpids.restype = ctypes.c_int
        load_bearing = load_bearing_pids()
        queue = []
        for pid, start in list(self.known.items()):
            row = self._info(pid)
            if row is None:
                del self.known[pid]
            elif (row.start_sec, row.start_usec) == start:
                queue.append(pid)

        def record(pid, parent=None, group=None):
            row = self._info(pid)
            if (row is None or pid in self.protected or row.uid != os.getuid() or row.ruid != os.getuid()
                    or (parent is not None and row.ppid != parent)
                    or (group is not None and row.pgid != group)):
                return
            start = (row.start_sec, row.start_usec)
            if self.known.get(pid) != start:
                self.known[pid] = start
                self.parents[pid] = row.ppid
                queue.append(pid)

        leader = self.child.pid
        if self.child.returncode is None:
            row = self._info(leader)
            if row is not None and row.ppid == os.getpid() and row.pgid == leader:
                queue.append(leader)
                try:
                    for pid in _native_group_pids(leader, listpids):
                        if pid != leader:
                            record(pid, group=leader)
                except Refused:
                    pass
        while queue:
            parent = queue.pop()
            before = self._info(parent)
            if before is None:
                continue
            start = (before.start_sec, before.start_usec)
            if parent != leader and (self.known.get(parent) != start
                                     or self._exempt(parent, start, load_bearing)):
                continue  # recycled, or below a process that is never ended
            try:
                children = _native_group_pids(parent, listpids, 6)
            except Refused:
                continue
            after = self._info(parent)  # a parent recycled during the listing proves nothing
            if after is None or (after.start_sec, after.start_usec) != start:
                continue
            for pid in children:
                record(pid, parent=parent)

    def _refusal(self, pid, start, row, load_bearing):
        if pid in self.protected:
            return 'wrapper or pid 1'
        if (row.start_sec, row.start_usec) != start:
            return 'pid reused: start time differs'
        if row.uid != os.getuid() or row.ruid != os.getuid():
            return 'different user'
        reason = self._exempt(pid, start, load_bearing)
        above, seen = self.parents.get(pid), {pid}
        while reason is None and above is not None and above not in seen:
            seen.add(above)
            found, current = self.exempt.get(above), self._info(above)
            if current is not None and (current.start_sec, current.start_usec) == self.known.get(above):
                below = self._exempt(above, self.known[above], load_bearing)
            else:
                below = found and found[1]
            if below:
                reason = 'below pid %d: %s' % (above, below)
            above = self.parents.get(above)
        return reason

    def end(self, grace=2):
        """TERM, then KILL after the grace period, every recorded process still alive."""
        signalled = {}
        for sig in (signal.SIGTERM, signal.SIGKILL):
            sent = set()
            deadline = time.monotonic() + grace
            while not self.failed:
                self.observe(force=True)
                if self.failed:
                    break
                load_bearing = load_bearing_pids()
                alive = False
                # Decide for every process before signalling any, so no lineage is lost.
                targets = []
                for pid, start in list(self.known.items()):
                    row = self._info(pid)
                    if row is None:
                        del self.known[pid]
                        continue
                    reason = self._refusal(pid, start, row, load_bearing)
                    if reason is None:
                        targets.append((pid, start))
                    else:
                        self.skipped[pid] = reason
                for pid in self.skipped:
                    self.known.pop(pid, None)
                for pid, start in targets:
                    if pid not in sent:
                        try:
                            os.kill(pid, sig)
                            sent.add(pid)
                            signalled[pid] = start
                        except ProcessLookupError:
                            continue
                        except PermissionError:
                            self.skipped[pid] = 'signal not permitted'
                            continue
                    alive = True
                if not alive or time.monotonic() >= deadline:
                    break
                time.sleep(0.05)
        ended = []
        for pid, start in sorted(signalled.items()):
            row = self._info(pid)
            if row is not None and (row.start_sec, row.start_usec) == start:
                self.skipped[pid] = 'still alive after SIGKILL'
            else:
                ended.append(pid)
        return dict(ended=ended, skipped=[dict(pid=pid, reason=reason)
                                          for pid, reason in sorted(self.skipped.items())])


def snapshot_before_stop(tracker):
    try:  # a second cancel here must never skip the group stop that follows
        tracker.observe(force=True)
    except (Exception, KeyboardInterrupt):
        pass


def note_tracking_error(tracker, record):
    if tracker and tracker.failed:
        record['descendant_tracking_error'] = tracker.failed


def end_escaped_descendants(tracker, record):
    """Never changes the run's outcome or its reservation handling; evidence only."""
    try:
        result = tracker.end()
        if result['ended'] or result['skipped']:
            record['escaped_descendants'] = result
    except (Exception, KeyboardInterrupt) as error:
        record['escaped_descendants'] = dict(error='Descendant cleanup unconfirmed: '+str(error))


def ps_group_snapshot(group):
    # Non-Darwin compatibility only. Darwin never depends on spawning ps and
    # never chooses this path after a failed native observation.
    probe = subprocess.run(['/bin/ps', '-axo', 'pid=,ppid=,pgid=,uid=,stat='], capture_output=True, text=True, timeout=2)
    if probe.returncode or len(probe.stdout)>1<<20:
        raise Refused('Local process-group observation unavailable')
    rows=[]; observed=False
    for line in probe.stdout.splitlines():
        if not line.strip():continue  # Empty ps header with explicit '=' columns.
        parts=line.split()
        if (len(parts)!=5 or not all(re.fullmatch(r'[0-9]+', x) for x in parts[:3])
                or not re.fullmatch(r'-?[0-9]+', parts[3])):
            raise Refused('Local process-group observation malformed')
        observed=True
        if int(parts[2])==group:
            rows.append(dict(pid=int(parts[0]),ppid=int(parts[1]),pgid=int(parts[2]),uid=int(parts[3]),status=parts[4]))
    if not observed:raise Refused('Local process-group enumeration is empty/unknown')
    return rows


class _Sigval(ctypes.Union):
    _fields_ = [('integer',ctypes.c_int),('pointer',ctypes.c_void_p)]


class _Siginfo(ctypes.Structure):
    # Public Darwin sys/signal.h siginfo_t, arm64/x86_64 LP64. No proc/argv read.
    _fields_ = [('signo',ctypes.c_int),('error',ctypes.c_int),('code',ctypes.c_int),
                ('pid',ctypes.c_int),('uid',ctypes.c_uint32),('status',ctypes.c_int),
                ('address',ctypes.c_void_p),('value',_Sigval),('band',ctypes.c_long),
                ('reserved',ctypes.c_ulong*7)]


class LocalWaitRefused(Refused):
    def __init__(self, reason, observation):
        self.observation=observation
        super().__init__(reason+': '+json.dumps(observation,sort_keys=True,separators=(',',':')))


@dataclass(frozen=True)
class _LocalChildIdentity:
    handle: object
    pid: int
    parent: int
    uid: int
    real_uid: int
    group: int
    start: str


@dataclass
class _FabricChildIdentity:
    handle: object
    pid: int
    parent: int
    uid: int
    real_uid: int
    group: int
    start: str
    signals_closed: bool = False
    reap_started: bool = False
    reaped: bool = False


def local_bind_owned_child(child, birth):
    # Called on the actual Popen handle while its launch pipe still withholds
    # the payload. Capture credentials as well as start/parent from live libproc.
    row=native_process_info(child.pid)
    if (child.returncode is not None or row.pid!=child.pid or row.ppid!=os.getpid()
            or row.uid!=os.getuid() or row.ruid!=os.getuid() or os.getuid()<=0
            or row.pgid!=child.pid or _process_start(row)!=birth):
        raise Refused('Live owned child UID/start/parent/group binding differs before release')
    child._sirsi_local_identity=_LocalChildIdentity(child,child.pid,row.ppid,row.uid,row.ruid,row.pgid,birth)


def fabric_bind_child(child):
    """Bind the direct start-new-session child without borrowing local authority."""
    if child.returncode is not None or type(child.pid) is not int or child.pid <= 1:
        raise Refused('Fabric child is not an unreaped direct Popen child')
    if sys.platform == 'darwin':
        row = native_process_info(child.pid, include_zombies=True)
        if (row.pid != child.pid or row.ppid != os.getpid() or row.uid != os.getuid()
                or row.ruid != os.getuid() or row.pgid != child.pid):
            raise Refused('Fabric child parent/UID/group binding differs')
        identity = _FabricChildIdentity(child, child.pid, row.ppid, row.uid,
                                        row.ruid, row.pgid, _process_start(row))
    else:
        try:
            group = os.getpgid(child.pid)
        except OSError as error:
            raise Refused('Fabric child process group unavailable') from error
        if group != child.pid:
            raise Refused('Fabric child is not the new-session group leader')
        uid = os.getuid()
        identity = _FabricChildIdentity(child, child.pid, os.getpid(), uid, uid, group, '')
    child._sirsi_fabric_identity = identity
    return identity


def fabric_owned_identity(child):
    owned = getattr(child, '_sirsi_fabric_identity', None)
    if (not isinstance(owned, _FabricChildIdentity) or owned.handle is not child
            or owned.pid != child.pid or owned.parent != os.getpid()
            or owned.group != child.pid or child.returncode is not None
            or owned.signals_closed or owned.reap_started or owned.reaped):
        raise Refused('Exact unreaped fabric child/group custody unavailable')
    return owned


def local_owned_identity(child):
    owned=getattr(child,'_sirsi_local_identity',None)
    if (not isinstance(owned,_LocalChildIdentity) or owned.handle is not child
            or owned.pid!=child.pid or owned.parent!=os.getpid() or not owned.start
            or owned.uid!=os.getuid() or owned.real_uid!=os.getuid() or owned.uid<=0
            or owned.group!=child.pid or child.returncode is not None):
        raise Refused('Exact live-bound unreaped Popen custody unavailable; no terminal authority inferred')
    return owned


def _nonreaping_child_terminal(child, owned, wait=None):
    """Observe a bound direct child with WNOWAIT; never consume its PID anchor."""
    if (owned.handle is not child or owned.pid != child.pid or child.returncode is not None
            or type(child.pid) is not int or child.pid <= 1):
        raise LocalWaitRefused('Direct-child wait custody unavailable',
                               dict(expected_pid=getattr(owned, 'pid', None), pid=getattr(child, 'pid', None)))
    if sys.platform == 'darwin':
        if (ctypes.sizeof(ctypes.c_void_p) != 8 or ctypes.sizeof(_Siginfo) != 104
                or _Siginfo.pid.offset != 12 or _Siginfo.status.offset != 20):
            raise Refused('Owned child wait ABI unavailable')
        if wait is None:
            library = ctypes.CDLL('/usr/lib/libSystem.B.dylib', use_errno=True)
            wait = library.waitid
            wait.argtypes = [ctypes.c_int, ctypes.c_uint32, ctypes.POINTER(_Siginfo), ctypes.c_int]
            wait.restype = ctypes.c_int
        info = _Siginfo()
        # P_PID=1; WNOHANG=1, WEXITED=4, WNOWAIT=0x20. Never consumes the child.
        result = wait(1, child.pid, ctypes.byref(info), 1 | 4 | 0x20)
        observation = dict(api='libSystem.waitid', result=result,
                           errno=ctypes.get_errno() if result else 0,
                           expected_pid=owned.pid, expected_uid=owned.uid,
                           expected_signal=int(signal.SIGCHLD), pid=info.pid, uid=info.uid,
                           signo=info.signo, error=info.error, code=info.code, status=info.status,
                           abi_bytes=ctypes.sizeof(info), pid_offset=_Siginfo.pid.offset,
                           status_offset=_Siginfo.status.offset)
        if result != 0:
            raise LocalWaitRefused('Owned child wait observation failed; no exit or absence inferred', observation)
        if info.pid == 0:
            if any((info.signo, info.error, info.code, info.uid, info.status)):
                raise LocalWaitRefused('Malformed empty owned child wait observation', observation)
            return None
        # XNU's waitid path may leave si_uid zero; that is not a credential.
        # Accept it only because the exact bound unreaped Popen is also required.
        if info.pid != owned.pid or info.uid not in (0, owned.uid) or info.signo != signal.SIGCHLD or info.error:
            raise LocalWaitRefused('Owned child wait PID/UID/signal differs', observation)
        code, status = info.code, info.status
    else:
        wait = wait or getattr(os, 'waitid', None)
        flags = (getattr(os, 'WEXITED', 0) | getattr(os, 'WNOHANG', 0) |
                 getattr(os, 'WNOWAIT', 0))
        if wait is None or not all((getattr(os, 'P_PID', 0), getattr(os, 'WEXITED', 0),
                                    getattr(os, 'WNOHANG', 0), getattr(os, 'WNOWAIT', 0))):
            raise Refused('Non-reaping child wait API unavailable')
        try:
            info = wait(os.P_PID, child.pid, flags)
        except (ChildProcessError, OSError) as error:
            raise LocalWaitRefused('Owned child wait observation failed; no exit or absence inferred',
                                   dict(api='os.waitid', pid=child.pid, error=str(error))) from error
        if info is None:
            return None
        pid = getattr(info, 'si_pid', None)
        uid = getattr(info, 'si_uid', None)
        signo = getattr(info, 'si_signo', None)
        code = getattr(info, 'si_code', None)
        status = getattr(info, 'si_status', None)
        observation = dict(api='os.waitid', pid=pid, uid=uid, signo=signo, code=code,
                           status=status, expected_pid=owned.pid, expected_uid=owned.uid)
        if pid != owned.pid or uid != owned.uid or signo != signal.SIGCHLD:
            raise LocalWaitRefused('Owned child wait PID/UID/signal differs', observation)
    if code == 1 and 0 <= status <= 255:  # CLD_EXITED
        return status
    if code in (2, 3) and 0 < status < signal.NSIG:  # CLD_KILLED/DUMPED
        return -status
    raise LocalWaitRefused('Unknown owned child terminal status', observation)


def local_child_terminal(child, wait=None):
    """Non-reaping kernel receipt for our exact local child; ECHILD is not absence.

    Python's Darwin os module omits waitid, but libSystem exposes the public C
    interface. Constants/layout below are from SDK sys/wait.h and sys/signal.h.
    Live libproc credentials/start and the Popen handle are bound before release;
    WNOWAIT keeps this exact exited child waitable, preventing PID reuse before
    the controller's sole later wait/reap. No unavailable libproc read implies exit.
    """
    if (sys.platform != 'darwin' or type(child.pid) is not int or child.pid <= 1
            or ctypes.sizeof(ctypes.c_void_p) != 8 or ctypes.sizeof(_Siginfo) != 104
            or _Siginfo.pid.offset != 12 or _Siginfo.status.offset != 20):
        raise Refused('Owned child wait ABI unavailable')
    owned = local_owned_identity(child)
    return _nonreaping_child_terminal(child, owned, wait)


def fabric_child_terminal(child, wait=None):
    """Non-reaping status for the exact fabric Popen/group binding."""
    owned = fabric_owned_identity(child)
    return _nonreaping_child_terminal(child, owned, wait)


def fabric_wait_terminal(child, timeout, observe=None, monotonic=None, sleep=None):
    observe = observe or fabric_child_terminal
    monotonic = monotonic or time.monotonic
    sleep = sleep or time.sleep
    deadline = monotonic() + timeout
    while True:
        status = observe(child)
        if status is not None:
            return status
        remaining = deadline - monotonic()
        if remaining <= 0:
            raise subprocess.TimeoutExpired('fabric child', timeout)
        sleep(min(0.02, remaining))


def local_anchor_matches(child, birth):
    owned=local_owned_identity(child)
    if not birth or birth!=owned.start:return False
    try:
        return process_identity(child.pid)==(os.getpid(),birth)
    except Refused:
        # libproc may omit an exited process. Only a positive non-reaping
        # kernel receipt for our already-bound direct child replaces that read.
        return local_child_terminal(child) is not None


def local_wait_terminal(child, timeout):
    deadline=time.monotonic()+timeout
    while time.monotonic()<deadline:
        tracker=getattr(child,'_sirsi_descendants',None)
        if isinstance(tracker,DescendantTracker):tracker.observe()
        status=local_child_terminal(child)
        if status is not None:return status
        time.sleep(0.02)
    raise subprocess.TimeoutExpired('owned local child',timeout)


def local_stop_owned(child, birth):
    for sig in (None,signal.SIGTERM,signal.SIGKILL):
        rows=local_group_snapshot(child.pid)
        anchor=next((x for x in rows if x['pid']==child.pid),None)
        if anchor is None or not local_anchor_matches(child,birth):
            raise Refused('Local child identity anchor absent/changed; no signal sent')
        if any(x['uid']!=os.getuid() for x in rows):
            raise Refused('Foreign UID in local group; no signal sent')
        if not any(not x['status'].startswith('Z') for x in rows):
            child.wait(timeout=1)  # Reap only after every member is non-running.
            if local_group_snapshot(child.pid):
                raise Refused('Local group absence unconfirmed after reap')
            return
        if sig is not None:
            # Revalidate immediately before each signal; never a reaped PID.
            if not local_anchor_matches(child,birth):
                raise Refused('Local child start changed before signal')
            os.killpg(child.pid,sig)
        end=time.monotonic()+0.5
        while time.monotonic()<end:
            rows=local_group_snapshot(child.pid)
            if not any(not x['status'].startswith('Z') for x in rows):
                break
            time.sleep(0.02)
        # The final SIGKILL wait has no next outer iteration: complete through
        # the same anchored quiescence/reap/absence path before falling through.
        rows=local_group_snapshot(child.pid)
        anchor=next((x for x in rows if x['pid']==child.pid),None)
        if anchor is None or not local_anchor_matches(child,birth):
            raise Refused('Local child identity changed after signal wait; no further signal')
        if any(x['uid']!=os.getuid() for x in rows):
            raise Refused('Foreign UID after local signal wait')
        if not any(not x['status'].startswith('Z') for x in rows):
            child.wait(timeout=1)
            if local_group_snapshot(child.pid):raise Refused('Local group absence unconfirmed after reap')
            return
    raise Refused('Owned local group quiescence unconfirmed; debt retained')


def retain_local_debt(root, folder, child, birth):
    path=root/'.local-cpu.debt.json'
    fd=os.open(path,os.O_WRONLY|os.O_CREAT|os.O_EXCL|os.O_NOFOLLOW,0o600)
    with os.fdopen(fd,'w') as out:
        json.dump(dict(schema=LOCAL_RECEIPT_SCHEMA,execution=folder.name,uid=os.getuid(),pid=child.pid,start=birth),out)
        out.flush();os.fsync(out.fileno())
    directory=os.open(root,os.O_RDONLY|os.O_DIRECTORY|os.O_NOFOLLOW)
    try:os.fsync(directory)
    finally:os.close(directory)


def release_local_child(fd):
    if os.write(fd,b'1')!=1:raise Refused('Owned local launch handshake was not delivered')


def release_fabric_child(fd):
    if os.write(fd,b'1')!=1:raise Refused('Owned fabric launch handshake was not delivered')


_FABRIC_GATE_ENV = 'SIRSI_MAAT_FABRIC_GATE_ENV'
# Inline code avoids re-opening this mutable script. The Python executable and
# its standard library remain external trust dependencies, not pinned identity.
_FABRIC_GATE_PROGRAM = '''\
import os, select, stat, sys
fd = int(sys.argv[1])
if len(sys.argv) < 3 or not stat.S_ISFIFO(os.fstat(fd).st_mode):
    sys.exit(78)
ready, _, _ = select.select([fd], [], [], 5)
token = os.read(fd, 1) if ready else b''
os.close(fd)
if token != b'1':
    sys.exit(78)
import json
saved = json.loads(os.environ.pop('SIRSI_MAAT_FABRIC_GATE_ENV'))
os.environ.update(saved['loader'])
if saved['prior'] is not None:
    os.environ['SIRSI_MAAT_FABRIC_GATE_ENV'] = saved['prior']
try:
    os.execvpe(sys.argv[2], sys.argv[2:], os.environ.copy())
except OSError as error:
    print("Ma'at fabric payload exec failed: " + str(error), file=sys.stderr)
    sys.exit(78)
sys.exit(78)
'''


def fabric_gate_environment(env):
    # The dynamic loader acts before Python can honor -I. Restore these only
    # after release so the eventual payload receives its original environment.
    result = env.copy()
    loader = {key: result.pop(key) for key in list(result)
              if key.startswith(('DYLD_', 'LD_'))}
    prior = result.pop(_FABRIC_GATE_ENV, None)
    result[_FABRIC_GATE_ENV] = json.dumps(dict(loader=loader, prior=prior))
    return result


def fabric_payload_environment(env, fresh_executor):
    result = env.copy()
    if fresh_executor:
        for key in ('CLAUDE_CODE_SESSION_ID', 'CODEX_SESSION_ID', 'CODEX_THREAD_ID'):
            result.pop(key, None)
    return result


def wait_unreleased_fabric_child(child):
    # Popen.wait() can synthesize status 0 on ECHILD. Under the helper's
    # interpreter trust assumption, accept only its explicit refusal status.
    if type(child.pid) is not int or child.pid <= 1 or child.returncode is not None:
        raise Refused('Unreleased fabric helper wait custody unavailable')
    status = child.wait(timeout=6)
    if status != 78 or child.returncode != 78:
        raise Refused('Unreleased fabric helper exit receipt is ambiguous')


def owned_local_child(fd,command):
    # Same foreground child, no daemon/helper service or independent authority.
    import select
    require_local_user()
    if not command or not stat.S_ISFIFO(os.fstat(fd).st_mode):return 78
    ready,_,_=select.select([fd],[],[],5)
    token=os.read(fd,1) if ready else b''
    os.close(fd)
    if token!=b'1':return 78
    os.execvpe(command[0],command,os.environ.copy())
    return 78


def read_local_record(path, max_links=1):
    fd=os.open(path,os.O_RDONLY|os.O_NOFOLLOW|os.O_NONBLOCK)
    with os.fdopen(fd,'rb') as value:
        st=os.fstat(value.fileno())
        if not stat.S_ISREG(st.st_mode) or st.st_uid!=os.getuid() or stat.S_IMODE(st.st_mode)!=0o600 or not 1<=st.st_nlink<=max_links or st.st_size>4096:
            raise Refused('Local record metadata unavailable')
        raw=value.read(4097)
    if len(raw)>4096:raise Refused('Local record exceeded bound')
    def exact(pairs):
        result={}
        for key,item in pairs:
            if key in result:raise Refused('Duplicate local record field')
            result[key]=item
        return result
    record=json.loads(raw,object_pairs_hook=exact)
    if not isinstance(record,dict):raise Refused('Local record must be an object')
    return record,st,hashlib.sha256(raw).hexdigest()


def sync_local_directory(path):
    fd=os.open(path,os.O_RDONLY|os.O_DIRECTORY|os.O_NOFOLLOW)
    try:os.fsync(fd)
    finally:os.close(fd)


def publish_local_resolution(folder, resolution, write=None):
    marker=folder/'cleanup-reconciled.json'
    if not os.path.lexists(marker):
        local_transition(folder,resolution,write=write,phase='cleanup-reconciled')
    got,info,_=read_local_record(marker,max_links=2)
    if got!=resolution:raise Refused('Retained local resolution conflicts with this exact outcome')
    # Resume the exact publication prefix link->stage removal after a crash.
    # Only an identity-matching private stage linked to this marker is removed.
    if info.st_nlink==2:
        names=list(folder.iterdir())
        if len(names)>128:raise Refused('Local resolution staging inventory exceeded bound')
        matches=[]
        for path in names:
            if re.fullmatch(r'\.cleanup-reconciled-[0-9a-f]{32}',path.name):
                stage=path.lstat()
                if (stage.st_dev,stage.st_ino)==(info.st_dev,info.st_ino):matches.append(path)
        if len(matches)!=1:raise Refused('Unknown link to retained local resolution')
        stage=matches[0]
        if (stage.lstat().st_dev,stage.lstat().st_ino)!=(info.st_dev,info.st_ino):raise Refused('Resolution stage changed')
        stage.unlink()
    got,_,_=read_local_record(marker)
    if got!=resolution:raise Refused('Local resolution readback differs')
    sync_local_directory(folder)


def reconcile_local_debt(execution, step=None, resolution_write=None):
    require_local_user()
    if not re.fullmatch('[0-9a-f]{32}',execution):raise Refused('Exact local execution identity required')
    step=step or (lambda _name:None)  # Per-call inert fault seam; CLI has no bypass.
    root=Path.home()/'.sirsi/evidence/maat-runs'
    lock=os.open(root/'.local-cpu.lock',os.O_RDWR|os.O_NOFOLLOW|os.O_NONBLOCK)
    try:
        import fcntl
        lock_info=os.fstat(lock)
        if not stat.S_ISREG(lock_info.st_mode) or lock_info.st_uid!=os.getuid() or stat.S_IMODE(lock_info.st_mode)!=0o600 or lock_info.st_nlink!=1:raise Refused('Local lock custody differs')
        fcntl.flock(lock,fcntl.LOCK_EX|fcntl.LOCK_NB)
        fence=os.read(lock,128)
        marker=root/execution/'cleanup-reconciled.json'
        if fence!=(execution+'\n').encode() and not (fence==b'' and os.path.lexists(marker)):
            raise Refused('Local execution fence identity differs')
        path=root/'.local-cpu.debt.json'
        archive=root/('.local-cpu.resolved-'+execution+'.json')
        active=os.path.lexists(path)
        if active:
            source=path
        elif os.path.lexists(archive):
            source=archive
        else:
            # This fallback is protocol evidence, not "file absent => never ran".
            # The release byte is written only after running.json is committed.
            source=root/execution/'running.json'
            if not os.path.lexists(source):source=root/execution/'intent.json'
        debt,st,source_hash=read_local_record(source,max_links=2 if active else 1)
        if st.st_nlink==2:
            named=archive.lstat()
            if (named.st_dev,named.st_ino)!=(st.st_dev,st.st_ino):raise Refused('Unrecognized link to local debt')
        fallback=debt.get('spawn_protocol')=='pipe-after-durable-running-v1'
        if fallback:
            if debt.get('scope')!='local' or debt.get('uid')!=os.getuid() or debt.get('execution')!=execution:raise Refused('Local phase identity differs')
            if debt.get('status')=='admitted':
                outcome='payload_not_released_by_protocol'
            elif debt.get('status')=='running' and type(debt.get('pid')) is int:
                if local_group_snapshot(debt['pid']):raise Refused('Original group remains; no signal or replay')
                outcome='released_group_now_absent'
            else:raise Refused('Local phase cannot resolve this fence')
        else:
            if debt.get('schema')!=LOCAL_RECEIPT_SCHEMA or debt.get('uid')!=os.getuid() or debt.get('execution')!=execution or type(debt.get('pid')) is not int:raise Refused('Local debt identity differs')
            if local_group_snapshot(debt['pid']):raise Refused('Original group is not proven absent; no signal or replay')
            outcome='released_group_now_absent'
        resolution=dict(schema=LOCAL_RECEIPT_SCHEMA,execution=execution,uid=os.getuid(),source_sha256=source_hash,resolution=outcome)
        publish_local_resolution(root/execution,resolution,write=resolution_write)
        step('marker_committed')
        if active:
            if (path.lstat().st_dev,path.lstat().st_ino)!=(st.st_dev,st.st_ino):raise Refused('Local debt changed before resolution')
            step('before_archive')
            if os.path.lexists(archive):
                archived=archive.lstat()
                if (archived.st_dev,archived.st_ino)!=(st.st_dev,st.st_ino):raise Refused('Local debt archive conflicts')
            else:os.link(path,archive,follow_symlinks=False)
            sync_local_directory(root)
            step('archive_linked')
            step('before_debt_unlink')
            if (path.lstat().st_dev,path.lstat().st_ino)!=(st.st_dev,st.st_ino):raise Refused('Local debt replaced before archive completion')
            path.unlink();sync_local_directory(root)
            step('debt_unlinked')
        step('before_fence_clear')
        os.ftruncate(lock,0)
        step('fence_cleared')
        os.fsync(lock);sync_local_directory(root)
    finally:os.close(lock)


def supervise_local(command, timeout, record, folder, persist, agent=None):
    """Existing foreground lifecycle with an explicit per-user local CPU lock.

    No reservation ledger, Ra thread, pod grant, lease cache or transport fallback.
    This is cooperative CPU work, not permission for a model or fleet operation.
    """
    import fcntl

    parent_fd = lock_fd = None
    child = None
    birth = None
    tracker = None
    end_escaped = False
    fence_written = False
    gate_read = gate_write = None
    code = 78
    try:
        require_local_user()
        require_job_safe_command(command)
        parent_fd = os.open(folder.parent, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
        parent = os.fstat(parent_fd)
        if parent.st_uid != os.getuid() or parent.st_mode & 0o022:
            raise Refused('Local execution evidence parent must be owned and not writable by another user/group')
        lock_fd = os.open('.local-cpu.lock', os.O_RDWR | os.O_CREAT | os.O_NOFOLLOW | os.O_NONBLOCK, 0o600, dir_fd=parent_fd)
        lock = os.fstat(lock_fd)
        if (not stat.S_ISREG(lock.st_mode) or lock.st_uid != os.getuid()
                or stat.S_IMODE(lock.st_mode) != 0o600 or lock.st_nlink != 1):
            raise Refused('Local CPU lock metadata is not private, regular and singly linked')
        try:
            fcntl.flock(lock_fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            raise Refused('Another same-user local CPU job is active; no fabric booking was requested')
        if os.path.lexists(folder.parent/'.local-cpu.debt.json'):
            raise Refused('Local cleanup debt retained; reconcile the exact execution with --reconcile-local, never replay the job')
        if os.fstat(lock_fd).st_size:
            raise Refused('A retained local execution fence requires exact reconciliation; no absence-only reset')
        named = os.stat('.local-cpu.lock', dir_fd=parent_fd, follow_symlinks=False)
        current_parent = os.stat(folder.parent, follow_symlinks=False)
        if ((named.st_dev, named.st_ino) != (lock.st_dev, lock.st_ino)
                or (current_parent.st_dev, current_parent.st_ino) != (parent.st_dev, parent.st_ino)):
            raise Refused('Local CPU lock or evidence root changed before admission')
        os.fsync(parent_fd)
        notice, enforce = quiet_window_notice(agent)  # after every refusal check: no probe for a run already refused
        if notice:
            print(notice, file=sys.stderr)
            record['quiet_window_notice'] = notice
            if enforce:
                raise Refused(notice)
        record.update(scope='local', authority='local-user-process-lock', uid=os.getuid(),
                      resource='local-user-cpu', cpu_cores=1, borrowed=False,
                      local_lock=dict(device=lock.st_dev, inode=lock.st_ino),
                      supervisor_pid=os.getpid(), execution_timeout_sec=timeout,
                      status='admitted', fabric_delivery='not_requested')
        record.update(execution=folder.name,spawn_protocol='pipe-after-durable-running-v1')
        persist()  # Typed, durable recovery witness BEFORE any durable refusal fence.
        fence_written = True
        os.write(lock_fd,(folder.name+'\n').encode())
        os.fsync(lock_fd)  # Pre-spawn durable refusal fence, even if later debt write fails.
        env = os.environ.copy()
        # Never borrow a parent's native/fabric admission as this job's authority.
        env.pop('SIRSI_MAAT_EXECUTION_RECEIPT', None)
        env.pop('SIRSI_MAAT_LOCAL_EXECUTION_RECEIPT', None)
        if tier1_candidate(command):
            _, birth = process_identity(os.getpid())
            now = dt.datetime.now(dt.timezone.utc)
            fact = dict(schema=LOCAL_RECEIPT_SCHEMA, scope='local', uid=os.getuid(),
                        supervisor_pid=os.getpid(), supervisor_start=birth,
                        argv_sha256=record['argv_sha256'],
                        started_at=now.isoformat(), deadline=(now+dt.timedelta(seconds=timeout)).isoformat(),
                        cpu_cores=1)
            receipt = folder/'local-execution.json'
            fd = os.open(receipt, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600)
            with os.fdopen(fd, 'w') as output:
                json.dump(fact, output); output.flush(); os.fsync(output.fileno())
            directory = os.open(folder, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
            try:
                os.fsync(directory)
            finally:
                os.close(directory)
            env['SIRSI_MAAT_LOCAL_EXECUTION_RECEIPT'] = str(receipt)
        for key in ('GOMAXPROCS', 'OMP_NUM_THREADS', 'OPENBLAS_NUM_THREADS',
                    'VECLIB_MAXIMUM_THREADS', 'NUMEXPR_NUM_THREADS', 'BLIS_NUM_THREADS'):
            env[key] = '1'
        # The child retains this same kernel lock if the supervisor crashes.
        # A cooperative child/descendant exiting releases it; no timer unlock.
        gate_read,gate_write=os.pipe()
        launcher=[sys.executable,str(Path(__file__).resolve()),'--owned-local-child',str(gate_read),*command]
        child = subprocess.Popen(launcher, start_new_session=True, env=env, pass_fds=(lock_fd,gate_read))
        os.close(gate_read);gate_read=None
        parent,birth=process_identity(child.pid)
        if parent!=os.getpid():raise Refused('Local child parent differs')
        local_bind_owned_child(child,birth)
        owned=local_owned_identity(child)
        record.update(pid=child.pid, child_start=birth, child_uid=owned.uid,
                      child_real_uid=owned.real_uid, child_group=owned.group,status='running')
        persist()
        release_local_child(gate_write)
        os.close(gate_write);gate_write=None
        tracker = child._sirsi_descendants = DescendantTracker(child)
        code = local_wait_terminal(child,timeout)
        record['child_exit_code'] = code
        record['status'] = 'success' if code == 0 else 'child_failed'
    except subprocess.TimeoutExpired:
        end_escaped = 'child_exit_code' not in record
        record.update(status='refused_or_stopped', reason='Local execution timeout; no remote lease or delivery was inferred')
        code = 78
    except (Exception, KeyboardInterrupt) as error:
        end_escaped = isinstance(error,(InterruptedError,KeyboardInterrupt)) and 'child_exit_code' not in record
        record.update(status='refused_or_stopped', reason=str(error))
        if isinstance(error,LocalWaitRefused):record['local_wait_observation']=error.observation
        code = 78
    finally:
        if child is not None:
            if end_escaped and tracker:
                snapshot_before_stop(tracker)  # while the parent chain is still alive
            try:
                local_stop_owned(child,birth)
            except Exception as error:
                record['cleanup_debt'] = 'Local child group cleanup unconfirmed: ' + str(error)
                if isinstance(error,LocalWaitRefused):record['cleanup_wait_observation']=error.observation
                try:
                    retain_local_debt(folder.parent,folder,child,birth)
                except Exception as debt_error:
                    record['cleanup_debt'] += '; durable fence unconfirmed: '+str(debt_error)
                code = 78
        if fence_written and not record.get('cleanup_debt'):
            try:
                os.ftruncate(lock_fd,0)
                os.fsync(lock_fd)  # Only an unspawned job or verified quiescent group frees admission.
            except OSError as error:
                record['cleanup_debt']='Local completion fence persistence unconfirmed: '+str(error)
                code=78
        if end_escaped and tracker:
            end_escaped_descendants(tracker,record)
        note_tracking_error(tracker,record)
        for fd in (gate_read, gate_write, lock_fd, parent_fd):
            if fd is not None:
                try:
                    os.close(fd)
                except OSError as error:
                    record['cleanup_debt'] = 'Local descriptor close unconfirmed: ' + str(error)
                    code = 78
        if record.get('cleanup_debt'):
            record['status'] = 'refused_or_stopped'
        record['exit_code'] = code
        persist()
    return code


def execution_regime(cpu_cores=None, requested=None):
    if requested not in (None, 'quiet', 'loaded', 'build'):
        raise Refused('Unknown execution regime')
    if cpu_cores and requested not in (None, 'build'):
        raise Refused('CPU build floor cannot authorize quiet or loaded model work')
    # Ordinary work is cooperative CPU work, not an implicit model slot or
    # quiet machine. Model/measurement launchers must declare their regime.
    return requested or 'build'


def execution_cores(cpu_cores=None, requested=None):
    regime = execution_regime(cpu_cores, requested)
    return (cpu_cores or 1) if regime == 'build' else None


def valid(row, resource, agent, work, cpu_cores=None, regime=None):
    if not isinstance(row, dict):
        return False
    if (row.get('status'), row.get('resource'), row.get('holder'), row.get('work')) != ('active', resource, agent, work):
        return False
    if regime is not None and row.get('regime') != regime:
        return False
    if row.get('share') != 'full':
        if (row.get('share') != 'floor' or type(cpu_cores) is not int or cpu_cores < 1 or
                row.get('regime') != 'build' or type(row.get('cores')) is not int or row['cores'] < cpu_cores):
            return False
    if not isinstance(row.get('id'), str) or not row['id'].strip():
        return False
    try:
        stamp = dt.datetime.fromisoformat(row['heartbeat_at'].replace('Z', '+00:00'))
        ttl = row['lease_ttl_sec']
        age = (dt.datetime.now(dt.timezone.utc) - stamp).total_seconds()
        return type(ttl) is int and 0 < ttl and 0 <= age < ttl
    except (KeyError, TypeError, ValueError):
        return False


CONTROL_DENIAL_RE = re.compile(r"(?i)\b(?:401|403|unauthori[sz]ed|forbidden|denied|revoked|released|expired|scope|mismatch)\b|\bcaller['’]s session does not own this lease\b")
# The spool client's own timeout/cancel/unusable-response text (internal/routerstore/spool.go
# RoundTrip). Matched against the WHOLE stderr, ANSI-stripped: the one line, nothing else.
SPOOL_UNCERTAIN_RE = re.compile(
    r'\s*(?:𓁵\s+)?(?:routerstore: remote \w+: Post "[^"\n]*": )?spool: \w+ id [\w-]+'
    r'(?: not picked up \([^\n]*\); nothing was sent — is `sirsi router relay serve` running\?'
    r'|: OUTCOME UNKNOWN — (?:a relay consumed the request but no response arrived'
    r'|response file unusable) \([^\n]*\); re-query before retrying a mutation)\s*')


def registration_transport_cause(error):
    """Retain closed diagnostic classes, never arbitrary credential-bearing stderr."""
    detail = str(error)
    causes = []
    for status in ('502', '503', '504'):
        if re.search(r'\bHTTP ' + status + r'\b', detail):
            causes.append('http_' + status)
    for marker, cause in (
            ('TLS handshake timeout', 'tls_handshake_timeout'),
            ('OUTCOME UNKNOWN', 'relay_outcome_unknown'),
            ('prune lost lifecycle fence', 'prune_lifecycle_fence'),
            ('timed out', 'control_timeout')):
        if marker in detail:
            causes.append(cause)
    return ','.join(causes) or 'transient_transport'


class Native:
    def __init__(self, *, protected_cli=False):
        self.cli = ('/usr/local/libexec/sirsi-pantheon/sirsi' if protected_cli
                    else str(Path.home() / '.local/bin/sirsi'))
        self.executor_thread = None
        self.executor_identity = None
        self.cpu_cores = None
        self.owned_admission = None
        self.deadline = None
        self.executor_controls = False
        self.release_scope = None
        self.release_exit_unverified = None

    def register_executor(self, agent):
        if not re.fullmatch(r'[A-Za-z0-9_.-]{1,128}', agent or ''):
            raise Refused('A concrete fabric agent is required')
        identity = 'thr-'+uuid.uuid4().hex
        # A job is not its launching IDE conversation. CLI register/close
        # publish/remove provider-session markers, so inherited provider IDs
        # must never reach these control subprocesses or this executor's payload.
        self.executor_controls = True
        try:
            row = self.call('thread', 'register', '--agent', agent, '--surface', 'worker', '--thread', identity,
                            '--anchor-pid', str(os.getpid()), '--repo', os.getcwd(),
                            '--json', timeout=30)
        except TransientTransport as initial:
            # Retain the requested identity and resolve that exact registration;
            # never create another executor to discover an uncertain outcome.
            self.executor_thread = identity
            try:
                row = self.registration_observation(identity, pending_registration=True)
            except Refused as observed:
                raise Refused('Initial registration outcome uncertain (' +
                              registration_transport_cause(initial) +
                              '); exact-ID observation failed: ' + str(observed)) from initial
        if (not isinstance(row, dict) or row.get('agent_id') != agent or
                row.get('pid') != os.getpid() or row.get('status') != 'active' or
                row.get('thread_id') != identity):
            observed = {key: row.get(key) for key in ('agent_id','pid','status','thread_id','skipped')} if isinstance(row,dict) else type(row).__name__
            raise Refused('Executor registration did not bind this actual process: '+str(observed))
        self.executor_thread = row['thread_id']
        self.executor_identity = row
        return self.executor_thread

    def close_executor(self):
        if self.executor_thread:
            self.call('thread', 'close', '--thread', self.executor_thread, '--json', timeout=30, json_result=False)

    def call(self, *args, timeout=60, json_result=True):
        if self.deadline is not None:
            timeout = min(timeout, self.deadline - time.monotonic())
            if timeout <= 0:
                raise Refused('Proven admission deadline exceeded')
        control_env = None
        if self.executor_controls:
            control_env = os.environ.copy()
            for key in ('CLAUDE_CODE_SESSION_ID', 'CODEX_SESSION_ID', 'CODEX_THREAD_ID'):
                control_env.pop(key, None)
            control_env.pop('SIRSI_THREAD_ID', None)
            if self.executor_thread:
                control_env['SIRSI_THREAD_ID'] = self.executor_thread
        try:
            response = subprocess.run([self.cli, *args], check=True, capture_output=True,
                                      text=True, timeout=timeout, env=control_env)
        except subprocess.TimeoutExpired as error:
            if args[:2] in (('maat', 'heartbeat'), ('maat', 'status'), ('thread', 'heartbeat'), ('thread', 'register')):
                raise TransientTransport('Control transport timed out') from error
            raise
        except subprocess.CalledProcessError as error:
            stderr = error.stderr or ''
            detail = stderr[-1600:]
            # Denial takes precedence over transport text; unknown errors refuse.
            # No control call may lose a denial because a longer diagnostic
            # truncated it out of the displayed tail.
            denied = CONTROL_DENIAL_RE.search(stderr)
            # Only the exact never-sent read for our own admitted reservation
            # is eligible; this does not extend the previously proven lease.
            rendered = re.sub(r'\x1b\[[0-?]*[ -/]*[@-~]', '', stderr)
            sentinel = "routerstore: router service unavailable (retry): relay: Ma'at read unavailable; service not reached and read not queued"
            exact_error = re.fullmatch(r'\s*(?:𓁵\s+)?' + re.escape(sentinel) + r'\s*', rendered)
            unsent_read = (not denied and self.deadline is not None and self.owned_admission and
                           isinstance(self.release_scope, dict) and self.release_scope.get('id') == self.owned_admission and
                           args == ('maat', 'status', '--id', self.owned_admission, '--json') and
                           exact_error is not None)
            if unsent_read:
                raise TransientTransport('Control transport unavailable: exact read not queued') from error
            transient = re.search(r'(?i)(\bHTTP (502|503|504)\b|TLS handshake timeout|relay[^\n]*OUTCOME UNKNOWN)', detail) or SPOOL_UNCERTAIN_RE.fullmatch(rendered)
            # RegisterThread saves its own row before opportunistic terminal
            # pruning. A lost prune CAS can therefore report failure AFTER our
            # exact registration committed. Resolve only our generated row;
            # never repeat registration or relax the lifecycle fence.
            partial_registration = (args[:2] == ('thread', 'register') and
                                    re.search(r'thread "[A-Za-z0-9_-]+" prune lost lifecycle fence', detail))
            if not denied and (transient or partial_registration):
                raise TransientTransport('Control transport uncertain: '+detail) from error
            raise Refused('Control call '+str(args[:2])+' failed: '+detail) from error
        return (json.loads(response.stdout) if response.stdout.strip() else None) if json_result else response.stdout

    def registration_observation(self, thread, *, pending_registration=False):
        """Bound registration transport retries; no compute permission is created."""
        prior_deadline = self.deadline
        self.deadline = min(prior_deadline, time.monotonic() + 120) if prior_deadline is not None else time.monotonic() + 120
        backoff = 1
        try:
            while True:
                if time.monotonic() >= self.deadline:
                    raise TransientTransport('Registration observation recovery budget exhausted')
                try:
                    return self.call('thread', 'heartbeat', '--thread', thread, '--json', timeout=30)
                except Refused as error:
                    # Only a newly submitted, outcome-unknown registration can
                    # still arrive after its first exact-ID observation. Never
                    # retry Register, and never revive a terminal/mismatched row.
                    detail = re.sub(r'\x1b\[[0-9;]*m', '', str(error)).strip()
                    missing = ('thread "' + thread +
                               '" not registered: heartbeat registration unavailable')
                    pending = (pending_registration and
                               detail.startswith("Control call ('thread', 'heartbeat') failed:") and
                               detail.endswith(missing) and
                               not CONTROL_DENIAL_RE.search(detail))
                    if not isinstance(error, TransientTransport) and not pending:
                        raise
                    remaining = self.deadline - time.monotonic()
                    if remaining <= 0:
                        raise
                    time.sleep(min(backoff, remaining))
                    backoff = min(8, backoff * 2)
        finally:
            self.deadline = prior_deadline

    def registered(self, agent, thread):
        if not agent or not thread:
            raise Refused('Set your actual registered SIRSI_AGENT_ID and SIRSI_THREAD_ID')
        if self.executor_identity is not None:
            # A destination job already has its own canonical handshake.
            # Recheck the retained runtime before refreshing its heartbeat.
            self.verify_runtime(self.executor_identity, agent, thread)
        # The installed CLI already returns the exact canonical row from an
        # own-thread heartbeat, without a fleet-wide OS reaper pass. Closed or
        # suspended threads cannot be revived. Verify the returned owner and
        # actual kernel ancestry/start below; a heartbeat alone authorizes none.
        observed = self.registration_observation(thread)
        if not isinstance(observed, dict):
            raise Refused('Registration observation is malformed')
        rows = [observed]
        matches = [entry.get('thread', entry) for entry in rows if isinstance(entry, dict)]
        matches = [row for row in matches if isinstance(row, dict) and
                   row.get('thread_id') == thread and row.get('agent_id') == agent and
                   row.get('status') in ('active', 'idle')]
        if len(matches) != 1:
            raise Refused('Actual active lane/thread registration required; do not impersonate another session')
        self.verify_runtime(matches[0], agent, thread)
        self.executor_identity = matches[0]

    def verify_runtime(self, row, agent, thread):
        if (row.get('thread_id') != thread or row.get('agent_id') != agent or
                row.get('status') not in ('active','idle')):
            raise Refused('Runtime row does not belong to this active agent/thread')
        anchor = row.get('pid')
        if type(anchor) is not int or anchor <= 1:
            raise Refused('Registration lacks a concrete process anchor')
        cursor = os.getpid()
        ancestors = set()
        while cursor > 1 and cursor not in ancestors and len(ancestors) < 64:
            ancestors.add(cursor)
            parent, start = process_identity(cursor)
            if cursor == anchor:
                if start != row.get('start_time'):
                    raise Refused('Registered anchor start identity changed')
                return
            cursor = parent
        raise Refused('Registered anchor is not this launcher ancestry')

    def lookup(self, resource):
        if self.owned_admission:
            # Read-only exact-ID recovery: never replay an uncertain heartbeat
            # just to discover whether it succeeded. The exact-ID query includes
            # terminal rows and must return only the requested reservation.
            try:
                rows = self.call('maat', 'status', '--id', self.owned_admission, '--json')
            except json.JSONDecodeError as error:
                raise Refused('Reservation readback is malformed') from error
            if (not isinstance(rows, list) or len(rows) != 1 or
                    not isinstance(rows[0], dict) or rows[0].get('id') != self.owned_admission):
                raise Refused('Reservation readback is malformed')
            return rows[0]
        return self.call('maat', 'who-is-on', resource, '--json')

    def reserve(self, resource, agent, work):
        requested = execution_cores(self.cpu_cores, getattr(self, 'requested_regime', None))
        cores = ('--cores', str(requested)) if requested is not None else ()
        return self.call('maat', 'reserve', resource, '--holder', agent, '--work', work,
                         '--regime', execution_regime(self.cpu_cores, getattr(self, 'requested_regime', None)), *cores, '--lease-ttl', '240', '--exempt-pid',
                         str(os.getpid()), '--repro', str(Path(__file__).resolve()), '--json')

    def heartbeat(self, identity):
        if self.executor_identity is None:
            raise Refused('Verified executor identity required for renewal')
        self.verify_runtime(self.executor_identity, self.executor_identity['agent_id'],
                            self.executor_identity['thread_id'])
        return self.call('maat', 'heartbeat', identity, '--json')

    def heartbeat_executor(self):
        if self.executor_thread:
            self.verify_runtime(self.executor_identity, self.executor_identity['agent_id'],
                                self.executor_identity['thread_id'])
            self.call('thread', 'heartbeat', '--thread', self.executor_thread, '--json', timeout=30, json_result=False)

    def release_supports_exit_code(self):
        # An installed CLI older than `maat release --exit-code` rejects the
        # flag; ask its help once instead of failing the release.
        if getattr(self, '_release_exit_flag', None) is None:
            try:
                probe = subprocess.run([self.cli, 'maat', 'release', '--help'],
                                       capture_output=True, text=True, timeout=10)
                self._release_exit_flag = '--exit-code' in probe.stdout + probe.stderr
            except (OSError, subprocess.SubprocessError):
                self._release_exit_flag = False
        return self._release_exit_flag

    def release(self, identity, exit_code=None):
        # The guarded run's exit status rides on the release so a maat:
        # receipt can be verified (the ledger refuses one without it).
        args = ('maat', 'release', identity)
        if exit_code is not None and self.release_supports_exit_code():
            args += ('--exit-code', str(exit_code))
        args += ('--json',)
        self.release_exit_unverified = None
        try:
            return self.call(*args)
        except TransientTransport as uncertain:
            # The write may already have committed. Never blindly replay it or
            # release a reservation selected only by a lane/work name.
            if not self.release_scope or self.release_scope.get('id') != identity:
                raise
            prior_deadline = self.deadline
            self.deadline = time.monotonic() + 30
            try:
                for attempt in range(3):
                    try:
                        row = self.lookup(self.release_scope['resource'])
                        if any(row.get(k) != v for k, v in self.release_scope.items()):
                            raise Refused('Uncertain release readback changed exact reservation identity')
                        if row.get('status') in ('released', 'expired', 'invalidated', 'done'):
                            # The reservation is over: never mutate it again. A
                            # terminal row proves OUR exit code only if it is the
                            # row we released with exactly that code.
                            if '--exit-code' in args:
                                recorded = row.get('exit_code')
                                if row.get('status') != 'released':
                                    self.release_exit_unverified = 'readback row is ' + row['status'] + ', not our release'
                                elif type(recorded) is not int:
                                    self.release_exit_unverified = 'readback row exit_code missing (older CLI or not recorded)'
                                elif recorded != exit_code:
                                    self.release_exit_unverified = 'readback exit_code %d differs from sent %d' % (recorded, exit_code)
                            return row
                        if row.get('status') != 'active':
                            raise Refused('Uncertain release readback has unknown status')
                        # Exact readback proves this same owned grant remains
                        # active. A repeated release is now deliberate, not a
                        # replay used to discover an unknown write outcome.
                        return self.call(*args)
                    except TransientTransport:
                        if attempt == 2 or time.monotonic() + 2 >= self.deadline:
                            raise uncertain
                        time.sleep(1 << attempt)
                raise uncertain
            finally:
                self.deadline = prior_deadline


def lease_remaining(row):
    """Seconds a row's own stamp still proves: its TTL less the heartbeat's age."""
    stamp = dt.datetime.fromisoformat(row['heartbeat_at'].replace('Z', '+00:00'))
    return row['lease_ttl_sec'] - max(0, (dt.datetime.now(dt.timezone.utc) - stamp).total_seconds())


class ProvenLease:
    """Only a confirmed mutation can advance our monotonic validity bound."""
    FIELDS = ('id', 'resource', 'holder', 'work', 'exempt_pid', 'share', 'regime',
              'cores', 'mem_gb', 'mem_share')

    def __init__(self, row, started, resource, agent, work, cpu_cores, owned):
        self.scope = {key: row.get(key) for key in self.FIELDS}
        self.resource, self.agent, self.work = resource, agent, work
        self.cpu_cores = cpu_cores
        self.borrowed = not owned
        if owned and row.get('exempt_pid') != os.getpid():
            raise Refused('Own admission executor does not match this supervisor')
        self.confirm(row, started)

    def check(self, row):
        if (not valid(row, self.resource, self.agent, self.work, self.cpu_cores) or
                any(row.get(key) != value for key, value in self.scope.items())):
            raise Refused('Exact admission scope/executor lost or replaced')

    def confirm(self, row, started):
        self.check(row)
        stamp = dt.datetime.fromisoformat(row['heartbeat_at'].replace('Z', '+00:00'))
        # Anchor BEFORE the request, not at response receipt. Timestamp age also
        # discounts pre-existing/rounded heartbeats; readback never calls confirm.
        self.deadline = started + lease_remaining(row)
        if time.monotonic() >= self.deadline:
            raise Refused('Confirmed lease already exhausted')
        try:
            expiry = (stamp + dt.timedelta(seconds=row['lease_ttl_sec'])).isoformat()
        except OverflowError:
            expiry = None
        self.last_confirmation = dict(heartbeat_at=row['heartbeat_at'],
                                      lease_ttl_sec=row['lease_ttl_sec'],
                                      heartbeat_plus_ttl=expiry,
                                      authority=row.get('authority'), epoch=row.get('epoch'))
        self.renewal_outcome = 'confirmed'


def _signal_fabric_group(child, sig, observe=None, send_group=None, snapshot_group=None):
    custody = fabric_owned_identity(child)
    observe = observe or fabric_child_terminal
    observe(child)  # WNOWAIT proves the leader remains waitable.
    custody = fabric_owned_identity(child)
    try:
        (send_group or os.killpg)(custody.group, sig)
    except OSError as error:
        if error.errno not in (errno.EPERM, errno.ESRCH):
            raise
        # A failed group signal is never itself proof of quiescence. Reobserve
        # through WNOWAIT and the independent process-group observer; accept
        # only the exact retained leader zombie with no other group members.
        terminal = observe(child)
        members = _checked_fabric_group_snapshot(child, snapshot_group)
        if terminal is not None and members == {custody.pid: 'Z'}:
            return False
        raise
    return True


def _checked_fabric_group_snapshot(child, snapshot_group):
    custody = fabric_owned_identity(child)
    rows = (snapshot_group or local_group_snapshot)(custody.group)
    if not isinstance(rows, list):
        raise Refused('Fabric process-group observation malformed; cleanup remains debt')
    by_pid = {}
    for row in rows:
        if (not isinstance(row, dict) or type(row.get('pid')) is not int
                or row['pid'] <= 1 or row.get('pgid') != custody.group
                or not isinstance(row.get('status'), str) or not row['status']):
            raise Refused('Fabric process-group member malformed; cleanup remains debt')
        pid = row['pid']
        status = row['status'][0]
        if pid in by_pid or status not in 'IRSDTUWZ':
            raise Refused('Fabric process-group member duplicated or unknown; cleanup remains debt')
        by_pid[pid] = status
    if custody.pid not in by_pid:
        raise Refused('Unreaped fabric leader missing from group observation; cleanup remains debt')
    return by_pid


def stop(child, observe=None, send_group=None, reap=None, monotonic=None, sleep=None,
         snapshot_group=None):
    custody = getattr(child, '_sirsi_fabric_identity', None)
    observe = observe or fabric_child_terminal
    monotonic = monotonic or time.monotonic
    sleep = sleep or time.sleep
    try:
        custody = fabric_owned_identity(child)
        group_snapshot = lambda: _checked_fabric_group_snapshot(child, snapshot_group)
        # WNOWAIT retains the group-leader PID as the PGID reuse barrier while
        # the pre-reap group membership and each signal decision are checked.
        terminal = observe(child)
        members = group_snapshot()
        leader_status = members[custody.pid]
        # The leader can exit after WNOWAIT returned no status but before the
        # snapshot read its zombie state. Reobserve; never infer exit from Z.
        if terminal is None and leader_status == 'Z':
            terminal = observe(child)
        if terminal is not None and leader_status != 'Z':
            raise Refused('Terminal leader is not the retained group zombie; cleanup remains debt')

        confirmed = False
        # The only signal-free fast path is an exact singleton snapshot of the
        # unreaped terminal leader. In particular, EPERM/ESRCH and empty or
        # partial observations have already failed closed above.
        if terminal is not None and members == {custody.pid: 'Z'}:
            pass
        else:
            if terminal is None and leader_status == 'Z':
                raise Refused('Live wait status conflicts with zombie group member; cleanup remains debt')
            live = any(status != 'Z' for status in members.values())
            if not live:
                raise Refused('Signal-free reap requires the group to contain only its retained leader zombie')
            else:
                term_sent = _signal_fabric_group(
                    child, signal.SIGTERM, observe, send_group, snapshot_group)
                if term_sent:
                    term_deadline = monotonic() + 2
                    kill_sent = False
                    kill_deadline = None
                    singleton_seen = False
                    snapshot_error = None
                    while True:
                        terminal = observe(child)
                        try:
                            members = group_snapshot()
                        except (Refused, OSError, subprocess.TimeoutExpired) as error:
                            # Membership drift, denial and malformed reads are
                            # unknown, never absence. Keep the unreaped anchor
                            # and retry; a fresh WNOWAIT gates later KILL.
                            snapshot_error = error
                            members = None
                        if members is not None:
                            snapshot_error = None
                            leader_status = members[custody.pid]
                            if terminal is None and leader_status == 'Z':
                                terminal = observe(child)
                                if terminal is None:
                                    snapshot_error = Refused('Zombie leader has no terminal wait receipt')
                                    members = None
                            if members is not None and terminal is not None:
                                if leader_status != 'Z':
                                    raise Refused('Terminal leader absent from zombie state; cleanup remains debt')
                                if members == {custody.pid: 'Z'}:
                                    if singleton_seen:
                                        confirmed = True
                                        break
                                    # A fresh second observation protects the
                                    # final reap check from membership drift too.
                                    singleton_seen = True
                                    continue
                                if all(status == 'Z' for status in members.values()):
                                    raise Refused('Additional group zombies remain; cleanup remains debt')
                        singleton_seen = False
                        now = monotonic()
                        if not kill_sent and now >= term_deadline:
                            kill_sent = _signal_fabric_group(
                                child, signal.SIGKILL, observe, send_group, snapshot_group)
                            if not kill_sent:
                                # The independent EPERM/ESRCH predicate saw the
                                # exact singleton zombie; the final receipt below
                                # must still confirm that state before reaping.
                                break
                            kill_deadline = monotonic() + 2
                            # Reobserve immediately: the group may already have
                            # exited when SIGKILL returns. Do not spend a poll
                            # interval before checking the retained leader.
                            continue
                        elif kill_sent and now >= kill_deadline:
                            if snapshot_error is not None:
                                raise Refused(
                                    'Fabric group observation uncertain after KILL; cleanup remains debt'
                                ) from snapshot_error
                            raise Refused('Live fabric group members remain after KILL; cleanup remains debt')
                        sleep(min(0.05, max(0, (kill_deadline if kill_sent else term_deadline) - now)))
        if not confirmed:
            if terminal is None:
                terminal = observe(child)
            members = group_snapshot()
            if terminal is None or members != {custody.pid: 'Z'}:
                raise Refused('Exact singleton leader zombie is unconfirmed; cleanup remains debt')
    finally:
        # Includes initial observation/snapshot failures and signal failures.
        if isinstance(custody, _FabricChildIdentity):
            custody.signals_closed = True
    custody.reap_started = True
    reaped = (reap or (lambda target: target.wait(timeout=1)))(child)
    if reaped != terminal or child.returncode != terminal:
        raise Refused('Fabric child reap differs from terminal receipt')
    custody.reaped = True


def append_cleanup_debt(record, detail):
    prior = record.get('cleanup_debt')
    record['cleanup_debt'] = (prior + '; ' if prior else '') + detail


def retain_fabric_cleanup_evidence(record, child, lease, owned, release_attempted, release_outcome, thread):
    # This is an incident record for exact-ID read-only inspection, not a
    # transferable Popen handle, a PID signal authority or a handback receipt.
    identity = getattr(child, '_sirsi_fabric_identity', None)
    binding = None
    if isinstance(identity, _FabricChildIdentity):
        binding = dict(handle_matches=identity.handle is child, pid=identity.pid,
                       parent=identity.parent, uid=identity.uid, real_uid=identity.real_uid,
                       group=identity.group, start=identity.start or None,
                       signals_closed=identity.signals_closed,
                       reap_started=identity.reap_started, reaped=identity.reaped)
    record['unresolved_child_custody'] = dict(
        supervisor_pid=os.getpid(), executor_thread=thread,
        popen_pid=child.pid, popen_returncode=child.returncode,
        bound_identity=binding, release_attempted=release_attempted,
        release_outcome=release_outcome,
        termination_confirmed=False, handle_transferable=False)
    record['unresolved_reservation'] = dict(
        scope=dict(lease.scope), owned=bool(owned),
        last_confirmed=dict(lease.last_confirmation),
        renewal_outcome=lease.renewal_outcome,
        expiry_is_current_authority=False,
        explicit_release='deferred' if owned else 'not_owned',
        automatic_expiry_possible=True,
        recovery='exact reservation ID read-only status; child custody and safe handback remain unresolved')


def close_fabric_executor(backend, record):
    if record.get('child_cleanup_unconfirmed'):
        append_cleanup_debt(record, 'Executor close deferred: child termination unconfirmed')
    elif record.get('reservation_outcome_unconfirmed'):
        append_cleanup_debt(record, 'Executor close deferred: reservation outcome unconfirmed')
    else:
        backend.close_executor()


def check_deadlines(execution_deadline, lease, started, timeout, record):
    """A run budget and a renewable grant are independent limits, not one error."""
    now = time.monotonic()
    record.update(execution_timeout_sec=timeout,
                  execution_elapsed_sec=round(max(0, now - started), 3),
                  proven_lease_remaining_sec=round(max(0, lease.deadline - now), 3))
    if now >= execution_deadline:
        record['stop_cause'] = record.get('execution_bound', 'execution_timeout')
        if record['stop_cause'] == 'job_timeout':
            raise Refused('Recurring job total lifetime exceeded')
        raise Refused('Execution timeout exceeded (--timeout '+str(timeout)+' seconds); '
                      'lease renewal does not extend the configured run budget')
    if now >= lease.deadline:
        record['stop_cause'] = 'proven_lease_expired'
        raise Refused('Proven admission deadline exceeded; no confirmed renewal remains' +
                      ('; the booking was borrowed and this run does not renew it' if lease.borrowed else ''))


def refusal_details(reply):
    """Persist the canonical decision's non-secret identities, never a guessed holder."""
    if not isinstance(reply, dict):
        return {}
    fields = ('id', 'resource', 'holder', 'work', 'status', 'share', 'cores',
              'heartbeat_at', 'lease_ttl_sec', 'est_end', 'reason', 'exempt_pid')
    result = {}
    for key in ('reservation', 'conflict'):
        row = reply.get(key)
        if isinstance(row, dict):
            result[key] = {field: row[field] for field in fields if field in row}
    if isinstance(reply.get('pending_cedes'), list):
        result['pending_cedes'] = [x for x in reply['pending_cedes'] if isinstance(x, str)]
    return result


def retry_completion_read(backend, resource, bound, record):
    """Repeat the finished child's admission read (1, 2, 4, 8 s backoff) until `bound`."""
    if isinstance(backend, Native):
        backend.deadline = bound  # each lookup's own timeout respects the bound
    wait = 1
    while time.monotonic() < bound:
        time.sleep(min(wait, bound - time.monotonic()))
        wait = min(8, wait * 2)
        if time.monotonic() >= bound:
            break
        record['completion_read_retries'] = record.get('completion_read_retries', 0) + 1
        try:
            return backend.lookup(resource)
        except TransientTransport:
            pass
    raise Refused('Child completion admission readback unavailable')


def supervise(command, resource, agent, thread, work, timeout, backend, record):
    owned = None
    child = None
    tracker = deadline = None
    payload_exited = end_escaped = False
    gate_read = gate_write = None
    release_attempted = child_stopped = False
    release_outcome = 'not_attempted'
    code = 78
    reservation_requested = reservation_replied = False
    cpu_cores = getattr(backend, 'cpu_cores', None)
    regime = None
    record['execution_timeout_sec'] = timeout
    try:
        require_job_safe_command(command)
        regime = getattr(backend, 'requested_regime', None)
        if regime is not None:
            regime = execution_regime(cpu_cores, regime)
            record['requested_regime'] = regime
        backend.registered(agent, thread)
        confirmed_at = time.monotonic()
        # A destination-local executor owns this job, not the primary holder
        # returned by who-is-on. Loaded jobs previously skipped Reserve when
        # any row existed, creating phantom refusals; an old same-lane/work
        # row could instead be borrowed without this executor renewing it.
        # Ask the atomic scheduler for this executor's own exact decision.
        fresh_executor = isinstance(backend, Native) and backend.executor_thread is not None
        row = None if fresh_executor else backend.lookup(resource)
        # A loaded caller without a new executor must also ask the scheduler
        # when its lookup names another grant. A foreign CPU row is not a
        # scheduler denial, and must never be borrowed as model admission.
        # A borrowed row is never renewed by this run, so one that ends before
        # the run budget asks for an own grant and is only the fallback.
        fallback = None
        if (regime != 'quiet' and valid(row, resource, agent, work, cpu_cores, regime)
                and lease_remaining(row) < timeout):
            fallback, looked_at = row, confirmed_at
        if (fallback or fresh_executor or regime == 'quiet' or row is None or
                ((cpu_cores or regime == 'loaded') and not valid(row, resource, agent, work, cpu_cores, regime))):
            try:
                reservation_requested = True
                confirmed_at = time.monotonic()
                reply = backend.reserve(resource, agent, work)
                reservation_replied = True
                if not isinstance(reply, dict):
                    raise Refused('Reservation reply is not an object')
                record['admission_decision'] = refusal_details(reply)
                if 'granted' in reply:
                    if reply['granted'] is not True:
                        raise Refused('Reservation was not granted: '+json.dumps(record['admission_decision'], sort_keys=True))
                    row = reply.get('reservation')
                else:
                    row = reply
                # Release only a newly acquired reservation explicitly bound to us.
                if isinstance(row, dict) and row.get('holder') == agent and row.get('resource') == resource and isinstance(row.get('id'), str) and row['id']:
                    if fallback and not valid(row, resource, agent, work, cpu_cores, regime):
                        # A grant too small for this run: hand it back, keep the fallback.
                        try:
                            backend.release(row['id'])
                        except Exception as error:  # it expires on its own TTL
                            record['unused_grant_release_error'] = str(error)
                        raise Refused('Own reservation is insufficient for this run')
                    owned = row['id']
                    if isinstance(backend, Native):
                        backend.owned_admission = owned
                        backend.release_scope = {key: row.get(key) for key in
                                                 ('id', 'resource', 'holder', 'work', 'exempt_pid')}
                if fallback and not owned:
                    raise Refused('Own reservation was not granted')
            except TransientTransport:
                raise  # outcome unknown: no fallback, no second reservation
            except Refused:
                if not fallback:
                    raise
                reservation_replied = True
                row, confirmed_at = fallback, looked_at
        if not valid(row, resource, agent, work, cpu_cores, regime):
            raise Refused('Fresh exact host/holder/work sufficient admission required: '+
                          json.dumps(record.get('admission_decision', refusal_details({'reservation': row})), sort_keys=True))
        identity = row['id']
        lease = ProvenLease(row, confirmed_at, resource, agent, work, cpu_cores, owned)
        if isinstance(backend, Native):
            backend.owned_admission = identity  # exact readback, borrowed or owned
            backend.deadline = lease.deadline
        backend.registered(agent, thread)
        before = backend.lookup(resource)
        lease.check(before)
        if time.monotonic() >= lease.deadline:
            raise Refused('Proven admission deadline exceeded before spawn')
        job_deadline = getattr(backend, 'job_deadline', None)
        if isinstance(job_deadline, (int, float)) and time.monotonic() >= job_deadline:
            record['stop_cause'] = 'job_timeout'
            raise Refused('Recurring job total lifetime exceeded before spawn')
        record.update(admission=identity, borrowed=owned is None, status='admitted')
        # A fresh executor is not the launching provider conversation: its
        # marker or session hint must not replace the verified thread.
        child_env = fabric_payload_environment(os.environ, isinstance(backend, Native) and bool(backend.executor_thread))
        # An immutable execution fact is not power authority. Native custody
        # additionally requires its canonical management delegation and exact
        # actual-parent/start/admission binding; no caller-created grant file.
        receipt_root = getattr(backend, 'execution_receipt_root', None)
        if receipt_root:
            _, birth = process_identity(os.getpid())
            now_utc = dt.datetime.now(dt.timezone.utc)
            remaining = timeout
            if isinstance(job_deadline, (int, float)):
                remaining = min(remaining, job_deadline - time.monotonic())
            if remaining <= 0:
                raise Refused('Execution budget exhausted before receipt publication')
            binding = dict(admission_id=identity, agent=agent,
                           argv_sha256=hashlib.sha256(b'\0'.join(os.fsencode(x) for x in command)).hexdigest(),
                           budget_seconds=int(remaining),
                           execution_deadline=(now_utc + dt.timedelta(seconds=remaining)).isoformat().replace('+00:00', 'Z'),
                           execution_started=now_utc.isoformat().replace('+00:00', 'Z'),
                           resource=resource, supervisor_pid=os.getpid(),
                           supervisor_start=birth, thread_id=thread, work=work)
            receipt = Path(receipt_root) / ('execution-' + uuid.uuid4().hex + '.json')
            receipt_fd = os.open(receipt, os.O_CREAT | os.O_EXCL | os.O_WRONLY | os.O_NOFOLLOW, 0o600)
            with os.fdopen(receipt_fd, 'w') as output:
                json.dump(binding, output, sort_keys=True, separators=(',', ':'))
                output.flush(); os.fsync(output.fileno())
            child_env['SIRSI_MAAT_EXECUTION_RECEIPT'] = str(receipt)
        if cpu_cores:
            # Cooperative CPU build mask, not a kernel sandbox or GPU admission.
            # Ordinary jobs default to this mask; explicit model/quiet jobs do not.
            for key in ('GOMAXPROCS','OMP_NUM_THREADS','OPENBLAS_NUM_THREADS',
                        'VECLIB_MAXIMUM_THREADS','NUMEXPR_NUM_THREADS','BLIS_NUM_THREADS'):
                child_env[key] = str(cpu_cores)
            record.update(cpu_cores=cpu_cores, share=before['share'])
        gate_read, gate_write = os.pipe()
        launcher = [sys.executable, '-I', '-S', '-c', _FABRIC_GATE_PROGRAM,
                    str(gate_read), *command]
        child = subprocess.Popen(launcher, start_new_session=True,
                                 env=fabric_gate_environment(child_env),
                                 pass_fds=(gate_read,))
        started_at = time.monotonic()
        deadline = started_at + timeout
        if isinstance(job_deadline, (int, float)) and job_deadline <= deadline:
            deadline = job_deadline
            record['execution_bound'] = 'job_timeout'
        os.close(gate_read)
        gate_read = None
        record.update(pid=child.pid, status='running')
        fabric_bind_child(child)
        tracker = DescendantTracker(child)
        check_deadlines(deadline, lease, started_at, timeout, record)
        # A write can be delivered before an exception is observed. From this
        # point onward cleanup must assume the payload may have been released.
        release_attempted = True
        release_outcome = 'unknown'
        release_fabric_child(gate_write)
        release_outcome = 'delivered'
        os.close(gate_write)
        gate_write = None
        control_at = time.monotonic() + min(30, max(0.001, (lease.deadline - time.monotonic()) / 3))
        backoff = 1
        if isinstance(backend, Native):
            backend.deadline = min(deadline, lease.deadline)
        while True:
            tracker.observe()
            check_deadlines(deadline, lease, started_at, timeout, record)
            if time.monotonic() >= control_at:
                try:
                    # Local child monitoring is cheap and frequent. Remote
                    # revocation observation/renewal is at most 30s apart,
                    # shortened for remaining proven TTL. Uncertain mutations
                    # always require exact readback before the next renewal.
                    row = backend.lookup(resource)
                    lease.check(row)
                    check_deadlines(deadline, lease, started_at, timeout, record)
                    if fabric_child_terminal(child) is None:
                        if owned:
                            started = time.monotonic()
                            # A transport failure can follow a committed heartbeat.
                            lease.renewal_outcome = 'unknown'
                            renewed = backend.heartbeat(owned)
                            if time.monotonic() >= lease.deadline:
                                raise Refused('Renewal arrived after proven deadline')
                            lease.confirm(renewed, started)
                            if isinstance(backend, Native):
                                backend.deadline = min(deadline, lease.deadline)
                        if hasattr(backend, 'heartbeat_executor'):
                            backend.heartbeat_executor()
                    control_at = time.monotonic() + min(30, max(0.001, (lease.deadline - time.monotonic()) / 3))
                    backoff = 1
                except TransientTransport as error:
                    record['transport_retries'] = record.get('transport_retries', 0) + 1
                    record['last_transport_error'] = str(error)
                    control_at = time.monotonic() + backoff
                    backoff = min(8, backoff * 2)
            remaining = min(deadline, lease.deadline) - time.monotonic()
            if remaining <= 0:
                check_deadlines(deadline, lease, started_at, timeout, record)
            try:
                code = fabric_wait_terminal(
                    child, timeout=min(2, remaining, max(0.001, control_at - time.monotonic())))
                payload_exited = True
                finished = time.monotonic()
                try:
                    after = backend.lookup(resource)
                except TransientTransport:
                    # Terminal compute is never restarted or kept alive for a
                    # readback. Cleanup runs BEFORE any waiting, so stray
                    # descendants never outlive the leader by the retry window;
                    # then only this read repeats, never a mutation or the child.
                    stop(child)
                    child_stopped = True
                    after = retry_completion_read(
                        backend, resource, min(finished + 60, deadline, lease.deadline), record)
                lease.check(after)
                check_deadlines(deadline, lease, started_at, timeout, record)
                record['status'] = 'success' if code == 0 else 'child_failed'
                break
            except subprocess.TimeoutExpired:
                pass
    except (Exception, KeyboardInterrupt) as error:
        # Only the run budget and cancel; a finished payload's detached work stays.
        end_escaped = not payload_exited and (
            isinstance(error, (InterruptedError, KeyboardInterrupt))
            or (deadline is not None and time.monotonic() >= deadline))
        record.update(status='refused_or_stopped', reason=str(error))
        print('Ma\'at refused/stopped: '+str(error), file=sys.stderr)
    finally:
        if record.get('status') == 'refused_or_stopped':
            code = 78
        if isinstance(backend, Native):
            backend.deadline = None  # cleanup must run even after lease expiry
        for name, fd in (('gate_read', gate_read), ('gate_write', gate_write)):
            if fd is not None:
                try:
                    os.close(fd)
                except (OSError, KeyboardInterrupt) as error:
                    append_cleanup_debt(record, 'Fabric launch gate close unconfirmed: ' + str(error))
                    code = 78
                if name == 'gate_read':
                    gate_read = None
                else:
                    gate_write = None
        child_cleanup_confirmed = child is None
        if end_escaped and tracker:
            snapshot_before_stop(tracker)  # while the parent chain is still alive
        if child is not None:
            try:
                if child_stopped:
                    pass  # already stopped and reaped before the completion readback
                elif release_attempted:
                    stop(child)
                else:
                    wait_unreleased_fabric_child(child)
                child_cleanup_confirmed = True
            except (Exception, KeyboardInterrupt) as error:
                append_cleanup_debt(record, 'Child group cleanup unconfirmed: '+str(error))
                record['child_cleanup_unconfirmed'] = True
                retain_fabric_cleanup_evidence(record, child, lease, owned, release_attempted,
                                               release_outcome, thread)
                code = 78
        if end_escaped and tracker:
            end_escaped_descendants(tracker, record)
        note_tracking_error(tracker, record)
        if owned and not child_cleanup_confirmed:
            append_cleanup_debt(record, 'Owned reservation release deferred; lease may expire before child cleanup')
        elif owned:
            try:
                backend.release(owned, code)
                unverified = getattr(backend, 'release_exit_unverified', None)
                if isinstance(unverified, str):
                    record.update(canonical_exit_code_verified=False,
                                  canonical_exit_code_unverified_reason=unverified)
            except (Exception, KeyboardInterrupt) as error:
                append_cleanup_debt(record, 'Reservation release unconfirmed: '+str(error))
                record['reservation_outcome_unconfirmed'] = True
                code = 78
        elif reservation_requested and not reservation_replied:
            record['cleanup_debt'] = 'Reservation request outcome unknown; inspect own host/holder/work before retry. No child was launched.'
            record['reservation_outcome_unconfirmed'] = True
        if record.get('cleanup_debt'):
            record['status'] = 'refused_or_stopped'
        record['exit_code'] = code
    return code


def supervise_iterations(command, resource, agent, thread, work, timeout, backend,
                         record, iterations=1, interval=0, job_timeout=None, persist=None):
    """One real executor, fresh admission per iteration, no detached payloads.

    launchd may own this foreground supervisor; an IDE's PID is not reused.
    Waiting consumes no compute reservation. First failure stops the job.
    """
    if iterations == 1:
        return supervise(command, resource, agent, thread, work, timeout, backend, record)
    if not getattr(backend, 'executor_thread', None):
        raise Refused('Recurring jobs require their own registered executor')
    end = time.monotonic() + job_timeout
    backend.job_deadline = end
    record['iterations'] = []
    for index in range(iterations):
        remaining = end - time.monotonic()
        if remaining <= 0:
            record.update(status='refused_or_stopped', stop_cause='job_timeout', exit_code=78)
            return 78
        # Never borrow a previous iteration's terminal grant or retain its
        # cleanup state. Each iteration acquires/reconciles its own grant.
        backend.owned_admission = None
        backend.release_scope = None
        backend.deadline = None
        current = {'iteration': index + 1}
        code = supervise(command, resource, agent, thread, work, min(timeout, remaining), backend, current)
        record['iterations'].append(current)
        if current.get('child_cleanup_unconfirmed'):
            record['child_cleanup_unconfirmed'] = True
        if current.get('reservation_outcome_unconfirmed'):
            record['reservation_outcome_unconfirmed'] = True
        record.update(status='waiting' if code == 0 else 'refused_or_stopped', exit_code=code)
        if persist:
            persist()
        if code != 0:
            return code
        if index + 1 == iterations:
            record['status'] = 'success'
            return 0
        wake = time.monotonic() + interval
        while time.monotonic() < wake:
            remaining = end - time.monotonic()
            if remaining <= 0:
                record.update(status='refused_or_stopped', stop_cause='job_timeout', exit_code=78)
                return 78
            time.sleep(max(0, min(30, remaining, wake - time.monotonic())))
            try:
                backend.heartbeat_executor()
            except TransientTransport as error:
                # No payload or reservation exists while idle. Retain the
                # diagnostic; the next iteration must independently register
                # and obtain fresh admission before it can spawn anything.
                record['idle_transport_error'] = str(error)
    return 0


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--scope', choices=('auto', 'fabric', 'local'), default='auto',
                        help='Auto keeps qualified Tier1 CLI operations local; other work uses fabric. Explicit local is same-user CPU-floor only')
    parser.add_argument('--reconcile-local',help='Read-only kernel outcome check for one exact local cleanup debt; no replay or signal')
    parser.add_argument('--work')
    parser.add_argument('--agent', default=os.environ.get('SIRSI_AGENT_ID'))
    parser.add_argument('--thread', default=os.environ.get('SIRSI_THREAD_ID'))
    parser.add_argument('--register-executor', action='store_true',
                        help='Bind this job process on its execution host; never reuse a foreign host PID')
    parser.add_argument('--protected-cli', action='store_true',
                        help='Use the fixed system CLI for explicitly registered fabric execution')
    parser.add_argument('--timeout', type=int, default=300)
    parser.add_argument('--iterations', type=int, default=1,
                        help='Bounded foreground iterations; each obtains a fresh admission')
    parser.add_argument('--interval', type=int, default=0,
                        help='Seconds without a compute lease between iterations')
    parser.add_argument('--job-timeout', type=int,
                        help='Total recurring supervisor lifetime, at most 86400 seconds')
    parser.add_argument('--cpu-cores', type=int,
                        help='Cooperative CPU build mask (default 1 for ordinary shared work); never GPU/model admission')
    parser.add_argument('--regime', choices=('quiet', 'loaded', 'build'),
                        help='Default build shares the machine; loaded/model and quiet measurement must be explicit; quiet requires a fresh full-share native executor')
    parser.add_argument('command', nargs=argparse.REMAINDER)
    args = parser.parse_args()
    if args.protected_cli and (args.scope != 'fabric' or not args.register_executor or args.reconcile_local):
        parser.error('Protected CLI selection requires explicit fabric scope and --register-executor')
    if args.reconcile_local:
        if args.command or args.register_executor or args.scope=='fabric':parser.error('Local debt reconciliation does not accept a payload or fabric operation')
        reconcile_local_debt(args.reconcile_local)
        return 0
    command = args.command[1:] if args.command[:1] == ['--'] else args.command
    if not command or not re.fullmatch(r'[A-Za-z0-9_.-]{1,128}', args.work or '') or not 1 <= args.timeout <= 7200:
        parser.error('Supply a bounded timeout, simple work identity and foreground command after --')
    if args.cpu_cores is not None and not 1 <= args.cpu_cores <= 64:
        parser.error('CPU build mask must be between 1 and 64')
    try:
        regime = execution_regime(args.cpu_cores, args.regime)
        args.cpu_cores = execution_cores(args.cpu_cores, args.regime)
    except Refused as error:
        parser.error(str(error))
    try:
        args.scope = select_scope(args, command, regime)
    except Refused as error:
        parser.error(str(error))
    if args.scope == 'local':
        try:
            local_scope_options(args, regime)
        except Refused as error:
            parser.error(str(error))
    if regime == 'quiet' and not args.register_executor:
        parser.error('Quiet qualification requires --register-executor and a fresh owned reservation')
    if not 1 <= args.iterations <= 1000 or not 0 <= args.interval <= 3600:
        parser.error('Iterations must be 1..1000 and interval 0..3600 seconds')
    if args.iterations > 1 and (not args.register_executor or args.job_timeout is None):
        parser.error('Recurring jobs require --register-executor and an explicit --job-timeout')
    if args.job_timeout is not None and not 1 <= args.job_timeout <= 86400:
        parser.error('Job timeout must be 1..86400 seconds')
    # No caller-set host or admission exemption; host is derived locally.
    resource = 'local-user-cpu' if args.scope == 'local' else local_resource()
    folder = Path.home()/'.sirsi/evidence/maat-runs'/uuid.uuid4().hex
    folder.mkdir(parents=True, mode=0o700)
    record = {'status':'pending', 'resource':resource, 'work':args.work,
              'argv_sha256':hashlib.sha256(b'\0'.join(os.fsencode(x) for x in command)).hexdigest()}
    def interrupted(signum, frame):
        raise InterruptedError('Supervisor interrupted')
    signal.signal(signal.SIGTERM, interrupted)
    signal.signal(signal.SIGINT, interrupted)
    # A closed app or dropped session stops the owned child like TERM/INT.
    # A run started with SIGHUP already ignored (nohup) stays deliberately detached.
    if signal.getsignal(signal.SIGHUP) != signal.SIG_IGN:
        signal.signal(signal.SIGHUP, interrupted)
    target = folder/('pending.json' if args.scope == 'local' else 'terminal.json')
    fd = os.open(target, os.O_CREAT|os.O_EXCL|os.O_WRONLY|os.O_NOFOLLOW, 0o600)
    with os.fdopen(fd, 'w') as output:
        json.dump(record, output); output.flush(); os.fsync(output.fileno())
    def persist():
        if args.scope == 'local':
            local_transition(folder, record)
            return
        with target.open('w') as output:
            json.dump(record, output, indent=2); output.flush(); os.fsync(output.fileno())
    if args.scope == 'local':
        record.update(scope='local', authority='local-user-process-lock', uid=os.getuid(),
                      fabric_delivery='not_requested')
        try:
            return supervise_local(command, args.timeout, record, folder, persist, agent=args.agent)
        finally:
            print('Ma\'at local execution evidence: '+str(folder), file=sys.stderr)
    backend = Native(protected_cli=True) if args.protected_cli else Native()
    backend.execution_receipt_root = folder
    backend.cpu_cores = args.cpu_cores
    backend.requested_regime = regime
    code = 78
    try:
        require_job_safe_command(command)
        if args.register_executor:
            # Normal authenticated fabric transport selects the destination.
            # The logical lane is unchanged; its execution instance is local
            # to that destination. Never compare an origin-host PID locally.
            os.environ['SIRSI_AGENT_ID'] = args.agent or ''
            os.environ.pop('SIRSI_THREAD_ID', None)
            args.thread = backend.register_executor(args.agent)
            record.update(executor_thread=args.thread, agent=args.agent)
        # IDs are selectors, not authority: Native.registered verifies actual
        # process ancestry/start before admission and again immediately pre-spawn.
        os.environ['SIRSI_AGENT_ID'] = args.agent or ''
        os.environ['SIRSI_THREAD_ID'] = args.thread or ''
        code = supervise_iterations(command, resource, args.agent, args.thread,
                                    args.work, args.timeout, backend, record,
                                    args.iterations, args.interval, args.job_timeout, persist)
    except (Exception, KeyboardInterrupt) as error:
        record.update(status='refused_or_stopped', reason=str(error), exit_code=78)
        code = 78
    finally:
        try:
            close_fabric_executor(backend, record)
        except (Exception, KeyboardInterrupt) as error:
            record['cleanup_debt'] = record.get('cleanup_debt', '') + '; Executor registration close unconfirmed: '+str(error)
            record['exit_code'] = 78
            code = 78
        record['exit_code'] = code
        persist()
        print('Ma\'at terminal: '+str(target), file=sys.stderr)
    return code


def check_tool_stop(payload):
    """Pure pretool check; does not register, acquire, spawn, or signal."""
    if not isinstance(payload, dict):
        raise Refused('Malformed hook input')
    if payload.get('tool_name') not in ('Bash', 'bash', 'exec_command', None):
        # The existing hook also receives Edit/Write/NotebookEdit. Their
        # original file-permission guard still runs; no shell argv exists.
        return
    tool = payload.get('tool_input', payload.get('input', {}))
    if not isinstance(tool, dict):
        raise Refused('Malformed tool input')
    command = tool.get('command', tool.get('cmd'))
    if not isinstance(command, str) or len(command) > 65536:
        raise Refused('Missing or oversized shell command')
    require_job_safe_command(['sh', '-c', command])


MAX_HOOK_BYTES = 8 * 1024 * 1024


def reject_nonfinite(value):
    raise ValueError('non-finite JSON constant: ' + value)


def check_stop_hook_bytes(raw):
    if len(raw) > MAX_HOOK_BYTES:
        raise Refused('Hook payload exceeds bound')
    check_tool_stop(json.loads(raw.decode('utf-8'), parse_constant=reject_nonfinite))


if __name__ == '__main__':
    if len(sys.argv)>3 and sys.argv[1]=='--owned-local-child':
        sys.exit(owned_local_child(int(sys.argv[2]),sys.argv[3:]))
    if sys.argv[1:] == ['--check-stop-command']:
        try:
            raw = sys.stdin.buffer.read(MAX_HOOK_BYTES + 1)
            check_stop_hook_bytes(raw)
        except (ValueError, TypeError, RecursionError, Refused) as error:
            print(str(error), file=sys.stderr)
            sys.exit(2)
        sys.exit(0)
    sys.exit(main())
