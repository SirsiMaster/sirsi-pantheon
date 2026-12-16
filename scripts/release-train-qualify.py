#!/usr/bin/env python3
"""Validate exact-source release workflows, checks and the reviewed merge tree."""

import json
import re
import subprocess
import sys

sys.dont_write_bytecode = True

OID = re.compile(r"[0-9a-f]{40}\Z")
FRAGMENT = re.compile(rb"changelog\.d/[A-Za-z0-9][A-Za-z0-9._-]*\.md\Z")
ROOT = b"CHANGELOG.md"
CANON = b"docs/stacklab/pantheon-pt/canon/CHANGELOG.md"


def git(*args):
    result = subprocess.run(["git", "--no-replace-objects", *args], stdout=subprocess.PIPE,
                            stderr=subprocess.PIPE, timeout=30, check=False)
    if result.returncode:
        raise ValueError("git read failed")
    return result.stdout


def classify(parent, candidate):
    if not OID.fullmatch(parent) or not OID.fullmatch(candidate) or parent == candidate:
        raise ValueError("distinct full commit IDs required")
    # Reject tags, abbreviations and merge commits; the relationship must be
    # an exact one-parent successor, not an arbitrary pair of trees.
    for oid in (parent, candidate):
        if git("cat-file", "-t", oid).strip() != b"commit":
            raise ValueError("commit object required")
    commit = git("cat-file", "commit", candidate)
    headers, separator, _ = commit.partition(b"\n\n")
    parents = [line[7:] for line in headers.splitlines() if line.startswith(b"parent ")]
    if not separator or parents != [parent.encode("ascii")]:
        raise ValueError("candidate is not a direct single-parent successor")
    raw = git("diff-tree", "--no-commit-id", "-r", "--raw", "-z", "--no-renames",
              "--no-ext-diff", parent, candidate, "--")
    fields = raw.split(b"\0")
    if not fields or fields[-1] != b"" or (len(fields) - 1) % 2:
        raise ValueError("invalid diff output")
    changes = {}
    for index in range(0, len(fields) - 1, 2):
        header, path = fields[index:index + 2]
        match = re.fullmatch(rb":([0-7]{6}) ([0-7]{6}) [0-9a-f]{40} [0-9a-f]{40} ([A-Z])", header)
        if not match or path in changes:
            raise ValueError("invalid or duplicate change")
        old_mode, new_mode, status = match.groups()
        if path in (ROOT, CANON):
            if (old_mode, new_mode, status) != (b"100644", b"100644", b"M"):
                raise ValueError("changelog must remain a regular file")
        elif FRAGMENT.fullmatch(path) and path != b"changelog.d/README.md":
            if (old_mode, new_mode, status) != (b"100644", b"000000", b"D"):
                raise ValueError("fragment change is not a regular-file removal")
        else:
            raise ValueError("non-release-note path changed")
        changes[path] = status
    if ROOT not in changes or CANON not in changes or len(changes) < 3:
        raise ValueError("both changelogs and at least one removed fragment required")
    return {"parent": parent, "candidate": candidate,
            "removed_fragments": sorted(p.decode("ascii") for p in changes if p not in (ROOT, CANON)),
            "scope": "git-path-and-mode-only"}


WORKFLOWS = {
    ".github/workflows/ci.yml": {"Test", "Lint", "Build (self-hosted, macOS, ARM64, 1.25)",
        "Test go (maat)", "Test go (cmd-sirsi)", "Test go (routerstore)", "Test go (rest)", "Test extras"},
    ".github/workflows/docs-canon-check.yml": {"Canon + ADR-INDEX guard", "Classify complete changed-path set"},
    ".github/workflows/gitleaks.yml": {"Secrets Scan (gitleaks)"},
    ".github/workflows/binding-hold.yml": {"binding-hold"},
}
PUSH_WORKFLOWS = {path: names for path, names in WORKFLOWS.items() if path != ".github/workflows/binding-hold.yml"}
NOTES_PUSH_WORKFLOWS = {path: names for path, names in PUSH_WORKFLOWS.items()
                        if path != ".github/workflows/ci.yml"}
# Existing historical commits predate this job. When it exists in a selected
# workflow, bind its latest attempt exactly like required jobs; the aggregate
# Test job enforces it for source versions whose CI declares the dependency.
OPTIONAL_ATTEMPT_JOBS = {".github/workflows/ci.yml": {"Test Swift (hosted macOS)"}}


def valid_oid(value):
    return bool(re.fullmatch(r"[0-9a-f]{40}|[0-9a-f]{64}", value))


def verify_version_json(requested, expected_commit, raw):
    """Check one complete sirsi version JSON document, without probing a binary."""
    if (not isinstance(requested, str) or
            not re.fullmatch(r"v(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)", requested) or
            not isinstance(expected_commit, str) or not valid_oid(expected_commit) or
            not isinstance(raw, str)):
        return False

    def unique_object(pairs):
        result = {}
        for key, value in pairs:
            if key in result:
                raise ValueError("duplicate JSON key")
            result[key] = value
        return result

    def invalid_constant(_):
        raise ValueError("non-JSON numeric constant")

    try:
        data = json.loads(raw, object_pairs_hook=unique_object, parse_constant=invalid_constant)
    except (ValueError, RecursionError):
        return False
    required = {"binary", "version", "commit", "dirty", "product"}
    if not isinstance(data, dict) or not required.issubset(data):
        return False
    return (data["binary"] == "sirsi" and data["product"] == "Sirsi Pantheon" and
            data["version"] == requested and data["commit"] == expected_commit and
            data["dirty"] is False)


def decode_documents(count):
    try:
        text = sys.stdin.read()
        decoder = json.JSONDecoder()
        result = []
        for _ in range(count):
            text = text.lstrip()
            value, offset = decoder.raw_decode(text)
            result.append(value)
            text = text[offset:]
        return result if not text.strip() else None
    except (ValueError, OSError):
        return None


def flatten(data, key):
    if not isinstance(data, list) or not data:
        return None
    rows, total = [], None
    for page in data:
        if not isinstance(page, dict) or not isinstance(page.get(key), list):
            return None
        n = page.get("total_count")
        if type(n) is not int or n < 0:
            return None
        # GitHub can register a new job between pages; retry a moving snapshot.
        if total is not None and total != n:
            return "moving"
        total = n
        rows.extend(page[key])
    return rows if len(rows) == total else "moving"


def select_release_run(head, tag):
    documents = decode_documents(1)
    if documents is None:
        return 1
    runs = flatten(documents[0], "workflow_runs")
    if runs == "moving":
        return 2
    if runs is None:
        return 1
    if not runs:
        return 2
    if len(runs) != 1:
        return 1
    run = runs[0]
    if (not isinstance(run, dict) or type(run.get("id")) is not int or run["id"] <= 0 or
            run.get("event") != "push" or run.get("head_branch") != tag or
            run.get("head_sha") != head or run.get("path") != ".github/workflows/release.yml" or
            type(run.get("run_attempt")) is not int or run["run_attempt"] != 1 or
            not isinstance(run.get("repository"), dict) or
            run["repository"].get("full_name") != "SirsiMaster/sirsi-pantheon" or
            not isinstance(run.get("head_repository"), dict) or
            run["head_repository"].get("full_name") != "SirsiMaster/sirsi-pantheon"):
        return 1
    status = run.get("status")
    conclusion = run.get("conclusion")
    if status not in ("queued", "in_progress", "waiting", "pending", "requested", "completed"):
        return 1
    if status == "completed":
        if not isinstance(conclusion, str) or not re.fullmatch(r"[a-z_]+", conclusion):
            return 1
    elif conclusion is not None:
        return 1
    print(run["id"], status, conclusion or "-")
    return 0


def select_workflows(workflows, head, number, base, event, required_workflows):
    selected, seen_runs = {}, set()
    for run in workflows:
        if not isinstance(run, dict) or type(run.get("id")) is not int or run["id"] in seen_runs:
            return 1, None
        seen_runs.add(run["id"])
        path = run.get("path")
        if not isinstance(path, str):
            return 1, None
        if path not in required_workflows:
            continue
        if run.get("head_sha") != head or run.get("event") != event:
            return 1, None
        if event == "pull_request":
            if not isinstance(run.get("pull_requests"), list):
                return 1, None
            matches = [p for p in run["pull_requests"] if isinstance(p, dict) and p.get("number") == number]
            if not matches:
                continue
            if len(matches) != 1 or not isinstance(matches[0].get("head"), dict) or not isinstance(matches[0].get("base"), dict) or matches[0]["head"].get("sha") != head or matches[0]["base"].get("sha") != base or matches[0]["base"].get("ref") != "main":
                return 1, None
        elif run.get("head_branch") != "main":
            continue
        if type(run.get("run_number")) is not int or type(run.get("run_attempt")) is not int or run["run_attempt"] < 1:
            return 1, None
        current = selected.get(path)
        if current is None or (run["run_number"], run["run_attempt"]) > (current["run_number"], current["run_attempt"]):
            selected[path] = run
    if set(selected) != set(required_workflows):
        return 2, None
    for run in selected.values():
        if run.get("status") != "completed":
            return 2, None
        if run.get("conclusion") != "success":
            return 1, None
    return 0, selected


def select(head, number, base, event="pull_request"):
    documents = decode_documents(1)
    if documents is None:
        return 1
    workflows = flatten(documents[0], "workflow_runs")
    if workflows == "moving":
        return 2
    if workflows is None:
        return 1
    required_workflows = WORKFLOWS if event == "pull_request" else PUSH_WORKFLOWS
    code, selected = select_workflows(workflows, head, number, base, event, required_workflows)
    if code == 0:
        print(" ".join(f"{selected[path]['id']} {selected[path]['run_attempt']}" for path in required_workflows))
    return code


def qualify(head, number, base, event="pull_request", documents=None, required_workflows=None):
    if required_workflows is None:
        required_workflows = WORKFLOWS if event == "pull_request" else PUSH_WORKFLOWS
    if documents is None:
        documents = decode_documents(3 + len(required_workflows))
    if documents is None:
        return 1
    check_pages, status_pages, workflow_pages, *job_pages = documents
    checks = flatten(check_pages, "check_runs")
    workflows = flatten(workflow_pages, "workflow_runs")
    if checks == "moving" or workflows == "moving":
        return 2
    if checks is None or workflows is None or not isinstance(status_pages, list) or not status_pages:
        return 1
    code, selected = select_workflows(workflows, head, number, base, event, required_workflows)
    if code:
        return code
    statuses, total = [], None
    for page in status_pages:
        if not isinstance(page, dict) or page.get("sha") != head or not isinstance(page.get("statuses"), list):
            return 1
        n = page.get("total_count")
        if type(n) is not int or n < 0:
            return 1
        if total is not None and n != total:
            return 2
        total = n
        statuses.extend(page["statuses"])
    if len(statuses) != total:
        return 2
    pending = False
    for status in statuses:
        if not isinstance(status, dict) or not isinstance(status.get("context"), str) or not status["context"]:
            return 1
        if status.get("state") == "pending":
            pending = True
        elif status.get("state") != "success":
            return 1

    expected_jobs, observed_optional = {}, {}
    for path, attempts in zip(required_workflows, job_pages):
        if not isinstance(attempts, list) or len(attempts) != selected[path]["run_attempt"]:
            return 2
        seen_jobs, latest = set(), {}
        for attempt, pages in enumerate(attempts, 1):
            jobs = flatten(pages, "jobs")
            if jobs == "moving":
                return 2
            if jobs is None:
                return 1
            if not jobs:
                return 2
            names_in_attempt = set()
            for job in jobs:
                if not isinstance(job, dict) or type(job.get("id")) is not int or job["id"] in seen_jobs:
                    return 1
                seen_jobs.add(job["id"])
                if job.get("run_id") != selected[path]["id"] or job.get("run_attempt") != attempt or job.get("head_sha") != head:
                    return 1
                name = job.get("name")
                if not isinstance(name, str) or not name:
                    return 1
                optional_names = OPTIONAL_ATTEMPT_JOBS.get(path, set())
                if name in required_workflows[path] or name in optional_names:
                    if name in names_in_attempt:
                        return 1
                    names_in_attempt.add(name)
                    latest[name] = job
                    if name in optional_names:
                        observed_optional.setdefault(path, set()).add(name)
        for name, job in latest.items():
            if job.get("status") != "completed":
                pending = True
            elif job.get("conclusion") != "success":
                return 1
            else:
                expected_jobs[(path, name)] = {job["id"]}
    seen, passed = set(), set()
    for check in checks:
        if not isinstance(check, dict) or type(check.get("id")) is not int or check["id"] in seen:
            return 1
        seen.add(check["id"])
        name, state = check.get("name"), check.get("status")
        if not isinstance(name, str) or not name or check.get("head_sha") != head:
            return 1
        matched_path = next((path for path, names in required_workflows.items()
                             if name in names or name in observed_optional.get(path, set())), None)
        if matched_path:
            app, url = check.get("app"), check.get("details_url")
            prefix = "https://github.com/SirsiMaster/sirsi-pantheon/actions/runs/"
            if not isinstance(app, dict) or app.get("slug") != "github-actions" or not isinstance(url, str) or not url.startswith(prefix):
                return 1
            match = re.fullmatch(r"(\d+)/job/(\d+)", url[len(prefix):])
            if not match:
                return 1
            if int(match.group(1)) != selected[matched_path]["id"] or int(match.group(2)) not in expected_jobs.get((matched_path, name), set()):
                continue
        if state in ("queued", "in_progress", "waiting", "pending", "requested"):
            pending = True
            continue
        if state != "completed":
            return 1
        conclusion = check.get("conclusion")
        if conclusion == "success":
            if matched_path:
                passed.add(name)
        elif conclusion != "skipped" or matched_path:
            return 1
    required = set().union(*required_workflows.values())
    required.update(*observed_optional.values())
    return 2 if pending or not required.issubset(passed) else 0


def qualify_notes_transition(parent, candidate):
    """Check a narrow Git transition plus its two distinct push-check sets.

    This is evidence only: it does not authorize, claim or start publication.
    The caller must separately bind repository, PR, note review and custody.
    """
    try:
        classify(parent, candidate)
    except (ValueError, OSError, RuntimeError, subprocess.TimeoutExpired):
        return 1
    parent_count = 3 + len(PUSH_WORKFLOWS)
    candidate_count = 3 + len(NOTES_PUSH_WORKFLOWS)
    documents = decode_documents(parent_count + candidate_count)
    if documents is None:
        return 1
    old = qualify(parent, None, None, "push", documents[:parent_count], PUSH_WORKFLOWS)
    new = qualify(candidate, None, None, "push", documents[parent_count:], NOTES_PUSH_WORKFLOWS)
    return 1 if 1 in (old, new) else (2 if 2 in (old, new) else 0)


def main(args):
    if len(args) == 3 and args[0] == "checks-notes-transition" and all(map(valid_oid, args[1:])):
        return qualify_notes_transition(args[1], args[2])
    if len(args) == 3 and args[0] == "verify-version-json":
        try:
            return 0 if verify_version_json(args[1], args[2], sys.stdin.read()) else 1
        except (OSError, UnicodeError):
            return 1
    if len(args) == 3 and args[0] == "select-release-run" and valid_oid(args[1]) and re.fullmatch(r"v[0-9]+\.[0-9]+\.[0-9]+", args[2]):
        return select_release_run(args[1], args[2])
    if len(args) == 4 and args[0] in ("checks", "select") and valid_oid(args[1]) and args[2].isdigit() and int(args[2]) > 0 and valid_oid(args[3]):
        return (qualify if args[0] == "checks" else select)(args[1], int(args[2]), args[3])
    if len(args) == 2 and args[0] in ("checks-push", "select-push") and valid_oid(args[1]):
        return (qualify if args[0] == "checks-push" else select)(args[1], None, None, "push")
    if len(args) == 4 and args[0] == "binding":
        reviewed_tree, merge_tree, merge_commit = args[1:]
        return 0 if all(map(valid_oid, (reviewed_tree, merge_tree, merge_commit))) and len(reviewed_tree) == len(merge_commit) and reviewed_tree == merge_tree else 1
    return 1


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
