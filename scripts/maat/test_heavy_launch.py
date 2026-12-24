"""Classify inert command text only; never spawn the commands under test."""
import importlib.util
import unittest
from pathlib import Path

spec = importlib.util.spec_from_file_location('heavy_launch', Path(__file__).with_name('heavy-launch.py'))
gate = importlib.util.module_from_spec(spec)
spec.loader.exec_module(gate)


class ShellWhitespaceTests(unittest.TestCase):
    front = '~/.local/bin/sirsi-maat-run --agent claude-m5-compasspoint --register-executor --work proof --cpu-cores 1 --timeout 90 -- /usr/bin/true'
    registration = '~/.local/bin/sirsi thread register --agent claude-m5-compasspoint --surface claude --repo /Users/thekryptodragon/Development/compasspoint --json'

    def denied(self, command, **fields):
        return gate.denial({'tool_name': 'Bash', 'tool_input': {'command': command, **fields}})

    def test_foreground_frontdoor_outer_whitespace(self):
        for padding in ['', '\n', '\t ', '\n\n']:
            with self.subTest(padding=repr(padding)):
                self.assertIsNone(self.denied(padding + self.front + padding))

    def test_registration_and_source_reads_outer_whitespace(self):
        for command in [self.registration, 'git status --short', 'git log -1', 'cat README.md']:
            for padding in ['', '\n', '\t ', '\n\n']:
                with self.subTest(command=command, padding=repr(padding)):
                    self.assertIsNone(self.denied(padding + command + padding))

    def test_background_frontdoor_stays_refused(self):
        self.assertIsNotNone(self.denied(self.front + '\n', run_in_background=True))

    def test_frontdoor_followed_by_command_stays_refused(self):
        for suffix in ['\npython3 workload.py', '; python3 workload.py', ' && python3 workload.py', ' &', ' | cat', ';']:
            with self.subTest(suffix=suffix):
                self.assertIsNotNone(self.denied(self.front + suffix + '\n'))

    def test_direct_workload_stays_refused(self):
        for command in ['python3 workload.py\n', 'go test ./...\n', self.registration + '\npython3 workload.py']:
            with self.subTest(command=command):
                self.assertIsNotNone(self.denied(command))

    def test_substitution_and_expansion_stay_refused(self):
        for value in ['$(python3 workload.py)', '`python3 workload.py`', '$UNTRUSTED']:
            with self.subTest(value=value):
                self.assertIsNotNone(self.denied(self.front + ' ' + value + '\n'))

    def test_multiline_coordination_remains_classified(self):
        self.assertIsNone(self.denied(self.registration + '\ngit status --short'))

    def test_empty_input_refused(self):
        self.assertIsNotNone(self.denied(' \n\t'))

    def test_worker_bootstrap_diagnostic_names_actual_executor_not_controller(self):
        reason = self.denied('python3 workload.py')
        self.assertIn('--register-executor', reason)
        self.assertIn("job's actual local runtime", reason)
        self.assertIn('standalone canonical CLI', reason)
        self.assertNotIn('--thread <own-thread>', reason)

    def test_actual_compasspoint_envelope_still_refused_atomic_read_allowed(self):
        self.assertIsNotNone(self.denied('which sirsi 2>/dev/null; echo "---"; sirsi router pull claude-m5-compasspoint 2>&1 | head -100'))
        self.assertIsNone(self.denied(str(gate.CLI) + ' router pull claude-m5-compasspoint'))
        self.assertIsNone(self.denied(self.front))

    def test_compasspoint_prompts_scope_owner_task_dispatcher_and_compute_wrapper(self):
        import json
        root = Path(__file__).resolve().parents[2]
        registry = json.loads((root / '.agents/idea-router/agents.json').read_text())
        prompts = {
            agent: registry['agents'][agent]['consumer']['prompt']
            for agent in ['claude-m5-compasspoint', 'codex-compasspoint-contract']
        }
        coordination = (
            'Register the actual session and perform router/task coordination with '
            'standalone installed CLI calls outside the compute wrapper.'
        )
        source_read = (
            'Read Thoth/canon with standalone permitted source-read commands outside '
            'the compute wrapper.'
        )
        dispatcher = (
            "The dispatcher binding is {{thread}}; it identifies the wake controller, "
            "not this child's actual PID or a new runtime to adopt."
        )
        payload = (
            '~/.local/bin/sirsi-maat-run --agent {{agent}} --register-executor '
            '--work <exact-work> --timeout 300 -- <program> <args>'
        )
        for agent, prompt in prompts.items():
            with self.subTest(agent=agent):
                self.assertIn(dispatcher, prompt)
                self.assertIn(source_read, prompt)
                expected_payload = payload.replace("--timeout 300", "--timeout 7200") if agent == "claude-m5-compasspoint" else payload
                self.assertIn(expected_payload, prompt)
                self.assertNotIn('your worker thread is {{thread}}', prompt)
                self.assertIn('No account/security changes', prompt)
        # codex-compasspoint-contract: the old rule, unchanged.
        codex = prompts['codex-compasspoint-contract']
        self.assertIn(coordination, codex)
        self.assertIn('Never pass the dispatcher binding as --thread.', codex)
        self.assertNotIn('--thread {{thread}}', codex)
        # claude-m5-compasspoint: a `claude --print` child cannot register a thread
        # (ephemeralWorkerSkip), its router session is already bound to {{thread}}
        # (bindConsumerThread), so only the router task claim may use it. This reverses
        # part of #1246 for this one lane.
        claude = prompts['claude-m5-compasspoint']
        self.assertNotIn('Never pass the dispatcher binding as --thread.', claude)
        self.assertNotIn(coordination, claude)
        self.assertIn('Never pass the dispatcher binding to sirsi-maat-run; payload jobs use --register-executor.', claude)
        self.assertIn('Router task claims are the one exception', claude)
        self.assertIn('so claim with --thread {{thread}}.', claude)
        self.assertIn('task claim-id {{agent}} <exact-task-id> --worker {{agent}} --thread {{thread}}', claude)
        self.assertEqual(claude.count('--thread {{thread}}'), 2)
        self.assertNotIn('task claim {{agent}} --worker {{agent}} --thread {{thread}}', claude)
        self.assertIn('task show {{agent}} <exact-task-id>', claude)
        self.assertNotIn('task list {{agent}} --json', claude)
        self.assertIn('task why {{agent}} <exact-task-id> --json', claude)
        import re
        for sentence in re.split(r'(?<=[.;])\s', claude):
            if 'sirsi-maat-run' in sentence:
                self.assertNotIn('{{thread}}', sentence.replace(dispatcher, '').replace(
                    'Never pass the dispatcher binding to sirsi-maat-run', ''))
        codex_prompt = prompts['codex-compasspoint-contract']
        self.assertIn('Local payload work still uses ~/.local/bin/sirsi-maat-run.', codex_prompt)
        for native_fact in (
            '~/.local/bin/sirsi-fabric-run m1|m5|studio --work <own-work> '
            '--cpu-cores <needed> --timeout <seconds> -- <argv>',
            'only through the runtime-provided scoped SOCKS proxy',
            'Existing host pins and public-key authentication remain mandatory',
        ):
            self.assertIn(native_fact, codex_prompt)
        self.assertIn('already-authorized', prompts['claude-m5-compasspoint'])

    def test_selected_task_control_calls_are_not_payload_identity_grants(self):
        # Classify inert command strings only; actual service authorization/fences remain separate.
        for call in (
            ' router task list claude-m5-compasspoint --json',
            ' router task show claude-m5-compasspoint synthetic-task --json',
            ' router task why claude-m5-compasspoint synthetic-task --json',
            ' router task claim-id claude-m5-compasspoint synthetic-task --worker claude-m5-compasspoint --thread thr-synthetic-controller',
        ):
            with self.subTest(call=call):
                self.assertIsNone(self.denied(str(gate.CLI) + call))
        # A coordination verb does not admit an appended workload or background payload.
        self.assertIsNotNone(self.denied(str(gate.CLI) + ' router task list claude-m5-compasspoint --json; python3 workload.py'))
        self.assertIsNotNone(self.denied(self.front, run_in_background=True))

    def test_exact_compasspoint_null_stderr_source_read(self):
        command = 'cat /Users/thekryptodragon/Development/compasspoint/.thoth/memory.yaml 2>/dev/null | head -150'
        self.assertIsNone(self.denied(command))
        self.assertIsNone(self.denied(command + '\n'))

    def test_null_stderr_does_not_admit_workloads_or_extra_commands(self):
        for command in ['python3 workload.py 2>/dev/null',
                        'cat README.md 2>/dev/null | python3 workload.py',
                        'cat README.md 2>/dev/null; python3 workload.py',
                        self.front + ' 2>/dev/null']:
            with self.subTest(command=command):
                self.assertIsNotNone(self.denied(command))

    def test_other_redirections_remain_refused(self):
        for suffix in ['2>/tmp/output', '>/dev/null', '2>>/dev/null', '2>&1', '2>/dev/null > /tmp/output']:
            with self.subTest(suffix=suffix):
                self.assertIsNotNone(self.denied('cat README.md ' + suffix))

    def test_io_number_adjacency_does_not_change_executable(self):
        for command in ['2 > /dev/null cat README.md',
                        "'2' > /dev/null cat README.md",
                        '"2">/dev/null cat README.md',
                        '""2>/dev/null cat README.md',
                        r'\2>/dev/null cat README.md',
                        'cat README.md 2 > /dev/null',
                        'cat README.md 2>/dev/null\r',
                        'cat README.md 2>/dev/null\r cat README.md']:
            with self.subTest(command=command):
                self.assertIsNotNone(self.denied(command))

    def test_literal_unquoted_null_stderr_preserves_read_argv(self):
        for command in ['cat README.md 2>/dev/null',
                        'cat README.md 2> /dev/null',
                        '2>/dev/null cat README.md']:
            with self.subTest(command=command):
                self.assertIsNone(self.denied(command))
                self.assertEqual(gate.words(gate.read_null_stderr(command)), ['cat', 'README.md'])

    def test_unquoted_carriage_return_never_rewrites_command_identity(self):
        for command in ['\rcat README.md', 'cat\r README.md',
                        self.front + '\r\n', 'cat README.md\r\n',
                        '\rcat README.md 2>/dev/null']:
            with self.subTest(command=repr(command)):
                self.assertIsNotNone(self.denied(command))
        self.assertIsNone(self.denied("cat 'name\rwith-data'"))
    # Decision table frozen from origin/main before the message change: the hint
    # may only change the text, never allow/deny. True = allowed. Second field
    # says whether the refusal text must carry the shell-syntax hint.
    DECISIONS = [
        ('sirsi router pull X', True, False),
        ('sirsi router acknowledge 1', True, False),
        ('sirsi router pull X | head -50', True, False),
        ('sirsi router pull X 2>/dev/null | head -50', True, False),
        ('sirsi router pull X && sirsi router show 1', True, False),
        (front, True, False),
        ('sirsi router pull SECRETWORD 2>&1 | head -50', False, True),
        ('sirsi router pull X > /tmp/o', False, True),
        ('sirsi router pull X || true', False, True),
        ('sirsi router pull X &', False, True),
        ('sirsi router pull X < /dev/null', False, True),
        ('sirsi router pull $(echo X)', True, False),
        ('sirsi router pull $(go SECRETWORD)', False, True),
        ('sirsi router pull `date`', False, True),
        (front + ' 2>&1 | head -40', False, True),
        (front + ' && true', False, True),
        (front + ' $HOME', False, True),
        ('cat <<EOF\nx\nEOF', False, True),
        ('go build ./...', False, False),
        ('go build 2>&1 | head', False, False),
        ('python3 SECRETWORD.py | cat', False, False),
    ]

    def test_syntax_hint_never_changes_a_decision_and_never_echoes_the_command(self):
        for command, allowed, hinted in self.DECISIONS:
            with self.subTest(command=command):
                reason = self.denied(command)
                self.assertEqual(reason is None, allowed)
                if reason is None:
                    continue
                self.assertTrue(reason.startswith(gate.REASON))
                self.assertEqual(gate.SYNTAX_HINT in reason, hinted)
                self.assertNotIn('SECRETWORD', reason)
                self.assertNotIn('/tmp/o', reason)
        self.assertIn('single command with no pipes or redirects', gate.SYNTAX_HINT)
        self.assertIn('Write tool', gate.SYNTAX_HINT)
        self.assertIn('sirsi-maat-run', gate.SYNTAX_HINT)
        # Background refusal is not a syntax problem.
        self.assertNotIn(gate.SYNTAX_HINT, self.denied(self.front, run_in_background=True))


if __name__ == '__main__':
    unittest.main()
