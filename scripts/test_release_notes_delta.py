"""Offline Git controls for the release-note successor classifier."""
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

sys.dont_write_bytecode = True
import test_release_train_binding as binding

HELPER = Path(__file__).with_name("release-notes-delta.py")


class NotesDeltaTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}
        self.env.update(GIT_AUTHOR_NAME="Fixture", GIT_AUTHOR_EMAIL="fixture@example.invalid",
                        GIT_COMMITTER_NAME="Fixture", GIT_COMMITTER_EMAIL="fixture@example.invalid")
        self.git("init", "-q")
        self.write("CHANGELOG.md", "before\n")
        self.write("docs/stacklab/pantheon-pt/canon/CHANGELOG.md", "before\n")
        self.write("changelog.d/item.md", "note\n")
        self.write("scripts/build.sh", "build\n")
        self.parent = self.commit("parent")

    def git(self, *args):
        return subprocess.run(["git", *args], cwd=self.root, env=self.env,
                              stdout=subprocess.PIPE, stderr=subprocess.PIPE, check=True).stdout.decode().strip()

    def write(self, path, value):
        file = self.root / path
        file.parent.mkdir(parents=True, exist_ok=True)
        file.write_text(value)

    def commit(self, message):
        self.git("add", "-A")
        self.git("commit", "-qm", message)
        return self.git("rev-parse", "HEAD")

    def notes(self):
        self.write("CHANGELOG.md", "after\n")
        self.write("docs/stacklab/pantheon-pt/canon/CHANGELOG.md", "after\n")
        (self.root / "changelog.d/item.md").unlink()

    def run_classifier(self, parent, candidate):
        return subprocess.run([sys.executable, str(HELPER), parent, candidate], cwd=self.root,
                              env=self.env, text=True, capture_output=True, check=False)

    def test_release_note_successor_is_classified(self):
        self.notes()
        candidate = self.commit("notes")
        result = self.run_classifier(self.parent, candidate)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(json.loads(result.stdout)["removed_fragments"], ["changelog.d/item.md"])
        self.assertEqual(json.loads(result.stdout)["scope"], "git-path-and-mode-only")

    def test_changed_build_input_and_added_fragment_are_refused(self):
        for extra in ("scripts/build.sh", "changelog.d/new.md"):
            with self.subTest(extra=extra):
                self.git("reset", "--hard", "-q", self.parent)
                self.notes()
                self.write(extra, "changed\n")
                result = self.run_classifier(self.parent, self.commit("unexpected"))
                self.assertNotEqual(result.returncode, 0)

    def test_symlink_changelog_is_refused(self):
        self.notes()
        (self.root / "CHANGELOG.md").unlink()
        (self.root / "CHANGELOG.md").symlink_to("scripts/build.sh")
        self.assertNotEqual(self.run_classifier(self.parent, self.commit("symlink")).returncode, 0)

    def test_wrong_parent_and_abbreviation_are_refused(self):
        self.notes()
        candidate = self.commit("notes")
        self.write("scripts/build.sh", "later\n")
        later = self.commit("later")
        self.assertNotEqual(self.run_classifier(self.parent, later).returncode, 0)
        self.assertNotEqual(self.run_classifier(self.parent[:12], candidate).returncode, 0)
        self.assertNotEqual(self.run_classifier(candidate, candidate).returncode, 0)

    def test_missing_canonical_changelog_is_refused(self):
        self.write("CHANGELOG.md", "after\n")
        (self.root / "changelog.d/item.md").unlink()
        self.assertNotEqual(self.run_classifier(self.parent, self.commit("incomplete")).returncode, 0)

    def test_executable_fragment_and_readme_removal_are_refused(self):
        for extra in ("executable", "readme"):
            with self.subTest(extra=extra):
                self.git("reset", "--hard", "-q", self.parent)
                if extra == "executable":
                    (self.root / "changelog.d/item.md").chmod(0o755)
                    baseline = self.commit("executable baseline")
                else:
                    self.write("changelog.d/README.md", "instructions\n")
                    baseline = self.commit("readme baseline")
                self.notes()
                if extra == "readme":
                    (self.root / "changelog.d/README.md").unlink()
                self.assertNotEqual(self.run_classifier(baseline, self.commit("notes")).returncode, 0)

    def test_merge_commit_is_refused(self):
        self.notes()
        candidate = self.commit("notes")
        tree = self.git("rev-parse", candidate + "^{tree}")
        merger = subprocess.run(["git", "commit-tree", tree, "-p", self.parent, "-p", candidate],
                                cwd=self.root, env=self.env, input=b"merge\n",
                                stdout=subprocess.PIPE, stderr=subprocess.PIPE, check=True).stdout.decode().strip()
        self.assertNotEqual(self.run_classifier(self.parent, merger).returncode, 0)

    def test_replacement_object_cannot_hide_code_change(self):
        self.notes()
        self.write("scripts/build.sh", "unreviewed code\n")
        bad = self.commit("bad")
        self.git("reset", "--hard", "-q", self.parent)
        self.notes()
        good = self.commit("good")
        self.git("replace", bad, good)
        # Ordinary Git sees the replacement's clean notes-only tree.
        self.assertNotIn("scripts/build.sh", self.git("diff", "--name-only", self.parent, bad))
        self.assertNotEqual(self.run_classifier(self.parent, bad).returncode, 0)

    def test_grafted_parent_cannot_fake_direct_successor(self):
        self.write("scripts/build.sh", "intermediate\n")
        intermediate = self.commit("intermediate")
        self.notes()
        candidate = self.commit("notes")
        (self.root / ".git/info/grafts").write_text(f"{candidate} {self.parent}\n")
        self.assertEqual(self.git("rev-list", "--parents", "-n", "1", candidate),
                         f"{candidate} {self.parent}")
        self.assertNotEqual(self.run_classifier(self.parent, candidate).returncode, 0)
        self.assertNotEqual(intermediate, self.parent)

    def test_non_metadata_file_type_and_mode_changes_are_refused(self):
        for change in ("mode", "symlink"):
            with self.subTest(change=change):
                self.git("reset", "--hard", "-q", self.parent)
                self.notes()
                target = self.root / "scripts/build.sh"
                if change == "mode":
                    target.chmod(0o755)
                else:
                    target.unlink()
                    target.symlink_to("../CHANGELOG.md")
                self.assertNotEqual(self.run_classifier(self.parent, self.commit(change)).returncode, 0)

    def test_renamed_fragment_and_newline_extra_path_are_refused(self):
        for change in ("rename", "unusual"):
            with self.subTest(change=change):
                self.git("reset", "--hard", "-q", self.parent)
                self.notes()
                if change == "rename":
                    self.write("changelog.d/renamed.md", "note\n")
                else:
                    self.write("odd-\nname", "unexpected\n")
                self.assertNotEqual(self.run_classifier(self.parent, self.commit(change)).returncode, 0)

    def test_non_commit_and_missing_objects_are_refused(self):
        self.notes()
        candidate = self.commit("notes")
        blob = self.git("rev-parse", self.parent + ":CHANGELOG.md")
        self.assertNotEqual(self.run_classifier(blob, candidate).returncode, 0)
        self.assertNotEqual(self.run_classifier("f" * 40, candidate).returncode, 0)

    def test_non_utf8_git_tree_path_is_refused_without_filesystem_filename(self):
        self.notes()
        self.git("add", "-A")
        blob = self.git("rev-parse", self.parent + ":scripts/build.sh")
        subprocess.run(["git", "update-index", "-z", "--index-info"], cwd=self.root, env=self.env,
                       input=b"100644 " + blob.encode("ascii") + b"\todd-\xff\0",
                       stdout=subprocess.PIPE, stderr=subprocess.PIPE, check=True)
        tree = self.git("write-tree")
        candidate = subprocess.run(["git", "commit-tree", tree, "-p", self.parent],
                                   cwd=self.root, env=self.env, input=b"unusual\n", stdout=subprocess.PIPE,
                                   stderr=subprocess.PIPE, check=True).stdout.decode().strip()
        self.assertNotEqual(self.run_classifier(self.parent, candidate).returncode, 0)

    def transition_payload(self, parent, candidate, *, bad_parent=False, bad_candidate=False):
        old = json.loads('[' + binding.push_payload().replace('\n', ',') + ']')
        if bad_parent:
            old[2][0]['workflow_runs'][0]['conclusion'] = 'failure'
        workflows = binding.push_workflows()
        workflows[0]['workflow_runs'] = workflows[0]['workflow_runs'][1:]
        workflows[0]['total_count'] = 2
        checks = [x for x in binding.push_checks() if binding.gate_workflow(x['name']) != binding.CI]
        jobs = binding.jobs_pages(binding.push_workflows())[1:3]
        if bad_candidate:
            workflows[0]['workflow_runs'][0]['conclusion'] = 'failure'
        new = [binding.check_pages(checks), binding.status_pages(), workflows, *jobs]
        old_text = '\n'.join(json.dumps(v).replace(binding.HEAD, parent) for v in old)
        new_text = '\n'.join(json.dumps(v).replace(binding.HEAD, candidate) for v in new)
        return old_text + '\n' + new_text

    def check_transition(self, parent, candidate, payload):
        return subprocess.run([sys.executable, str(HELPER.with_name('release-train-qualify.py')),
                               'checks-notes-transition', parent, candidate], cwd=self.root, env=self.env,
                              input=payload, text=True, capture_output=True, check=False)

    def test_transition_requires_parent_full_ci_and_candidate_docs_checks(self):
        self.notes()
        candidate = self.commit('notes')
        self.assertEqual(self.check_transition(self.parent, candidate,
                         self.transition_payload(self.parent, candidate)).returncode, 0)
        for flags in ({'bad_parent': True}, {'bad_candidate': True}):
            with self.subTest(flags=flags):
                result = self.check_transition(self.parent, candidate,
                         self.transition_payload(self.parent, candidate, **flags))
                self.assertNotEqual(result.returncode, 0)

    def test_transition_rejects_extra_code_even_with_passing_checks(self):
        self.notes()
        self.write('scripts/build.sh', 'different\n')
        candidate = self.commit('code and notes')
        self.assertNotEqual(self.check_transition(self.parent, candidate,
                            self.transition_payload(self.parent, candidate)).returncode, 0)

    def test_transition_rejects_mismatched_run_identity_and_waits_for_pending(self):
        self.notes()
        candidate = self.commit('notes')
        text = self.transition_payload(self.parent, candidate)
        documents = [json.loads(line) for line in text.splitlines()]
        # Parent CI's actual job must belong to the selected parent and attempt.
        documents[3][0][0]['jobs'][0]['head_sha'] = candidate
        bad = '\n'.join(json.dumps(value) for value in documents)
        self.assertNotEqual(self.check_transition(self.parent, candidate, bad).returncode, 0)
        documents = [json.loads(line) for line in text.splitlines()]
        # Candidate's canon workflow is not qualified while still running.
        docs_run = documents[8][0]['workflow_runs'][0]
        docs_run.update(status='in_progress', conclusion=None)
        pending = '\n'.join(json.dumps(value) for value in documents)
        self.assertEqual(self.check_transition(self.parent, candidate, pending).returncode, 2)

    def test_transition_supports_immutable_python_c_invocation(self):
        self.notes()
        candidate = self.commit('notes')
        qualifier = HELPER.with_name('release-train-qualify.py').read_text()
        result = subprocess.run([sys.executable, '-c', qualifier, 'checks-notes-transition', self.parent, candidate],
                                cwd=self.root, env=self.env, input=self.transition_payload(self.parent, candidate),
                                text=True, capture_output=True, check=False)
        self.assertEqual(result.returncode, 0, result.stderr)

    def test_transition_rejects_malformed_names_without_traceback(self):
        self.notes()
        candidate = self.commit('notes')
        text = self.transition_payload(self.parent, candidate)
        for field in ('path', 'name'):
            with self.subTest(field=field):
                documents = [json.loads(line) for line in text.splitlines()]
                if field == 'path':
                    documents[2][0]['workflow_runs'][0]['path'] = []
                else:
                    documents[3][0][0]['jobs'][0]['name'] = []
                result = self.check_transition(self.parent, candidate,
                                               '\n'.join(json.dumps(value) for value in documents))
                self.assertEqual(result.returncode, 1)
                self.assertNotIn('Traceback', result.stderr)

    def test_transition_docs_stubs_cannot_replace_parent_ci(self):
        self.notes()
        candidate = self.commit('notes')
        documents = [json.loads(line) for line in self.transition_payload(self.parent, candidate).splitlines()]
        workflows = documents[2][0]
        workflows['workflow_runs'] = [run for run in workflows['workflow_runs'] if run['path'] != binding.CI]
        workflows['total_count'] -= 1
        # Same-name green checks remain present, but the actual CI workflow is absent.
        result = self.check_transition(self.parent, candidate, '\n'.join(json.dumps(v) for v in documents))
        self.assertEqual(result.returncode, 2)

    def test_parent_docs_job_ids_cannot_stand_in_for_ci_job_ids(self):
        self.notes()
        candidate = self.commit('notes')
        documents = [json.loads(line) for line in self.transition_payload(self.parent, candidate).splitlines()]
        canon_jobs = documents[4][0][0]
        names = {'Test', 'Lint', 'Build (self-hosted, macOS, ARM64, 1.25)'}
        for index, check in enumerate(documents[0][0]['check_runs']):
            if check['name'] not in names:
                continue
            job_id = 1000 + index
            check['details_url'] = f'https://github.com/SirsiMaster/sirsi-pantheon/actions/runs/102/job/{job_id}'
            canon_jobs['jobs'].append({'id': job_id, 'name': check['name'], 'run_id': 102,
                                       'run_attempt': 1, 'head_sha': self.parent,
                                       'status': 'completed', 'conclusion': 'success'})
        canon_jobs['total_count'] = len(canon_jobs['jobs'])
        result = self.check_transition(self.parent, candidate, '\n'.join(json.dumps(v) for v in documents))
        self.assertEqual(result.returncode, 2)


if __name__ == "__main__":
    unittest.main()
