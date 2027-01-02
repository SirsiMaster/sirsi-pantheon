"""No real process is signalled by these ownership negative controls."""
import importlib.util
import os
from pathlib import Path
import tempfile
import unittest
from unittest import mock

spec = importlib.util.spec_from_file_location('runner', Path(__file__).with_name('admitted-run.py'))
runner = importlib.util.module_from_spec(spec)
spec.loader.exec_module(runner)


class StopOwnership(unittest.TestCase):
    def test_direct_and_wrapped_stops_refuse(self):
        for argv in (["pkill", "-f", "distill.py trainstream"],
                     ["/usr/bin/killall", "Python"], ["/bin/kill", "8578"],
                     ["env", "A=b", "pkill", "-f", "train"],
                     ["bash", "-lc", 'echo ready; pkill -f "distill.py trainstream"'],
                     ["zsh", "-c", "command /bin/kill -TERM 8578"],
                     ["bash", "-c", 'sh -c "pkill -f train"'],
                     ["nohup", "pkill", "train"]):
            with self.subTest(argv=argv), self.assertRaises(runner.Refused):
                runner.require_job_safe_command(argv)

    def test_retiring_one_owned_service_opens_no_stop_front_door(self):
        for argv in (["launchctl", "bootout", "gui/501/com.example.probe"],
                     ["bash", "-c", "launchctl bootout gui/501/com.example.probe"]):
            with self.subTest(argv=argv), self.assertRaises(runner.Refused):
                runner.require_job_safe_command(argv)
        runner.require_job_safe_command(["sirsi", "maat", "repair", "retire-service", "com.example.probe"])

    def test_shell_command_positions_refuse_signals(self):
        for body in ('stop_all(){ kill "$pid"; }', '(kill "$pid")',
                     'if true; then kill "$pid"; fi',
                     'while true; do kill "$pid"; done',
                     'if false; then :; else kill "$pid"; fi',
                     'true && kill "$pid"', 'false || kill "$pid"',
                     'echo ready | kill "$pid"', '! kill "$pid"'):
            with self.subTest(body=body), self.assertRaisesRegex(
                    runner.Refused, 'does not authorize process signals'):
                runner.require_job_safe_command(['bash', '-c', body])

    def test_shell_arguments_and_signal_queries_are_allowed(self):
        for body in ('echo { kill', 'printf "%s" then do else ! kill',
                     'stop_all(){ kill -l; }', 'if true; then echo kill; fi'):
            with self.subTest(body=body):
                runner.require_job_safe_command(['bash', '-c', body])

    def test_reads_models_and_signal_names_are_not_stops(self):
        for argv in (["python", "distill.py", "trainstream"],
                     ["pgrep", "-fl", "train"], ["kill", "-l"],
                     ["echo", "pkill"], ["bash", "-c", 'printf "%s" pkill'],
                     ["env", "A=b", "python", "gen_batch.py"]):
            with self.subTest(argv=argv):
                runner.require_job_safe_command(argv)

    def test_no_registration_reservation_or_spawn_on_refused_stop(self):
        backend = mock.Mock()
        record = {}
        with mock.patch.object(runner.subprocess, 'Popen') as spawn:
            code = runner.supervise(['pkill', '-f', 'train'], 'm5', 'lane',
                                    'thread', 'stop-own-training', 30, backend, record)
        self.assertNotEqual(code, 0)
        backend.registered.assert_not_called()
        backend.reserve.assert_not_called()
        spawn.assert_not_called()

    def test_pretool_front_door_does_not_launder_kill_authority(self):
        for command in (
            '~/.local/bin/sirsi-maat-run --work stop-own-training -- pkill -f train',
            '/Users/a/.local/bin/sirsi-maat-run --work x -- zsh -c \'pkill -f "distill.py trainstream"\'',
            'pkill -f train; echo finished',
        ):
            with self.subTest(command=command), self.assertRaises(runner.Refused):
                runner.check_tool_stop({'tool_input': {'command': command}})

    def test_pretool_registration_and_coordination_stay_available(self):
        for command in ('sirsi thread register --agent lane --json',
                        'sirsi router close item --ack --result handled',
                        'sirsi router task update lane task --status pending',
                        'sirsi router send --from lane --to ra --instructions hi'):
            runner.check_tool_stop({'tool_input': {'command': command}})

    def test_main_refuses_before_executor_registration(self):
        with tempfile.TemporaryDirectory() as folder, \
                mock.patch.dict(os.environ, {'HOME': folder}), \
                mock.patch.object(runner, 'local_resource', return_value='m5'), \
                mock.patch.object(runner, 'Native') as native, \
                mock.patch.object(runner.sys, 'argv', ['runner', '--agent', 'lane',
                     '--register-executor', '--work', 'stop-own-training',
                     '--', 'pkill', '-f', 'train']):
            self.assertEqual(runner.main(), 78)
            native.return_value.register_executor.assert_not_called()
            native.return_value.reserve.assert_not_called()

    def test_service_stop_is_not_laundered_by_compute_admission(self):
        for argv in (['launchctl', 'bootout', 'gui/501/foreign'],
                     ['launchctl', 'kill', 'TERM', 'gui/501/foreign'],
                     ['launchctl', 'kickstart', '-k', 'gui/501/foreign'],
                     ['brew', 'services', 'stop', 'foreign'],
                     ['systemctl', '--user', 'restart', 'foreign']):
            with self.subTest(argv=argv), self.assertRaises(runner.Refused):
                runner.require_job_safe_command(argv)

    def test_service_observation_is_not_a_stop(self):
        for argv in (['launchctl', 'print', 'gui/501/foreign'],
                     ['systemctl', '--user', 'status', 'foreign'],
                     ['brew', 'services', 'list']):
            runner.require_job_safe_command(argv)

    def test_launchctl_allows_only_print_and_list(self):
        for verb in ('submit', 'bootstrap', 'load', 'enable', 'disable', 'kickstart',
                     'start', 'asuser', 'setenv'):
            with self.subTest(verb=verb), self.assertRaises(runner.Refused):
                runner.require_job_safe_command(['launchctl', verb, 'x'])
        for argv in (['launchctl'],
                     ['/bin/launchctl', 'load', 'x.plist'],
                     ['env', 'A=b', 'launchctl', 'submit', '-l', 'x'],
                     ['sh', '-c', 'launchctl bootstrap gui/501 x.plist'],
                     ['bash', '-lc', 'echo a && /bin/launchctl enable gui/501/x'],
                     ['sh', '-c', 'echo a\nlaunchctl load x.plist'],
                     ['sh', '-c', '# note\nif ! launchctl load x; then :; fi'],
                     ['zsh', '-c', 'true\nA=b env launchctl submit -l x'],
                     ['sirsi-maat-run', '--', 'sh', '-c', 'launchctl load x']):
            with self.subTest(argv=argv), self.assertRaises(runner.Refused):
                runner.require_job_safe_command(argv)
        for argv in (['launchctl', 'list'], ['/bin/launchctl', 'print', 'system'],
                     ['sh', '-c', 'launchctl list >/dev/null 2>&1\nlaunchctl print \\\n system'],
                     ['sh', '-c', 'echo launchctl load']):
            with self.subTest(argv=argv):
                runner.require_job_safe_command(argv)

    def test_heredoc_data_is_not_a_launchctl_call(self):
        for body in ("cat > notes <<EOF\nlaunchctl load x.plist\nEOF",
                     "cat <<-\"END\" > notes\n\tlaunchctl bootstrap gui/501 x\n\tEND\nlaunchctl list"):
            with self.subTest(body=body):
                runner.require_job_safe_command(["bash", "-c", body])
        for body in ("bash <<EOF\nlaunchctl load x.plist\nEOF",
                     "cat <<EOF | sh\nlaunchctl load x.plist\nEOF",
                     "cat > notes <<EOF\ntext\nEOF\nlaunchctl load x.plist",
                     "echo \"<<EOF\"\nlaunchctl load x.plist\nEOF",
                     "echo $((1<<n))\nlaunchctl load x.plist"):
            with self.subTest(body=body), self.assertRaises(runner.Refused):
                runner.require_job_safe_command(["bash", "-c", body])

    def test_comments_are_not_launchctl_calls(self):
        for body in ("# don\x27t; launchctl load x\nlaunchctl list",
                     "  # launchctl load x; launchctl bootstrap y\necho ok",
                     "echo ok # it\x27s; launchctl load x\nlaunchctl print system"):
            with self.subTest(body=body):
                runner.require_job_safe_command(["bash", "-c", body])

    def test_file_tools_defer_to_existing_file_guard(self):
        for tool in ('Write', 'Edit', 'NotebookEdit', 'Read'):
            runner.check_tool_stop({'tool_name': tool, 'tool_input': {
                'file_path': '/private/tmp/fixture.txt', 'content': 'pkill is documentation'}})

    def test_shell_tool_without_command_still_refuses(self):
        with self.assertRaises(runner.Refused):
            runner.check_tool_stop({'tool_name': 'Bash', 'tool_input': {}})


if __name__ == '__main__':
    unittest.main()
