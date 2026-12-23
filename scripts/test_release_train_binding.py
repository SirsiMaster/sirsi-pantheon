"""Offline CLI contract tests for release-train qualification."""
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest


HELPER = Path(__file__).with_name("release-train-qualify.py")
HEAD = "a" * 40
BASE = "b" * 40
PR = "42"
CI = ".github/workflows/ci.yml"
CANON = ".github/workflows/docs-canon-check.yml"
SECRETS = ".github/workflows/gitleaks.yml"
BINDING = ".github/workflows/binding-hold.yml"
GATES = ("Test", "Lint", "Build (self-hosted, macOS, ARM64, 1.25)",
         "Secrets Scan (gitleaks)", "Canon + ADR-INDEX guard",
         "Classify complete changed-path set", "binding-hold", "Test go (maat)",
         "Test go (cmd-sirsi)", "Test go (routerstore)", "Test go (rest)", "Test extras")
WORKFLOW_IDS = {CI: 101, CANON: 102, SECRETS: 103, BINDING: 104}


def gate_workflow(name):
    return {"Secrets Scan (gitleaks)": SECRETS, "Canon + ADR-INDEX guard": CANON,
            "Classify complete changed-path set": CANON, "binding-hold": BINDING}.get(name, CI)


def passing_gates():
    return [{"id": i, "name": name, "head_sha": HEAD, "status": "completed",
             "conclusion": "success", "app": {"slug": "github-actions"},
             "details_url": f"https://github.com/SirsiMaster/sirsi-pantheon/actions/runs/{WORKFLOW_IDS[gate_workflow(name)]}/job/{i}"}
            for i, name in enumerate(GATES, 1)]


def check_pages(runs):
    return [{"total_count": len(runs), "check_runs": runs}]


def status_pages(statuses=(), head=HEAD):
    return [{"sha": head, "total_count": len(statuses), "statuses": list(statuses)}]


def workflow_pages():
    runs = [{"id": run_id, "path": path, "head_sha": HEAD, "event": "pull_request",
             "status": "completed", "conclusion": "success", "run_number": 1, "run_attempt": 1,
             "created_at": "2026-12-16T00:00:00Z", "updated_at": "2026-12-16T00:01:00Z",
             "pull_requests": [{"number": int(PR), "head": {"sha": HEAD},
                                "base": {"sha": BASE, "ref": "main"}}]}
            for path, run_id in WORKFLOW_IDS.items()]
    return [{"total_count": len(runs), "workflow_runs": runs}]


def jobs_pages(workflows=None):
    workflows = workflow_pages() if workflows is None else workflows
    by_path = {run["path"]: run for page in workflows for run in page.get("workflow_runs", [])}
    result = []
    for path, run_id in WORKFLOW_IDS.items():
        attempt = by_path.get(path, {}).get("run_attempt", 1)
        jobs = [{"id": run["id"], "name": run["name"], "run_id": run_id,
                 "run_attempt": attempt, "head_sha": HEAD, "status": "completed",
                 "conclusion": "success"}
                for run in passing_gates() if gate_workflow(run["name"]) == path]
        result.append([[{"total_count": len(jobs), "jobs": [dict(job) for job in jobs]}]
                       for _ in range(attempt)])
        for number, pages in enumerate(result[-1], 1):
            for job in pages[0]["jobs"]:
                job["run_attempt"] = number
    return result


def payload(checks, statuses=None, workflows=None, jobs=None):
    return "\n".join(json.dumps(part) for part in
                     (checks, status_pages() if statuses is None else statuses,
                      workflow_pages() if workflows is None else workflows,
                      *(jobs_pages(workflows) if jobs is None else jobs)))


def run_helper(*args, stdin=""):
    return subprocess.run([sys.executable, str(HELPER), *args], input=stdin,
                          text=True, capture_output=True, check=False)


class VersionJSONTests(unittest.TestCase):
    version = "v0.24.186"

    def fixture(self):
        return {"binary": "sirsi", "product": "Sirsi Pantheon", "version": self.version,
                "commit": HEAD, "dirty": False, "date": "2026-12-16T00:00:00Z",
                "path": "/fixture/sirsi", "go": "go1.26.2", "router_schema_max": 30,
                "modules": {name: "v1.0.0" for name in
                            ("ra", "net", "thoth", "maat", "isis", "seshat", "anubis", "seba", "osiris")}}

    def check(self, raw, expected=1, version=None, commit=HEAD):
        result = run_helper("verify-version-json", self.version if version is None else version,
                            commit, stdin=raw)
        self.assertEqual(result.returncode, expected, result.stderr)
        self.assertEqual(result.stdout, "")

    def test_exact_full_contract_and_darwin_extension(self):
        obj = self.fixture()
        self.check(json.dumps(obj), 0)
        obj["local_admission_schema"] = "sirsi.maat.local-execution.v1"
        self.check(json.dumps(obj) + "\n", 0)
        obj["commit"] = "c" * 64
        self.check(json.dumps(obj), 0, commit="c" * 64)

    def test_wrong_identity_and_incomplete_fields_fail(self):
        for key, value in (("version", "v0.24.186-extra"), ("version", "0.24.186"),
                           ("commit", HEAD[:7]), ("commit", HEAD + "0"), ("commit", "b" * 40),
                           ("dirty", True), ("dirty", 0), ("binary", "sirsi-agent"),
                           ("product", "Sirsi")):
            with self.subTest(key=key, value=value):
                obj = self.fixture()
                obj[key] = value
                self.check(json.dumps(obj))
        for key in ("binary", "product", "version", "commit", "dirty"):
            with self.subTest(missing=key):
                obj = self.fixture()
                del obj[key]
                self.check(json.dumps(obj))
        obj = self.fixture()
        obj["extra"] = "unexpected"
        self.check(json.dumps(obj), 0)
        obj = self.fixture()
        obj["modules"]["other"] = "v1"
        self.check(json.dumps(obj), 0)
        self.check(json.dumps({k: obj[k] for k in ("binary", "product", "version", "commit", "dirty")}), 0)

    def test_malformed_duplicate_extra_documents_and_invalid_requests_fail(self):
        raw = json.dumps(self.fixture())
        for value in ("", "{}", "[]", raw[:-1], raw + " {}", raw + "x",
                      raw[:-1] + ', "dirty": false}', raw[:-1] + ', "extra": NaN}',
                      raw.replace('"ra": "v1.0.0"', '"ra": "v1.0.0", "ra": "v1.0.0"')):
            with self.subTest(raw=value):
                self.check(value)
        for requested in ("0.24.186", "v0.24.186.1", "v00.24.186", "v0.24.186\n"):
            self.check(raw, version=requested)
        for commit in (HEAD[:7], HEAD.upper(), HEAD + "0", ""):
            self.check(raw, commit=commit)

    def test_in_memory_python_c_entrypoint(self):
        result = subprocess.run([sys.executable, "-B", "-c", HELPER.read_text(),
                                 "verify-version-json", self.version, HEAD],
                                input=json.dumps(self.fixture()), text=True, capture_output=True)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout, "")


class ChecksTests(unittest.TestCase):
    def check_payload(self, checks, expected, *, statuses=None, workflows=None):
        result = run_helper("checks", HEAD, PR, BASE, stdin=payload(checks, statuses, workflows))
        self.assertEqual(result.returncode, expected, (checks, statuses, workflows, result.stderr))

    def test_passing_checks(self):
        runs = passing_gates()
        optional = {**runs[0], "id": 99, "name": "Optional", "conclusion": "skipped"}
        for pages in (check_pages(runs), check_pages(runs + [optional]),
                      [{"total_count": len(runs), "check_runs": runs[:5]},
                       {"total_count": len(runs), "check_runs": runs[5:]}]):
            with self.subTest(pages=pages):
                self.check_payload(pages, 0)

    def test_partial_passing_checks_are_pending(self):
        for missing in GATES:
            with self.subTest(missing=missing):
                self.check_payload(check_pages([r for r in passing_gates() if r["name"] != missing]), 2)
        self.check_payload(check_pages([]), 2)

    def test_pending_gate(self):
        runs = passing_gates()
        runs[0].update(status="in_progress", conclusion=None)
        self.check_payload(check_pages(runs), 2)

    def test_rejected_checks(self):
        for changes in ({"conclusion": "failure"}, {"conclusion": "cancelled"},
                        {"conclusion": "skipped"}, {"head_sha": "c" * 40},
                        {"app": {"slug": "other-app"}}, {"id": None},
                        {"status": "completed", "conclusion": None}):
            runs = passing_gates()
            runs[0].update(changes)
            with self.subTest(changes=changes):
                self.check_payload(check_pages(runs), 1)
        runs = passing_gates()
        runs[1]["id"] = runs[0]["id"]
        for pages in (check_pages(runs), [], {}, None, ["bad"], [{"total_count": 1}]):
            with self.subTest(pages=pages):
                self.check_payload(pages, 1)
        self.check_payload([{"total_count": 99, "check_runs": runs}], 2)

    def test_workflow_identity_and_collision(self):
        for changes in ({"head_sha": "c" * 40}, {"event": "push"},
                        {"pull_requests": [{"number": int(PR), "head": {"sha": HEAD}, "base": {"sha": "c" * 40, "ref": "main"}}]},
                        {"conclusion": "failure"}):
            pages = workflow_pages()
            pages[0]["workflow_runs"][0].update(changes)
            with self.subTest(changes=changes):
                self.check_payload(check_pages(passing_gates()), 1, workflows=pages)
        pages = workflow_pages()
        pages[0]["workflow_runs"][0]["pull_requests"][0]["number"] = 43
        self.check_payload(check_pages(passing_gates()), 2, workflows=pages)
        for run_id in (103, 999):
            runs = passing_gates()
            runs[0]["details_url"] = f"https://github.com/SirsiMaster/sirsi-pantheon/actions/runs/{run_id}/job/1"
            with self.subTest(run_id=run_id):
                self.check_payload(check_pages(runs), 2)

    def test_partial_and_full_rerun_attempt_history(self):
        workflows = workflow_pages()
        workflows[0]["workflow_runs"][0]["run_attempt"] = 2
        jobs = jobs_pages(workflows)
        first = jobs[0][0][0]["jobs"]
        newer = {**first[0], "id": 201, "run_attempt": 2}
        jobs[0][1] = [{"total_count": 1, "jobs": [newer]}]
        checks = passing_gates()
        checks[0]["details_url"] = checks[0]["details_url"].rsplit("/", 1)[0] + "/201"

        def check(expected, checks=checks, jobs=jobs):
            result = run_helper("checks", HEAD, PR, BASE,
                                stdin=payload(check_pages(checks), workflows=workflows, jobs=jobs))
            self.assertEqual(result.returncode, expected, result.stderr)

        check(0)  # Other required jobs are retained from attempt 1.
        for status, conclusion, expected in (("completed", "failure", 1), ("in_progress", None, 2)):
            altered = json.loads(json.dumps(jobs))
            altered[0][1][0]["jobs"][0].update(status=status, conclusion=conclusion)
            altered_checks = json.loads(json.dumps(checks))
            altered_checks[0].update(status=status, conclusion=conclusion)
            with self.subTest(status=status, conclusion=conclusion):
                check(expected, altered_checks, altered)
        stale = passing_gates()  # Attempt 1's success must not mask attempt 2.
        self.assertNotEqual(run_helper("checks", HEAD, PR, BASE,
                            stdin=payload(check_pages(stale), workflows=workflows, jobs=jobs)).returncode, 0)
        empty_latest = json.loads(json.dumps(jobs))
        empty_latest[0][1] = [{"total_count": 0, "jobs": []}]
        self.assertEqual(run_helper("checks", HEAD, PR, BASE,
                         stdin=payload(check_pages(stale), workflows=workflows, jobs=empty_latest)).returncode, 2)
        for missing in (0, 1):
            altered = json.loads(json.dumps(jobs))
            del altered[0][missing]
            with self.subTest(missing_attempt=missing + 1):
                self.assertNotEqual(run_helper("checks", HEAD, PR, BASE,
                                    stdin=payload(check_pages(checks), workflows=workflows, jobs=altered)).returncode, 0)
        for field, value in (("run_id", 999), ("run_attempt", 1), ("id", 999)):
            altered = json.loads(json.dumps(jobs))
            altered[0][1][0]["jobs"][0][field] = value
            with self.subTest(field=field):
                self.assertNotEqual(run_helper("checks", HEAD, PR, BASE,
                                    stdin=payload(check_pages(checks), workflows=workflows, jobs=altered)).returncode, 0)
        full = json.loads(json.dumps(jobs))
        full[0][1][0]["jobs"] = [{**j, "id": j["id"] + 200, "run_attempt": 2} for j in first]
        full[0][1][0]["total_count"] = len(first)
        full_checks = passing_gates()
        for run in full_checks:
            if gate_workflow(run["name"]) == CI:
                run["details_url"] = run["details_url"].rsplit("/", 1)[0] + "/" + str(run["id"] + 200)
        check(0, full_checks, full)

    def test_optional_swift_job_uses_latest_attempt_without_requiring_history(self):
        # Historical CI has no Swift job and remains qualified as configured.
        self.assertEqual(run_helper("checks", HEAD, PR, BASE,
                         stdin=payload(check_pages(passing_gates()))).returncode, 0)
        workflows = workflow_pages()
        workflows[0]["workflow_runs"][0]["run_attempt"] = 2
        jobs = jobs_pages(workflows)
        old = {"id": 900, "name": "Test Swift (hosted macOS)", "run_id": 101,
               "run_attempt": 1, "head_sha": HEAD, "status": "completed", "conclusion": "failure"}
        new = {**old, "id": 901, "run_attempt": 2, "conclusion": "success"}
        jobs[0][0][0]["jobs"].append(old)
        jobs[0][0][0]["total_count"] += 1
        jobs[0][1] = [{"total_count": 1, "jobs": [new]}]
        def check_run(job, check_id):
            return {"id": check_id, "name": job["name"], "head_sha": HEAD,
                    "status": job["status"], "conclusion": job["conclusion"],
                    "app": {"slug": "github-actions"},
                    "details_url": f"https://github.com/SirsiMaster/sirsi-pantheon/actions/runs/101/job/{job['id']}"}
        checks = passing_gates() + [check_run(old, 900), check_run(new, 901)]
        def check(expected, check_values=checks, job_values=jobs):
            result = run_helper("checks", HEAD, PR, BASE,
                                stdin=payload(check_pages(check_values), workflows=workflows, jobs=job_values))
            self.assertEqual(result.returncode, expected, result.stderr)
        check(0)
        for status, conclusion, expected in (("completed", "failure", 1), ("in_progress", None, 2)):
            altered = json.loads(json.dumps(jobs))
            altered[0][1][0]["jobs"][0].update(status=status, conclusion=conclusion)
            altered_checks = json.loads(json.dumps(checks))
            altered_checks[-1].update(status=status, conclusion=conclusion)
            with self.subTest(status=status):
                check(expected, altered_checks, altered)
        check(2, checks[:-1], jobs)  # A successful job needs its matching check.

    def test_attempt_jobs_metadata_and_selection(self):
        selection = run_helper("select", HEAD, PR, BASE, stdin=json.dumps(workflow_pages()))
        self.assertEqual(selection.returncode, 0, selection.stderr)
        self.assertEqual(selection.stdout.split(), ["101", "1", "102", "1", "103", "1", "104", "1"])
        for changes in ({"run_id": 999}, {"run_attempt": 2}, {"head_sha": "c" * 40}, {"id": None}):
            jobs = jobs_pages()
            jobs[0][0][0]["jobs"][0].update(changes)
            with self.subTest(changes=changes):
                result = run_helper("checks", HEAD, PR, BASE,
                                    stdin=payload(check_pages(passing_gates()), jobs=jobs))
                self.assertEqual(result.returncode, 1)

    def test_pending_and_missing_workflows(self):
        pages = workflow_pages()
        pages[0]["workflow_runs"][0].update(status="in_progress", conclusion=None)
        self.check_payload(check_pages(passing_gates()), 2, workflows=pages)
        pages = workflow_pages()
        pages[0]["workflow_runs"].pop()
        pages[0]["total_count"] -= 1
        self.check_payload(check_pages(passing_gates()), 2, workflows=pages)

    def test_newer_failing_workflow_cannot_be_masked_by_old_success(self):
        pages = workflow_pages()
        newer = {**pages[0]["workflow_runs"][0], "id": 105, "run_number": 2, "conclusion": "failure",
                 "created_at": "2026-12-16T00:02:00Z", "updated_at": "2026-12-16T00:03:00Z"}
        pages[0]["workflow_runs"].insert(0, newer)
        pages[0]["total_count"] += 1
        self.check_payload(check_pages(passing_gates()), 1, workflows=pages)

    def test_malformed_json_and_arguments(self):
        for raw in ("", "[", "not json", payload(check_pages(passing_gates())) + " trailing"):
            with self.subTest(raw=raw):
                self.assertEqual(run_helper("checks", HEAD, PR, BASE, stdin=raw).returncode, 1)
        self.assertEqual(run_helper("checks", "invalid", PR, BASE,
                                    stdin=payload(check_pages(passing_gates()))).returncode, 1)


def push_workflows():
    runs = workflow_pages()[0]["workflow_runs"][:3]
    for run in runs:
        run.update(event="push", head_branch="main", pull_requests=[])
    return [{"total_count": len(runs), "workflow_runs": runs}]


def push_checks():
    return [check for check in passing_gates() if check["name"] != "binding-hold"]


def push_payload(checks=None, workflows=None, jobs=None, statuses=None):
    workflows = push_workflows() if workflows is None else workflows
    jobs = jobs_pages(workflows)[:3] if jobs is None else jobs
    return "\n".join(json.dumps(part) for part in
                     (check_pages(push_checks()) if checks is None else checks,
                      status_pages() if statuses is None else statuses, workflows, *jobs))


class PushQualificationTests(unittest.TestCase):
    def qualify(self, expected, **kwargs):
        result = run_helper("checks-push", HEAD, stdin=push_payload(**kwargs))
        self.assertEqual(result.returncode, expected, result.stderr)

    def test_paginated_exact_main_push(self):
        runs = push_workflows()[0]["workflow_runs"]
        pages = [{"total_count": 3, "workflow_runs": runs[:1]},
                 {"total_count": 3, "workflow_runs": runs[1:]}]
        result = run_helper("select-push", HEAD, stdin=json.dumps(pages))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout.split(), ["101", "1", "102", "1", "103", "1"])
        self.qualify(0, workflows=pages)

    def test_workflow_state_and_identity(self):
        for changes, expected in (({"conclusion": "failure"}, 1),
                                  ({"status": "in_progress", "conclusion": None}, 2),
                                  ({"head_sha": "c" * 40}, 1),
                                  ({"event": "pull_request"}, 1),
                                  ({"head_branch": "release/other"}, 2),
                                  ({"head_branch": None}, 2)):
            pages = push_workflows()
            pages[0]["workflow_runs"][0].update(changes)
            with self.subTest(changes=changes):
                self.qualify(expected, workflows=pages)
        pages = push_workflows()
        pages[0]["workflow_runs"].pop()
        pages[0]["total_count"] -= 1
        self.qualify(2, workflows=pages)

    def test_wrong_attempt_job_and_changed_check(self):
        for field, value in (("run_id", 999), ("run_attempt", 2),
                             ("head_sha", "c" * 40), ("id", None)):
            jobs = jobs_pages(push_workflows())[:3]
            jobs[0][0][0]["jobs"][0][field] = value
            with self.subTest(field=field):
                self.qualify(1, jobs=jobs)
        checks = push_checks()
        checks[0]["conclusion"] = "failure"
        self.qualify(1, checks=check_pages(checks))
        checks = push_checks()
        checks[0]["details_url"] = checks[0]["details_url"].rsplit("/", 1)[0] + "/999"
        self.assertNotEqual(run_helper("checks-push", HEAD,
                            stdin=push_payload(checks=check_pages(checks))).returncode, 0)

    def test_partial_rerun_uses_latest_job_per_name(self):
        workflows = push_workflows()
        workflows[0]["workflow_runs"][0]["run_attempt"] = 2
        jobs = jobs_pages(workflows)[:3]
        newer = {**jobs[0][0][0]["jobs"][0], "id": 201, "run_attempt": 2}
        jobs[0][1] = [{"total_count": 1, "jobs": [newer]}]
        checks = push_checks()
        checks[0]["details_url"] = checks[0]["details_url"].rsplit("/", 1)[0] + "/201"
        self.qualify(0, checks=check_pages(checks), workflows=workflows, jobs=jobs)
        stale = push_checks()
        self.assertNotEqual(run_helper("checks-push", HEAD, stdin=push_payload(
            checks=check_pages(stale), workflows=workflows, jobs=jobs)).returncode, 0)
        jobs[0][1][0]["jobs"][0]["conclusion"] = "failure"
        checks[0]["conclusion"] = "failure"
        self.qualify(1, checks=check_pages(checks), workflows=workflows, jobs=jobs)


class StatusTests(unittest.TestCase):
    def test_status_pages(self):
        for statuses, expected in (([], 0), ([{"context": "ci", "state": "success"}], 0),
                                   ([{"context": "ci", "state": "pending"}], 2),
                                   ([{"context": "ci", "state": "failure"}], 1),
                                   ([{"context": "ci", "state": "error"}], 1),
                                   ([{"context": "ci"}], 1)):
            with self.subTest(statuses=statuses):
                result = run_helper("checks", HEAD, PR, BASE,
                                    stdin=payload(check_pages(passing_gates()), status_pages(statuses)))
                self.assertEqual(result.returncode, expected, result.stderr)

    def test_wrong_head_and_malformed_statuses(self):
        for pages in (status_pages(head="c" * 40), [], {},
                      [{"sha": HEAD, "total_count": 1, "statuses": ["bad"]}]):
            with self.subTest(pages=pages):
                self.assertEqual(run_helper("checks", HEAD, PR, BASE,
                                 stdin=payload(check_pages(passing_gates()), pages)).returncode, 1)
        pages = [{"sha": HEAD, "total_count": 1, "statuses": []}]
        self.assertEqual(run_helper("checks", HEAD, PR, BASE,
                         stdin=payload(check_pages(passing_gates()), pages)).returncode, 2)


class BindingTests(unittest.TestCase):
    def test_valid_exact_merge_binding(self):
        # A later main is irrelevant here: the shell checks ancestry separately
        # and tags this exact merge OID, which is the third and final argument.
        for length in (40, 64):
            with self.subTest(length=length):
                result = run_helper("binding", "a" * length, "a" * length, "b" * length)
                self.assertEqual(result.returncode, 0, result.stderr)

    def test_stale_reviewed_tree(self):
        result = run_helper("binding", "a" * 40, "b" * 40, "c" * 40)
        self.assertNotEqual(result.returncode, 0)

    def test_malformed_identifiers_in_each_position(self):
        invalid = ("", "a" * 39, "a" * 41, "a" * 63, "a" * 65,
                   "A" * 40, "g" * 40, " " + "a" * 40,
                   "a" * 40 + "\n", "0x" + "a" * 40)
        for value in invalid:
            for index in range(3):
                args = ["a" * 40, "a" * 40, "b" * 40]
                args[index] = value
                with self.subTest(value=value, index=index):
                    self.assertNotEqual(run_helper("binding", *args).returncode, 0)

    def test_wrong_number_of_arguments(self):
        for args in (("a" * 40, "a" * 40),
                     ("a" * 40, "a" * 40, "b" * 40, "c" * 40)):
            with self.subTest(args=args):
                self.assertNotEqual(run_helper("binding", *args).returncode, 0)


class ShellIntegrationTests(unittest.TestCase):
    def run_sequence(self, checks, *, changed_head=False, changed_tree=False, statuses=None,
                     workflows=None, mergeable="CLEAN", push=None, fail=("", 0),
                     empty="", merge_fails=False):
        source = HELPER.with_name("release-train.sh").read_text()
        # Execute exactly the bounded gate/merge/binding portion. Any source
        # change to its delimiters fails this test instead of broadening scope.
        start = source.index("checks_passed=0\n")
        end = source.index('if [ "$DEPLOY" = 1 ]; then', start)
        segment = source[start:end]
        with tempfile.TemporaryDirectory() as directory:
            tmp = Path(directory)
            for index, value in enumerate(checks):
                (tmp / f"checks{index}").write_text(json.dumps(value))
            (tmp / "statuses").write_text(json.dumps(statuses if statuses is not None else status_pages()))
            (tmp / "workflows").write_text(json.dumps(workflows if workflows is not None else workflow_pages()))
            (tmp / "push-workflows").write_text(json.dumps(push if push is not None else push_workflows()))
            (tmp / "push-checks").write_text(json.dumps(check_pages(push_checks())))
            (tmp / "push-statuses").write_text(json.dumps(status_pages(head="c" * 40)))
            # The merge SHA is distinct from the reviewed PR head.
            for filename in ("push-workflows", "push-checks"):
                path = tmp / filename
                path.write_text(path.read_text().replace(HEAD, "c" * 40))
            for run_id, pages in zip(WORKFLOW_IDS.values(), jobs_pages(workflows)):
                (tmp / f"jobs{run_id}").write_text(json.dumps(pages[0]))
                (tmp / f"push-jobs{run_id}").write_text(json.dumps(pages[0]).replace(HEAD, "c" * 40))
            harness = r'''set -uo pipefail
ROOT="$TEST_ROOT"; B=synthetic; REVIEWED_HEAD="$(printf 'a%.0s' {1..40})"
REVIEWED_TREE="$(printf 'b%.0s' {1..40})"
PR_NUMBER=42; BASE_SHA="$(printf 'b%.0s' {1..40})"
PREP_BASE="$BASE_SHA"; QUALIFIER="$(cat "$TEST_ROOT/scripts/release-train-qualify.py")"
die() { echo "STOP: $*" >&2; exit 1; }
sleep() { :; }
# On the M1 the segment primes the release module cache; accept only that exact call.
bash() {
  [ "$*" = "$ROOT/scripts/release-prime-modcache.sh $(printf 'c%.0s' {1..40})" ] || { echo "unexpected bash: $*" >&2; return 94; }
}
gh() {
  # Injected faults: the first FAIL_COUNT calls matching FAIL_MATCH fail; EMPTY_MATCH replies nothing.
  if [ -n "$FAIL_MATCH" ] && [[ "$*" == *$FAIL_MATCH* ]]; then
    f=0; [ ! -f "$TEST_DIR/failed" ] || read -r f < "$TEST_DIR/failed"
    if [ "$f" -lt "$FAIL_COUNT" ]; then echo "$((f+1))" > "$TEST_DIR/failed"; return 1; fi
  fi
  [ -z "$EMPTY_MATCH" ] || [[ "$*" != *$EMPTY_MATCH* ]] || return 0
  case "$*" in
    api*"/commits/cccccccccccccccccccccccccccccccccccccccc/check-runs"*) cat "$TEST_DIR/push-checks" ;;
    api*"/commits/cccccccccccccccccccccccccccccccccccccccc/status"*) cat "$TEST_DIR/push-statuses" ;;
    api*"/commits/$REVIEWED_HEAD/check-runs"*)
      case " $* " in *" --paginate "*) : ;; *) return 92 ;; esac
      case " $* " in *" --slurp "*) : ;; *) return 92 ;; esac
      n=0; [ ! -f "$TEST_DIR/count" ] || read -r n < "$TEST_DIR/count"
      i=$n; [ "$i" -lt "$CHECK_COUNT" ] || i=$((CHECK_COUNT-1))
      printf '%s\n' "$((n+1))" > "$TEST_DIR/count"
      cat "$TEST_DIR/checks$i" ;;
    api*"/commits/$REVIEWED_HEAD/status"*)
      case " $* " in *" --paginate "*) : ;; *) return 92 ;; esac
      case " $* " in *" --slurp "*) : ;; *) return 92 ;; esac
      cat "$TEST_DIR/statuses" ;;
    api*"/actions/runs/"*"/attempts/"*"/jobs"*)
      case " $* " in *" --paginate "*) : ;; *) return 92 ;; esac
      case " $* " in *" --slurp "*) : ;; *) return 92 ;; esac
      prefix=""; [ ! -f "$TEST_DIR/push-phase" ] || prefix="push-"
      case "$*" in
        *"/runs/101/attempts/1/jobs"*) cat "$TEST_DIR/${prefix}jobs101" ;;
        *"/runs/102/attempts/1/jobs"*) cat "$TEST_DIR/${prefix}jobs102" ;;
        *"/runs/103/attempts/1/jobs"*) cat "$TEST_DIR/${prefix}jobs103" ;;
        *"/runs/104/attempts/1/jobs"*) cat "$TEST_DIR/${prefix}jobs104" ;;
        *) echo "unexpected jobs request: $*" >&2; return 93 ;;
      esac ;;
    api*"/actions/runs"*)
      case " $* " in *" --paginate "*) : ;; *) return 92 ;; esac
      case " $* " in *" --slurp "*) : ;; *) return 92 ;; esac
      case "$*" in *"event=push"*) : > "$TEST_DIR/push-phase"; cat "$TEST_DIR/push-workflows" ;; *) cat "$TEST_DIR/workflows" ;; esac ;;
    'pr merge synthetic --squash --match-head-commit '*)
      printf '%s\n' "$*" >> "$TEST_DIR/merges"; [ "$MERGE_FAILS" = 0 ] || return 1 ;;
    'pr view synthetic --json headRefOid -q .headRefOid')
      if [ "$CHANGED_HEAD" = 1 ]; then printf 'd%.0s' {1..40}; else printf '%s' "$REVIEWED_HEAD"; fi ;;
    'pr view synthetic --json mergeStateStatus -q .mergeStateStatus') printf '%s' "$MERGEABLE" ;;
    'pr view synthetic --json state -q .state') printf MERGED ;;
    'pr view synthetic --json mergeCommit -q .mergeCommit.oid') printf 'c%.0s' {1..40} ;;
    *) echo "unexpected gh: $*" >&2; return 90 ;;
  esac
}
git() {
  case "$*" in
    'fetch -q origin main'|'merge-base --is-ancestor '*) : ;;
    'rev-parse '*)
      if [ "$CHANGED_TREE" = 1 ]; then printf 'e%.0s' {1..40}; else printf '%s' "$REVIEWED_TREE"; fi ;;
    *) echo "unexpected git: $*" >&2; return 91 ;;
  esac
}
'''
            env = os.environ.copy()
            env.update(TEST_ROOT=str(HELPER.parent.parent), TEST_DIR=directory,
                       CHECK_COUNT=str(len(checks)), CHANGED_HEAD=str(int(changed_head)),
                       CHANGED_TREE=str(int(changed_tree)), MERGEABLE=mergeable,
                       FAIL_MATCH=fail[0], FAIL_COUNT=str(fail[1]), EMPTY_MATCH=empty,
                       MERGE_FAILS=str(int(merge_fails)))
            result = subprocess.run(["/bin/bash", "-c", harness + segment + '\nprintf "BOUND\\n"\n'],
                                    env=env, text=True, capture_output=True, timeout=40)
            merges = (tmp / "merges").read_text().splitlines() if (tmp / "merges").exists() else []
            count = int((tmp / "count").read_text()) if (tmp / "count").exists() else 0
            return result, merges, count

    PR_READS = ("event=pull_request", "a/check-runs", "a/status", "/runs/101/attempts")
    MERGE_READS = ("event=push", "c/check-runs", "c/status")

    def test_a_failed_read_retries_and_then_succeeds(self):
        for read in self.PR_READS + self.MERGE_READS:
            for times in (1, 5):
                with self.subTest(read=read, times=times):
                    result, merges, _ = self.run_sequence([check_pages(passing_gates())], fail=(read, times))
                    self.assertEqual(result.returncode, 0, result.stderr)
                    self.assertEqual(len(merges), 1)
                    self.assertIn("BOUND", result.stdout)

    def test_six_failed_reads_in_a_row_stop_with_the_message(self):
        messages = ("exact-commit workflow runs", "exact-commit check runs", "exact-commit statuses",
                    "CI attempt jobs", "merge workflow runs", "merge check runs", "merge statuses")
        for read, message in zip(self.PR_READS + self.MERGE_READS, messages):
            with self.subTest(read=read):
                result, merges, _ = self.run_sequence([check_pages(passing_gates())], fail=(read, 6))
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("STOP: cannot read " + message, result.stderr)
                self.assertEqual(len(merges), int(read in self.MERGE_READS))
                self.assertNotIn("BOUND", result.stdout)

    def test_empty_reply_is_never_a_pass(self):
        for read in self.PR_READS + self.MERGE_READS:
            with self.subTest(read=read):
                result, merges, _ = self.run_sequence([check_pages(passing_gates())], empty=read)
                self.assertNotEqual(result.returncode, 0)
                self.assertEqual(len(merges), int(read in self.MERGE_READS))
                self.assertNotIn("BOUND", result.stdout)

    def test_failed_merge_write_stops_at_once(self):
        result, merges, _ = self.run_sequence([check_pages(passing_gates())], merge_fails=True)
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(len(merges), 1)
        self.assertIn("STOP: merge failed", result.stderr)

    def test_pending_then_success(self):
        pending = passing_gates()
        pending[0].update(status="in_progress", conclusion=None)
        result, merges, count = self.run_sequence([check_pages(pending), check_pages(passing_gates())])
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(count, 2)
        self.assertEqual(merges, ["pr merge synthetic --squash --match-head-commit " + "a" * 40])
        self.assertIn("BOUND", result.stdout)

    def test_postmerge_failure_blocks_deploy_and_tag(self):
        # The extracted shell ends immediately before the deploy branch and
        # tag command; BOUND is reachable only if both are reachable.
        source = HELPER.with_name("release-train.sh").read_text()
        self.assertLess(source.index('checks-push "$MERGED_SHA"'),
                        source.index('if [ "$DEPLOY" = 1 ]; then'))
        self.assertLess(source.index('if [ "$DEPLOY" = 1 ]; then'),
                        source.index('git tag -a "v$VERSION"'))
        for changes in ({"conclusion": "failure"},
                        {"status": "in_progress", "conclusion": None},
                        {"head_branch": "other"}):
            pages = push_workflows()
            pages[0]["workflow_runs"][0].update(changes)
            with self.subTest(changes=changes):
                result, merges, _ = self.run_sequence([check_pages(passing_gates())], push=pages)
                self.assertEqual(len(merges), 1, result.stderr)
                self.assertNotEqual(result.returncode, 0)
                self.assertNotIn("BOUND", result.stdout)

    def test_failed_cancelled_and_missing_checks_do_not_merge(self):
        for checks in (check_pages([{**passing_gates()[0], "conclusion": "failure"}]),
                       check_pages([{**passing_gates()[0], "conclusion": "cancelled"}]), []):
            with self.subTest(checks=checks):
                result, merges, _ = self.run_sequence([checks])
                self.assertNotEqual(result.returncode, 0)
                self.assertEqual(merges, [])
                self.assertNotIn("BOUND", result.stdout)

    def test_partial_checks_time_out_without_merge(self):
        result, merges, count = self.run_sequence([check_pages(passing_gates()[:1])])
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(count, 180)
        self.assertEqual(merges, [])
        self.assertIn("wait limit", result.stderr)

    def test_untrusted_or_wrong_commit_checks_cannot_merge(self):
        for changes in ({"head_sha": "b" * 40}, {"app": {"slug": "other-app"}}):
            runs = passing_gates()
            runs[0].update(changes)
            with self.subTest(changes=changes):
                result, merges, _ = self.run_sequence([check_pages(runs)])
                self.assertNotEqual(result.returncode, 0)
                self.assertEqual(merges, [])
                self.assertNotIn("BOUND", result.stdout)

    def test_failed_or_wrong_commit_status_cannot_merge(self):
        for statuses in (status_pages(head="b" * 40),
                         status_pages([{"context": "ci", "state": "failure"}])):
            with self.subTest(statuses=statuses):
                result, merges, _ = self.run_sequence([check_pages(passing_gates())], statuses=statuses)
                self.assertNotEqual(result.returncode, 0)
                self.assertEqual(merges, [])
                self.assertNotIn("BOUND", result.stdout)

    def test_wrong_workflow_base_cannot_merge(self):
        workflows = workflow_pages()
        workflows[0]["workflow_runs"][0]["pull_requests"][0]["base"]["sha"] = "c" * 40
        result, merges, _ = self.run_sequence([check_pages(passing_gates())], workflows=workflows)
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(merges, [])
        self.assertNotIn("unexpected gh", result.stderr)

    def test_changed_head_refuses_merge(self):
        result, merges, _ = self.run_sequence([check_pages(passing_gates())], changed_head=True)
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(merges, [])
        self.assertIn("head changed", result.stderr)

    def test_non_clean_mergeable_state_refuses_merge(self):
        for state in ("BLOCKED", "DIRTY", "UNKNOWN", "BEHIND"):
            with self.subTest(state=state):
                result, merges, _ = self.run_sequence([check_pages(passing_gates())], mergeable=state)
                self.assertNotEqual(result.returncode, 0)
                self.assertEqual(merges, [])
                self.assertNotIn("BOUND", result.stdout)
                self.assertNotIn("unexpected gh", result.stderr)

    def test_merge_tree_mismatch_stops_before_binding(self):
        result, merges, _ = self.run_sequence([check_pages(passing_gates())], changed_tree=True)
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(len(merges), 1)
        self.assertNotIn("BOUND", result.stdout)
        self.assertIn("merged source differs", result.stderr)

    def test_source_deploy_and_tag_use_merged_sha(self):
        source = HELPER.with_name("release-train.sh").read_text()
        self.assertIn('git worktree add -q --detach "$D" "$MERGED_SHA"', source)
        self.assertIn('git tag -a "v$VERSION" "$MERGED_SHA"', source)

    def test_source_loads_qualifier_from_reviewed_commit(self):
        source = HELPER.with_name("release-train.sh").read_text()
        self.assertIn('git show "$REVIEWED_HEAD:scripts/release-train-qualify.py"', source)
        self.assertIn('/usr/bin/python3 -I -B -c "$QUALIFIER" checks "$REVIEWED_HEAD" "$PR_NUMBER" "$PREP_BASE"', source)
        self.assertIn('/usr/bin/python3 -I -B -c "$QUALIFIER" binding "$REVIEWED_TREE" "$MERGED_TREE" "$MERGED_SHA"', source)
        self.assertIn('gh pr view "$B" --json mergeStateStatus -q .mergeStateStatus', source)
        self.assertIn('gh pr merge "$B" --squash --match-head-commit "$REVIEWED_HEAD"', source)
        self.assertIn('git show "$PREP_BASE:$source" | cmp - "$ROOT/$source"', source)
        self.assertIn('git ls-remote --exit-code --heads origin "$B"', source)
        self.assertIn('gh pr list --head "$B" --state all --json number -q length', source)


class CreateOnlyLeaseTests(unittest.TestCase):
    def test_create_then_refuse_existing_fast_forwardable_branch(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            remote, work = root / "remote.git", root / "work"
            env = os.environ.copy()
            env.update(HOME=directory, GIT_CONFIG_NOSYSTEM="1",
                       GIT_CONFIG_GLOBAL=os.devnull, GIT_TERMINAL_PROMPT="0")

            def git(*args, cwd=root, check=True):
                return subprocess.run(["git", *args], cwd=cwd, env=env, text=True,
                                      capture_output=True, check=check)

            git("init", "--bare", str(remote))
            git("init", str(work))
            git("config", "user.name", "Synthetic Test", cwd=work)
            git("config", "user.email", "synthetic@example.invalid", cwd=work)
            git("remote", "add", "origin", str(remote), cwd=work)
            (work / "fixture").write_text("first\n")
            git("add", "fixture", cwd=work)
            git("commit", "-m", "first", cwd=work)
            git("branch", "release/1.2.3", cwd=work)
            lease = "--force-with-lease=refs/heads/release/1.2.3:"
            created = git("push", lease, "-u", "origin", "release/1.2.3", cwd=work)
            self.assertEqual(created.returncode, 0)
            before = git("--git-dir", str(remote), "rev-parse", "refs/heads/release/1.2.3").stdout.strip()
            git("checkout", "release/1.2.3", cwd=work)
            (work / "fixture").write_text("second\n")
            git("commit", "-am", "second", cwd=work)
            # Prove a normal push would be a fast-forward, while the empty
            # expected-value lease rejects the concurrently present branch.
            git("merge-base", "--is-ancestor", before, "HEAD", cwd=work)
            refused = git("push", lease, "-u", "origin", "release/1.2.3", cwd=work, check=False)
            self.assertNotEqual(refused.returncode, 0, refused.stderr)
            after = git("--git-dir", str(remote), "rev-parse", "refs/heads/release/1.2.3").stdout.strip()
            self.assertEqual(after, before)

    def test_train_preserves_existing_branch_worktree(self):
        source = HELPER.with_name("release-train.sh").read_text()
        branch_check = 'git rev-parse -q --verify "refs/heads/$B"'
        refusal = 'die "local branch $B exists; preserve its worktree'
        checkout = 'git worktree add -q -b "$B" "$WT" "$PREP_BASE"'
        push = 'git push -q --force-with-lease="refs/heads/$B:" -u origin "$B"'
        self.assertLess(source.index(branch_check), source.index(refusal))
        self.assertLess(source.index(refusal), source.index(checkout))
        self.assertLess(source.index(checkout), source.index(push))
        self.assertNotIn("git worktree remove", source)
        self.assertNotIn("git worktree prune", source)


if __name__ == "__main__":
    unittest.main()
