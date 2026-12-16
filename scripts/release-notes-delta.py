#!/usr/bin/env python3
"""Classify a narrow, direct release-notes successor without publishing it.

This proves only the Git path/mode relationship. It does not verify CI,
release-note content, build reproducibility, publisher custody or artifacts.
"""
import json
import re
import subprocess
import sys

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


def main():
    if len(sys.argv) != 3:
        raise ValueError("usage: release-notes-delta.py PARENT CANDIDATE")
    print(json.dumps(classify(*sys.argv[1:]), sort_keys=True))


if __name__ == "__main__":
    try:
        main()
    except (ValueError, OSError, subprocess.TimeoutExpired) as error:
        print(f"release notes delta: {error}", file=sys.stderr)
        sys.exit(1)
