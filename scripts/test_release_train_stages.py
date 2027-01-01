"""Offline stage gating for release-train.sh --stage: fake git, gh, gcloud and sirsi."""

import os
import shutil
import subprocess
import tempfile
import unittest
from pathlib import Path

TRAIN = Path(__file__).with_name("release-train.sh")
MERGE = "c" * 40

# The fake "reviewed" qualifier and observer: check results come from the environment.
QUALIFIER = """
import os, sys
mode = sys.argv[1]
if mode.startswith("select-release"): print("7 " + os.environ["RUN"])
elif mode.startswith("select"): print("1 1 2 1 3 1 4 1")
elif mode == "checks": sys.exit(int(os.environ["PR_CI"]))
elif mode == "checks-push": sys.exit(int(os.environ["MAIN_CI"]))
"""

FAKES = {
    "git": r'''case "$*" in
  "rev-parse --show-toplevel") echo "$FAKE/root" ;;
  "show a"*qualify.py) cat "$FAKE/qualifier" ;;
  "show a"*observe.py) echo "print(1)" ;;
  "show "*) cat "$FAKE/root/${2#*:}" ;;
  "rev-parse "*"^{tree}") echo tree ;;
  "rev-parse "*) printf 'b%.0s' {1..40} ;;
  "rev-list "*) echo "head base" ;;
  "log "*) echo "release: prepare Pantheon v1.2.3" ;;
  "diff "*) printf '%s\n' VERSION ${EXTRA_PATH:-} ;;
  "ls-remote "*) [ -z "$TAGGED" ] || printf '%s\trefs/tags/v1.2.3^{}\n' "$TAGGED" ;;
  "worktree add "*) mkdir -p "$5" && cp -R "$FAKE/root/scripts" "$5/" ;;
  "tag "*|"push "*) echo "git $1" >> "$FAKE/writes" ;;
  "fetch "*|"merge-base "*) ;;
  *) echo "unexpected git $*" >&2; exit 90 ;;
esac''',
    "gh": r'''case "$*" in
  "pr list "*) [ "$PR" = none ] || echo "42 $PR $(printf 'a%.0s' {1..40})" ;;
  "pr merge "*) echo "gh merge" >> "$FAKE/writes" ;;
  "pr view "*headRefOid*) printf 'a%.0s' {1..40} ;;
  "pr view "*mergeStateStatus*) echo CLEAN ;;
  "pr view "*mergeCommit*) printf 'c%.0s' {1..40} ;;
  "pr view "*state*) echo MERGED ;;
  api*) echo "[]" ;;
  *) echo "unexpected gh $*" >&2; exit 90 ;;
esac''',
    "gcloud": r'''case "$*" in *release-sha*) echo "$LABEL" ;; *) echo image ;; esac''',
    "sirsi": 'echo "sirsi receipt" >> "$FAKE/writes"',
    "go": ":",
}


class StageGating(unittest.TestCase):
    def run_stage(self, stage, *flags, **state):
        with tempfile.TemporaryDirectory() as directory:
            fake = Path(directory)
            scripts = fake / "root/scripts"
            (scripts / "router-service").mkdir(parents=True)
            (fake / "bin").mkdir()
            for name in ("release-train.sh", "release-train-qualify.py", "release-gh-observe.py"):
                shutil.copy(TRAIN.with_name(name), scripts / name)
            (scripts / "release-prime-modcache.sh").write_text(":\n")
            (scripts / "router-service/traffic-target.sh").write_text("echo sirsi-router-old\n")
            (scripts / "router-service/stage.sh").write_text(
                'echo "stage.sh $*" >> "$FAKE/writes"; echo PREV=old; echo NEW=new\n')
            (scripts / "router-service/rollback-serving.sh").write_text('echo rollback >> "$FAKE/writes"\n')
            (fake / "qualifier").write_text(QUALIFIER)
            for name, body in FAKES.items():
                (fake / "bin" / name).write_text("#!/bin/bash\n" + body + "\n")
                (fake / "bin" / name).chmod(0o755)
            env = dict(os.environ, PATH=f"{fake}/bin:{os.environ['PATH']}", FAKE=str(fake), TMPDIR=directory,
                       PR="none", PR_CI="0", MAIN_CI="0", TAGGED="", LABEL="", RUN="completed success")
            env.update(state)
            result = subprocess.run(["bash", str(scripts / "release-train.sh"), "1.2.3", "--stage", stage, *flags],
                                    env=env, cwd=fake / "root", text=True, capture_output=True, timeout=30)
            writes = fake / "writes"
            return result, writes.read_text().splitlines() if writes.exists() else []

    def expect(self, code, text, writes, stage, *flags, **state):
        with self.subTest(stage=stage, flags=flags, **state):
            result, got = self.run_stage(stage, *flags, **state)
            output = result.stdout + result.stderr
            self.assertEqual(result.returncode, code, output)
            self.assertIn(text, output)
            self.assertEqual([line.split(" release-sha")[0] for line in got], writes, output)

    def test_without_a_release_pr_later_stages_refuse(self):
        for stage in ("pr-ci", "merge", "main-ci", "deploy", "tag", "publish", "cask"):
            self.expect(1, "stage prepare is not done", [], stage, "--deploy-service")

    def test_prepare_rerun_is_done(self):
        self.expect(0, "stage prepare: done", [], "prepare", PR="OPEN")

    def test_open_pr(self):
        self.expect(75, "NOT YET", [], "pr-ci", PR="OPEN", PR_CI="2")
        self.expect(75, "NOT YET", [], "merge", PR="OPEN", PR_CI="2")
        self.expect(1, "checks failed", [], "merge", PR="OPEN", PR_CI="1")
        self.expect(0, "stage pr-ci: done", [], "pr-ci", PR="OPEN")
        self.expect(0, "stage merge: done", ["gh merge"], "merge", PR="OPEN")
        self.expect(1, "stage merge is not done", [], "main-ci", PR="OPEN")
        self.expect(1, "stage merge is not done", [], "tag", PR="OPEN")
        self.expect(1, "more than release notes", [], "merge", PR="OPEN", EXTRA_PATH="scripts/x.sh")

    def test_merged_pr(self):
        self.expect(0, "stage merge: done", [], "merge", PR="MERGED")
        self.expect(75, "NOT YET", [], "main-ci", PR="MERGED", MAIN_CI="2")
        self.expect(75, "NOT YET", [], "tag", PR="MERGED", MAIN_CI="2")
        self.expect(0, "stage main-ci: done", [], "main-ci", PR="MERGED")
        self.expect(1, "stage tag is not done", [], "publish", PR="MERGED")

    def test_deploy_and_tag(self):
        flag = "--deploy-service"
        self.expect(2, "needs --deploy-service", [], "deploy", PR="MERGED")
        self.expect(1, "stage deploy is not done", [], "tag", flag, PR="MERGED")
        self.expect(0, "stage deploy: done", ["stage.sh --update-labels", "sirsi receipt"], "deploy", flag, PR="MERGED")
        self.expect(0, "stage deploy: done", [], "deploy", flag, PR="MERGED", LABEL=MERGE)
        self.expect(0, "stage tag: done", ["git tag", "git push"], "tag", flag, PR="MERGED", LABEL=MERGE)
        self.expect(0, "stage tag: done", ["git tag", "git push"], "tag", PR="MERGED")

    def test_tagged(self):
        self.expect(0, "stage tag: done", [], "tag", PR="MERGED", TAGGED=MERGE)
        self.expect(1, "not the release merge", [], "tag", PR="MERGED", TAGGED="d" * 40)
        self.expect(75, "NOT YET", [], "publish", PR="MERGED", TAGGED=MERGE, RUN="in_progress -")
        self.expect(75, "NOT YET", [], "cask", PR="MERGED", TAGGED=MERGE, RUN="queued -")
        self.expect(1, "completed failure", [], "publish", PR="MERGED", TAGGED=MERGE, RUN="completed failure")
        self.expect(0, "stage publish: done", [], "publish", PR="MERGED", TAGGED=MERGE)

    def test_unknown_stage(self):
        self.expect(2, "unknown stage", [], "nope")


if __name__ == "__main__":
    unittest.main()
