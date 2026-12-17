"""Hermetic source and GitHub-page controls; no network or release action."""
import importlib.util
import contextlib
import io
import json
import os
from pathlib import Path
import signal
import subprocess
import sys
import threading
import time
import unittest
from unittest import mock

sys.dont_write_bytecode = True
import test_release_notes_delta as notes

spec = importlib.util.spec_from_file_location('observer', Path(__file__).with_name('release-transition-observe.py'))
observer = importlib.util.module_from_spec(spec)
spec.loader.exec_module(observer)


class ObservationTests(notes.NotesDeltaTests):
    def test_preparation_binding_requires_real_merged_history_and_version(self):
        self.write('VERSION', '0.24.185\n')
        self.commit('before preparation')
        self.write('VERSION', '0.24.186\n')
        self.notes()
        merged = self.commit('prepared')
        self.write('CHANGELOG.md', 'later notes\n')
        candidate = self.commit('notes')
        pr = {'number': 1614, 'state': 'closed', 'merged': True,
              'merged_at': '2026-12-16T06:01:31Z', 'merge_commit_sha': merged,
              'base': {'ref': 'main', 'repo': {'full_name': observer.REPO}},
              'head': {'ref': 'release/0.24.186', 'sha': merged, 'repo': {'full_name': observer.REPO}}}
        previous = os.getcwd()
        os.chdir(self.root)
        try:
            def validate(value, sha=candidate, version='0.24.186'):
                return observer.prepared_identity(sha, version, 1614, lambda _: [value])
            self.assertEqual(validate(pr)['merge'], merged)
            for key, value in [('merged', False), ('merge_commit_sha', self.parent),
                               ('number', 1615), ('head', {'ref': 'release/other', 'sha': merged,
                                                          'repo': {'full_name': observer.REPO}}),
                               ('base', 'malformed')]:
                with self.subTest(key=key):
                    bad = dict(pr)
                    bad[key] = value
                    with self.assertRaises(ValueError):
                        validate(bad)
            with self.assertRaises(ValueError):
                validate(pr, version='0.24.185')
            changed_head = dict(pr)
            changed_head['head'] = dict(pr['head'], sha=self.parent)
            with self.assertRaises(ValueError):
                validate(changed_head)
            self.write('VERSION', '0.24.185\n')
            wrong_version = self.commit('changed version')
            with self.assertRaises(ValueError):
                validate(pr, sha=wrong_version)
            self.git('checkout', '-q', '--detach', self.parent)
            self.write('VERSION', '0.24.186\n')
            unrelated = self.commit('unrelated preparation')
            with self.assertRaises(ValueError):
                validate(pr, sha=unrelated)
        finally:
            os.chdir(previous)

    def test_preparation_cannot_hide_code_changes(self):
        self.write('VERSION', '0.24.185\n')
        self.commit('before preparation')
        self.write('VERSION', '0.24.186\n')
        self.notes()
        self.write('scripts/build.sh', 'unexpected change\n')
        merged = self.commit('prepared with code')
        pr = {'number': 1614, 'state': 'closed', 'merged': True, 'merged_at': 'present',
              'merge_commit_sha': merged, 'base': {'ref': 'main', 'repo': {'full_name': observer.REPO}},
              'head': {'ref': 'release/0.24.186', 'sha': merged, 'repo': {'full_name': observer.REPO}}}
        previous = os.getcwd()
        os.chdir(self.root)
        try:
            with self.assertRaisesRegex(ValueError, 'non-release changes'):
                observer.prepared_identity(merged, '0.24.186', 1614, lambda _: [pr])
        finally:
            os.chdir(previous)

    def pages(self, parent, candidate):
        values = [json.loads(line) for line in self.transition_payload(parent, candidate).splitlines()]
        for run in values[8][0]['workflow_runs']:
            run['id'] += 1000
        for check in values[6][0]['check_runs']:
            for old in (102, 103):
                check['details_url'] = check['details_url'].replace(f'/runs/{old}/', f'/runs/{old + 1000}/')
        for group, run in ((values[9], 1102), (values[10], 1103)):
            for page in group[0]:
                for job in page['jobs']:
                    job['run_id'] = run
        prefix = f'repos/{observer.REPO}'
        result = {}
        for offset, sha, ids in ((0, parent, (101, 102, 103)), (6, candidate, (1102, 1103))):
            result[f'{prefix}/commits/{sha}/check-runs?per_page=100'] = values[offset]
            result[f'{prefix}/commits/{sha}/status?per_page=100'] = values[offset + 1]
            result[f'{prefix}/actions/runs?head_sha={sha}&event=push&per_page=100'] = values[offset + 2]
            for index, run in enumerate(ids):
                result[f'{prefix}/actions/runs/{run}/attempts/1/jobs?per_page=100'] = values[offset + 3 + index][0]
        return result

    def call(self, parent, candidate, pages):
        def read(endpoint):
            self.assertIn(endpoint, pages, f'unexpected endpoint: {endpoint}')
            return pages[endpoint]
        previous = os.getcwd()
        os.chdir(self.root)
        try:
            return observer.observe(parent, candidate, read=read)
        finally:
            os.chdir(previous)

    def test_collects_bound_run_ids_and_pages(self):
        self.notes()
        candidate = self.commit('notes')
        code, result = self.call(self.parent, candidate, self.pages(self.parent, candidate))
        self.assertEqual(code, 0)
        self.assertEqual(result['code_parent']['sha'], self.parent)
        self.assertEqual(result['notes_candidate']['sha'], candidate)
        self.assertEqual(result['code_parent']['workflows']['.github/workflows/ci.yml']['run_id'], 101)
        self.assertNotIn('.github/workflows/ci.yml', result['notes_candidate']['workflows'])
        self.assertIn('not note review, custody', result['scope'])

    def test_changed_source_is_refused_before_any_api_read(self):
        self.notes()
        self.write('scripts/build.sh', 'changed\n')
        candidate = self.commit('code and notes')
        with self.assertRaises(ValueError):
            self.call(self.parent, candidate, {})

    def test_missing_or_failed_evidence_never_passes(self):
        self.notes()
        candidate = self.commit('notes')
        for change in ('missing', 'failed', 'wrong-sha'):
            with self.subTest(change=change):
                pages = self.pages(self.parent, candidate)
                endpoint = f'repos/{observer.REPO}/actions/runs?head_sha={self.parent}&event=push&per_page=100'
                run = pages[endpoint][0]['workflow_runs'][0]
                if change == 'missing':
                    pages[endpoint][0]['total_count'] += 1
                elif change == 'failed':
                    run['conclusion'] = 'failure'
                else:
                    run['head_sha'] = candidate
                code, result = self.call(self.parent, candidate, pages)
                self.assertNotEqual(code, 0)
                self.assertEqual(result['stage'], 'code-parent')

    def test_excessive_attempts_and_expired_deadline_fail_closed(self):
        self.notes()
        candidate = self.commit('notes')
        pages = self.pages(self.parent, candidate)
        endpoint = f'repos/{observer.REPO}/actions/runs?head_sha={self.parent}&event=push&per_page=100'
        pages[endpoint][0]['workflow_runs'][0]['run_attempt'] = 21
        with self.assertRaises(ValueError):
            self.call(self.parent, candidate, pages)
        previous = os.getcwd()
        os.chdir(self.root)
        try:
            with mock.patch.object(observer.time, 'monotonic', side_effect=[0, 121]):
                with self.assertRaisesRegex(ValueError, 'time limit'):
                    observer.observe(self.parent, candidate)
        finally:
            os.chdir(previous)

    def test_aggregate_data_limit_fails_closed(self):
        self.notes()
        candidate = self.commit('notes')
        previous = os.getcwd()
        os.chdir(self.root)
        try:
            with mock.patch.object(observer, 'api', return_value=[{'large': 'x' * 100}]), \
                 mock.patch.object(observer, 'MAX_TOTAL_SERIALIZED', 20):
                with self.assertRaisesRegex(ValueError, 'aggregate data limit'):
                    observer.observe(self.parent, candidate)
        finally:
            os.chdir(previous)

    def test_gh_invocation_uses_controlled_path_and_clears_inherited_tokens(self):
        gh = self.root / 'fake-gh'
        gh.write_text('''#!/bin/sh
test "$PATH" = '/usr/bin:/bin:/usr/sbin:/sbin:/opt/homebrew/bin' || exit 10
test -z "${GH_TOKEN+x}${GITHUB_TOKEN+x}${GH_ENTERPRISE_TOKEN+x}${GITHUB_ENTERPRISE_TOKEN+x}" || exit 11
test "$1" = api && test "$2" = --hostname && test "$3" = github.com || exit 12
test "$4" = --paginate && test "$5" = --slurp && test "$6" = repos/example || exit 13
printf '[{"ok":true}]'
''')
        gh.chmod(0o755)
        with mock.patch.object(observer, 'GH', str(gh)), mock.patch.dict(os.environ, {
                'PATH': '/unexpected', 'GH_TOKEN': 'fixture', 'GITHUB_TOKEN': 'fixture'}):
            self.assertEqual(observer.api('repos/example'), [{'ok': True}])

    @unittest.skipUnless(Path(observer.GH).is_file(), "fleet wrapper not installed on this host")
    def test_fleet_wrapper_cannot_select_untrusted_inherited_path(self):
        wrapper = self.root / 'wrapper' / 'gh'
        wrapper.parent.mkdir()
        wrapper.write_bytes(Path(observer.GH).read_bytes())
        wrapper.chmod(0o755)
        token = wrapper.parent / 'sirsi-gh-token'
        token.write_text('#!/bin/sh\nprintf synthetic-test-token\n')
        token.chmod(0o755)
        safe = self.root / 'safe'
        unsafe = self.root / 'unsafe'
        safe.mkdir()
        unsafe.mkdir()
        good = safe / 'gh'
        good.write_text('''#!/bin/sh
test "$GH_TOKEN" = synthetic-test-token || exit 1
printf '[{"ok":true}]'
''')
        good.chmod(0o755)
        marker = self.root / 'unsafe-used'
        bad = unsafe / 'gh'
        bad.write_text(f'#!/bin/sh\ntouch "{marker}"\nexit 1\n')
        bad.chmod(0o755)
        trusted = f'/usr/bin:/bin:/usr/sbin:/sbin:{safe}'
        with mock.patch.object(observer, 'GH', str(wrapper)), mock.patch.object(observer, 'TRUSTED_PATH', trusted), \
             mock.patch.dict(os.environ, {'PATH': str(unsafe)}):
            self.assertEqual(observer.api('repos/example'), [{'ok': True}])
        self.assertFalse(marker.exists())

    def test_real_child_timeout_and_response_limit(self):
        gh = self.root / 'fake-gh'
        gh.write_text('#!/bin/sh\nexec /bin/sleep 10\n')
        gh.chmod(0o755)
        with mock.patch.object(observer, 'GH', str(gh)):
            with self.assertRaisesRegex(ValueError, 'timed out'):
                observer.api('repos/example', timeout=0.1)
        gh.write_text("#!/bin/sh\nprintf '[{\"oversized\":true}]'\n")
        with mock.patch.object(observer, 'GH', str(gh)), mock.patch.object(observer, 'MAX_RESPONSE', 8):
            with self.assertRaises((ValueError, RuntimeError)):
                observer.api('repos/example')

    def test_nonzero_child_exit_never_signals_reaped_group(self):
        gh = self.root / 'fake-gh'
        gh.write_text('#!/bin/sh\nexit 42\n')
        gh.chmod(0o755)
        with mock.patch.object(observer, 'GH', str(gh)), mock.patch.object(observer.os, 'killpg') as signal_group:
            with self.assertRaisesRegex(ValueError, 'GitHub read failed'):
                observer.api('repos/example')
            signal_group.assert_not_called()

    def test_interruption_after_exit_observation_still_has_unreaped_leader(self):
        gh = self.root / 'fake-gh'
        gh.write_text("#!/bin/sh\nprintf '[]'\n")
        gh.chmod(0o755)
        real_observe_exit = observer.child_exited_without_reaping
        signaled = []

        def interrupt_after_observation(pid):
            result = real_observe_exit(pid)
            if result:
                raise KeyboardInterrupt()
            return result

        def inspect_group(pid, _signal):
            self.assertTrue(real_observe_exit(pid))
            signaled.append(pid)
            raise ProcessLookupError()

        with mock.patch.object(observer, 'GH', str(gh)), \
             mock.patch.object(observer, 'child_exited_without_reaping', side_effect=interrupt_after_observation), \
             mock.patch.object(observer.os, 'killpg', side_effect=inspect_group):
            with self.assertRaises(KeyboardInterrupt):
                observer.api('repos/example')
        self.assertEqual(len(signaled), 1)

    @unittest.skipUnless(sys.platform == 'darwin', 'Darwin waitid compatibility path')
    def test_darwin_waitid_fallback_observes_without_reaping(self):
        child = subprocess.Popen(['/bin/sleep', '0.2'])
        try:
            with mock.patch.object(observer, 'HAS_OS_WAITID', False):
                self.assertFalse(observer.child_exited_without_reaping(child.pid))
                deadline = time.monotonic() + 3
                while not observer.child_exited_without_reaping(child.pid):
                    self.assertLess(time.monotonic(), deadline)
                    time.sleep(0.01)
                self.assertTrue(observer.child_exited_without_reaping(child.pid))
            self.assertEqual(child.wait(timeout=3), 0)
        finally:
            if child.poll() is None:
                child.kill()
                child.wait(timeout=3)

    def test_signal_during_spawn_is_deferred_until_child_handle_exists(self):
        gh = self.root / 'fake-gh'
        gh.write_text('#!/bin/sh\nexec /bin/sleep 10\n')
        gh.chmod(0o755)
        real_popen = subprocess.Popen
        children = []
        prior_handlers = {sig: signal.getsignal(sig) for sig in (signal.SIGINT, signal.SIGTERM)}

        def launch(*args, **kwargs):
            child = real_popen(*args, **kwargs)
            children.append(child)
            os.kill(os.getpid(), signal.SIGTERM)
            return child

        try:
            with mock.patch.object(observer, 'GH', str(gh)), \
                 mock.patch.object(observer.subprocess, 'Popen', side_effect=launch):
                with self.assertRaises(observer.ObservationCancelled):
                    observer.api('repos/example')
            self.assertIsNotNone(children[0].poll())
            self.assertEqual({sig: signal.getsignal(sig) for sig in prior_handlers}, prior_handlers)
        finally:
            for child in children:
                if child.poll() is None:
                    os.killpg(child.pid, signal.SIGKILL)
                    child.wait(timeout=3)

    def test_repeated_cancellation_is_deferred_during_cleanup(self):
        gh = self.root / 'fake-gh'
        gh.write_text('#!/bin/sh\nexec /bin/sleep 10\n')
        gh.chmod(0o755)
        real_killpg = os.killpg
        called = []
        prior_handlers = {sig: signal.getsignal(sig) for sig in (signal.SIGINT, signal.SIGTERM)}

        def interrupt_then_kill(pid, sig):
            called.append(pid)
            os.kill(os.getpid(), signal.SIGTERM)
            os.kill(os.getpid(), signal.SIGTERM)
            return real_killpg(pid, sig)

        with mock.patch.object(observer, 'GH', str(gh)), \
             mock.patch.object(observer.os, 'killpg', side_effect=interrupt_then_kill):
            with self.assertRaises(observer.ObservationCancelled):
                observer.api('repos/example', timeout=0.1)
        self.assertEqual(len(called), 1)
        self.assertEqual({sig: signal.getsignal(sig) for sig in prior_handlers}, prior_handlers)

    def test_cancellation_just_before_handler_restoration_is_not_lost(self):
        gh = self.root / 'fake-gh'
        gh.write_text("#!/bin/sh\nprintf '[{}]'\n")
        gh.chmod(0o755)
        real_restore = observer.restore_cancellation

        def signal_then_restore(previous):
            os.kill(os.getpid(), signal.SIGTERM)
            real_restore(previous)

        with mock.patch.object(observer, 'GH', str(gh)), \
             mock.patch.object(observer, 'restore_cancellation', side_effect=signal_then_restore):
            with self.assertRaises(observer.ObservationCancelled):
                observer.api('repos/example')

    def test_signal_during_restoration_leaves_both_handlers_restored(self):
        real_signal = signal.signal
        prior = {sig: signal.getsignal(sig) for sig in (signal.SIGINT, signal.SIGTERM)}
        self.assertIs(prior[signal.SIGINT], signal.default_int_handler)
        previous, _pending = observer.defer_cancellation()
        injected = []

        def restore_with_interrupt(sig, handler):
            result = real_signal(sig, handler)
            if sig == signal.SIGINT and handler == prior[sig] and not injected:
                injected.append(True)
                os.kill(os.getpid(), signal.SIGINT)
            return result

        try:
            with mock.patch.object(observer.signal, 'signal', side_effect=restore_with_interrupt):
                with self.assertRaises(KeyboardInterrupt):
                    observer.restore_cancellation(previous)
            self.assertTrue(injected)
            self.assertEqual({sig: signal.getsignal(sig) for sig in prior}, prior)
        finally:
            for sig, handler in prior.items():
                real_signal(sig, handler)

    def test_nondefault_sigchld_is_refused_before_launch(self):
        with mock.patch.object(observer.signal, 'getsignal', return_value=signal.SIG_IGN), \
             mock.patch.object(observer.subprocess, 'Popen') as spawn:
            with self.assertRaisesRegex(ValueError, 'child-reaping'):
                observer.api('repos/example')
            spawn.assert_not_called()

    def test_multithreaded_embedding_is_refused_before_launch(self):
        done = threading.Event()
        worker = threading.Thread(target=done.wait)
        worker.start()
        try:
            with mock.patch.object(observer.subprocess, 'Popen') as spawn:
                with self.assertRaisesRegex(ValueError, 'single-threaded'):
                    observer.api('repos/example')
                spawn.assert_not_called()
        finally:
            done.set()
            worker.join(timeout=3)

    def test_worker_thread_cannot_launch_observation(self):
        errors = []

        def invoke():
            try:
                observer.api('repos/example')
            except Exception as error:
                errors.append(error)

        with mock.patch.object(observer.subprocess, 'Popen') as spawn:
            worker = threading.Thread(target=invoke)
            worker.start()
            worker.join(timeout=3)
            self.assertFalse(worker.is_alive())
            self.assertEqual(len(errors), 1)
            self.assertIsInstance(errors[0], ValueError)
            self.assertIn('single-threaded', str(errors[0]))
            spawn.assert_not_called()
        self.assertFalse(worker.is_alive())

    def test_both_cleanup_signals_denied_returns_without_unbounded_wait(self):
        gh = self.root / 'fake-gh'
        gh.write_text('#!/bin/sh\nexec /bin/sleep 10\n')
        gh.chmod(0o755)
        real_popen = subprocess.Popen
        children = []

        def launch(*args, **kwargs):
            child = real_popen(*args, **kwargs)
            children.append(child)
            child.kill = mock.Mock(side_effect=PermissionError('fixture denied'))
            return child

        try:
            start = time.monotonic()
            with mock.patch.object(observer, 'GH', str(gh)), \
                 mock.patch.object(observer, 'CLEANUP_WAIT_SECONDS', 0.1), \
                 mock.patch.object(observer.subprocess, 'Popen', side_effect=launch), \
                 mock.patch.object(observer.os, 'killpg', side_effect=PermissionError('fixture denied')):
                with self.assertRaisesRegex(RuntimeError, 'cleanup is unverified'):
                    observer.api('repos/example', timeout=0.1)
            self.assertLess(time.monotonic() - start, 2)
        finally:
            for child in children:
                if child.poll() is None:
                    try:
                        os.killpg(child.pid, signal.SIGKILL)
                    except PermissionError:
                        os.kill(child.pid, signal.SIGKILL)
                    child.wait(timeout=3)

    def test_sigint_and_sigterm_stop_owned_cli_child(self):
        for sig in (signal.SIGINT, signal.SIGTERM):
            with self.subTest(signal=sig):
                gh = self.root / f'fake-gh-{sig}'
                pidfile = self.root / f'child-{sig}.pid'
                gh.write_text(f'#!/bin/sh\necho $$ > "{pidfile}"\nexec /bin/sleep 10\n')
                gh.chmod(0o755)
                runner = f'''
import importlib.util, sys
spec=importlib.util.spec_from_file_location("observer", {str(Path(observer.__file__))!r})
m=importlib.util.module_from_spec(spec); spec.loader.exec_module(m)
m.GH={str(gh)!r}
m.qualifier.classify=lambda parent,candidate: {{}}
sys.argv=["observer", "a"*40, "b"*40, "--output", {str(self.root / 'unused.json')!r}]
try:
    sys.exit(m.main())
except (KeyboardInterrupt, m.ObservationCancelled):
    sys.exit(130)
'''
                parent = subprocess.Popen([sys.executable, '-c', runner], cwd=self.root, env=self.env,
                                          stdout=subprocess.PIPE, stderr=subprocess.PIPE)
                child_pid = None
                try:
                    deadline = time.monotonic() + 3
                    while not pidfile.exists() and parent.poll() is None and time.monotonic() < deadline:
                        time.sleep(0.01)
                    self.assertTrue(pidfile.exists(), 'fake gh did not start')
                    child_pid = int(pidfile.read_text().strip())
                    parent.send_signal(sig)
                    parent.communicate(timeout=3)
                    self.assertEqual(parent.returncode, 130)
                    state = subprocess.run(['/bin/ps', '-o', 'stat=', '-p', str(child_pid)],
                                           text=True, capture_output=True, check=False).stdout.strip()
                    self.assertTrue(not state or state.startswith('Z'), f'fixture child still running: {state}')
                    child_pid = None
                finally:
                    if parent.poll() is None:
                        parent.kill()
                        parent.wait(timeout=3)
                    if child_pid is not None:
                        try:
                            os.kill(child_pid, signal.SIGKILL)
                        except ProcessLookupError:
                            pass

    def test_exited_leader_with_inherited_stdout_cleans_up_own_descendant(self):
        gh = self.root / 'fake-gh'
        pidfile = self.root / 'child.pid'
        gh.write_text(f'#!/bin/sh\n/bin/sleep 10 &\necho $! > "{pidfile}"\nexit 0\n')
        gh.chmod(0o755)
        pid = None
        cleanup_needed = False
        try:
            with mock.patch.object(observer, 'GH', str(gh)):
                with self.assertRaises((ValueError, RuntimeError)):
                    observer.api('repos/example', timeout=0.3)
            pid = int(pidfile.read_text().strip())
            cleanup_needed = True
            state = subprocess.run(['/bin/ps', '-o', 'stat=', '-p', str(pid)], text=True,
                                   capture_output=True, check=False).stdout.strip()
            cleanup_needed = bool(state and not state.startswith('Z'))
            self.assertTrue(not state or state.startswith('Z'), f'fixture descendant still running: {state}')
        finally:
            if pid is None and pidfile.exists():
                pid = int(pidfile.read_text().strip())
                cleanup_needed = True
            if pid is not None and cleanup_needed:
                try:
                    os.kill(pid, signal.SIGKILL)
                except ProcessLookupError:
                    pass

    def test_cli_creates_private_evidence_without_overwriting(self):
        output = self.root / 'observation.json'
        result = {'scope': 'not a release', 'documents': [{'private': 'fixture'}]}
        argv = ['observe', 'a' * 40, 'b' * 40, '--output', str(output)]
        with mock.patch.object(observer.sys, 'argv', argv), mock.patch.object(observer, 'observe', return_value=(0, result)):
            with contextlib.redirect_stdout(io.StringIO()) as stdout:
                self.assertEqual(observer.main(), 0)
            self.assertNotIn('fixture', stdout.getvalue())
            self.assertEqual(output.stat().st_mode & 0o777, 0o600)
            original = output.read_bytes()
            with self.assertRaises(FileExistsError):
                observer.main()
            self.assertEqual(output.read_bytes(), original)


if __name__ == '__main__':
    unittest.main()
