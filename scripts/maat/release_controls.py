"""Read-only release observations. The publisher owns the warning period."""
import argparse
import hashlib
import json
import os
import re
import subprocess
from datetime import datetime, timedelta, timezone
from pathlib import Path

WEEK = timedelta(days=7)
ERRORS = (OSError, ValueError, KeyError, TypeError, AttributeError, subprocess.SubprocessError)


def git(repo, *args):
    return subprocess.run(
        ["git", "--no-optional-locks", "-C", repo, *args],
        check=True, capture_output=True, text=True, timeout=30,
        env={**os.environ, "GIT_TERMINAL_PROMPT": "0"}
    ).stdout.rstrip("\n")


def fresh_commit(repo, ref):
    prefix = "refs/remotes/origin/"
    require(ref.startswith(prefix), "expected an origin tracking ref")
    branch = "refs/heads/" + ref[len(prefix):]
    git(repo, "check-ref-format", branch)
    local = git(repo, "rev-parse", "--verify", ref + "^{commit}")
    try:
        rows = git(repo, "ls-remote", "--refs", "origin", branch).splitlines()
    except ERRORS as exc:
        raise ValueError(f"origin unreachable for {branch} ({error(exc)})") from exc
    heads = [row.partition("\t")[0] for row in rows if row.partition("\t")[2] == branch]
    require(len(heads) == 1, f"missing or ambiguous remote branch {branch}")
    require(heads[0] == local, f"stale {ref}: local {local}, remote {heads[0]}")
    return local


def read(repo, revision, path):
    return git(repo, "show", f"{revision}:{path}")


def require(condition, reason):
    if not condition:
        raise ValueError(reason)


def timestamp(value):
    stamp = datetime.fromisoformat(value.replace("Z", "+00:00"))
    require(stamp.tzinfo is not None, "timestamp needs a timezone")
    return stamp


def digest(path):
    result = hashlib.sha256()
    with Path(path).open("rb") as stream:
        for chunk in iter(lambda: stream.read(1024 * 1024), b""):
            result.update(chunk)
    return result.hexdigest()


def verify_receipt(registry, revision, links, release, checksum):
    path = release["receipt"]
    require(re.fullmatch(r"docs/releases/[\w.+-]+\.md", path), "invalid receipt path")
    require(any(link.partition(":")[2] == path for link in links), "wing lacks receipt pin")
    try:
        record = read(registry, revision, path)
    except ERRORS as exc:
        raise ValueError(f"receipt missing or unreadable ({error(exc)})") from exc
    tag, commit, asset = release["tag"], release["commit"], release["asset"]
    require(re.fullmatch(r"[\w.+-]+", tag) and re.fullmatch(r"[0-9a-f]{40}", commit)
            and re.fullmatch(r"[0-9a-f]{64}", checksum) and re.fullmatch(r"[\w.+-]+", asset),
            "invalid release identity")
    # Limit identity to the header. A later link to an older release is incidental.
    identity = re.split(r"(?m)^\||^- Package ", record, maxsplit=1)[0]
    tag_path = r"/releases/tag/" + re.escape(tag)
    require(re.search(tag_path + r"\)", identity)
            or re.search(r"(?m)^- Release URL: https://\S+" + tag_path + r"[ \t]*$", identity),
            "release tag mismatch")
    require(re.search(r"(?im)(?:source|commit|^- Merge commit:)\s+`" + commit + r"`", identity),
            "source commit mismatch")
    hashes = []
    for row in record.splitlines():
        cells = [cell.strip(" \x60") for cell in row.split("|")]
        if row.startswith("|") and cells[1] == asset:
            hashes.append(cells[-2])
    hashes.extend(re.findall(r"(?m)^- Package \x60" + re.escape(asset) +
                             r"\x60:[^\n]*SHA256\s+\x60([a-f0-9]{64})\x60", record))
    require(hashes, "asset checksum missing")
    require(len(hashes) == 1, "asset checksum ambiguous")
    require(hashes[0] == checksum, "signed file checksum mismatch")


def records(config, report):
    registry = config["registry"]
    revision = fresh_commit(registry, "refs/remotes/origin/main")
    try:
        wing = json.loads(read(registry, revision, config["wing"]))
    except ERRORS as exc:
        raise ValueError(f"wing file unreadable ({error(exc)})") from exc
    links = wing["provenance"]["receipt_links"]
    require(isinstance(links, list), "unreadable receipt links")
    current, previous = config["current"], config["previous"]
    require(current["tag"] != previous["tag"], "previous release repeats candidate")
    for name, release in (("current", current), ("previous", previous)):
        try:
            if name == "current":
                require(Path(config["artifact"]).name == release["asset"], "wrong signed file")
                checksum = digest(config["artifact"])
            else:
                checksum = previous["sha256"]
            verify_receipt(registry, revision, links, release, checksum)
        except ERRORS as exc:
            report.append(f"{name} record: not checked or invalid ({error(exc)})")


def checkin(config, report):
    repo = config["repo"]
    main = fresh_commit(repo, config["main_ref"])
    previous = config["previous"]
    require(re.fullmatch("[a-f0-9]{40}", previous["commit"]), "invalid previous commit")
    git(repo, "merge-base", "--is-ancestor", previous["commit"], main)
    memory = ".thoth/memory.yaml"
    content = read(repo, main, memory)
    section = content.partition("## Session Decisions\n")[2]
    require(re.fullmatch(r"[\w.+-]+", previous["tag"]), "invalid previous tag")
    tag = re.escape(previous["tag"])
    start = len(content.splitlines()) - len(section.splitlines()) + 1
    for number, line in enumerate(section.splitlines(), start):
        if not line.startswith("# "):
            break
        match = re.fullmatch(r"# \d{4}-\d{2}-\d{2}: (.+)", line)
        if not match:
            continue
        note = match.group(1).strip()
        if note.startswith("{") or "auto-generated" in note.lower():
            continue
        if re.search(r"(?<![\w.-])" + tag + r"(?![\w.-])", note):
            if len(re.findall(r"[a-zA-Z]{2,}", re.sub(tag, "", note))) >= 2:
                # Check the commit introducing this line, not a date in a comment.
                blame = git(repo, "blame", "--porcelain", "-L", f"{number},+1",
                            main, "--", memory)
                git(repo, "merge-base", "--is-ancestor", previous["commit"], blame.split()[0])
                return
    report.append("memory: missing substantive check-in for " + previous["tag"])


def discover(repo, kind, main):
    if kind == "branches":
        return set(git(repo, "for-each-ref", "--format=%(refname:short)", "--no-merged",
                       main, "refs/heads").splitlines())
    listing = git(repo, "worktree", "list", "--porcelain", "-z")
    return {field.removeprefix("worktree ") for field in listing.split("\0")
            if field.startswith("worktree ")}


def leftovers(config, report, now):
    main = fresh_commit(config["repo"], config["main_ref"])
    census = config["inventory"]
    age = now - timestamp(census["observed_at"])
    require(timedelta(0) <= age <= timedelta(hours=1), "stale or future inventory")
    for kind in ("worktrees", "branches", "jobs", "directories"):
        items = census.get(kind)
        if not isinstance(items, list):
            report.append(f"{kind}: not checked")
            continue
        if kind in ("worktrees", "branches"):
            try:
                observed = discover(config["repo"], kind, main)
                for name in sorted(observed - {item["name"] for item in items}):
                    report.append(f"unknown owner: {kind} {name}")
            except ERRORS as exc:
                report.append(f"{kind}: not checked ({error(exc)})")
        for item in items:
            try:
                inspect(kind, item, config, report, now, main)
            except ERRORS as exc:
                report.append(f"{kind}: not checked ({error(exc)})")


def inspect(kind, item, config, report, now, main):
    name = item["name"]
    require(isinstance(name, str) and name.isprintable() and name.strip(), "invalid item name")
    owner = item.get("owner")
    require(owner is None or isinstance(owner, str), "invalid owner")
    if not owner or not owner.strip() or owner == "unknown":
        report.append(f"unknown owner: {kind} {name}")
        return
    if owner != config["lane"]:
        return
    if kind == "worktrees":
        require(git(name, "rev-parse", "--show-toplevel") == str(Path(name).resolve()),
                "worktree root unavailable")
        status = git(name, "status", "--porcelain", "--untracked-files=normal")
        unpushed = git(name, "rev-list", "--max-count=1", "HEAD", "--not", "--remotes")
        if not status and not unpushed:
            return
    elif kind == "branches":
        pending = git(config["repo"], "rev-list", "--max-count=1", "refs/heads/" + name,
                      "--not", main)
        if not pending or item["has_pr"] is True:
            return
        require(item["has_pr"] is False, "PR status unavailable")
    elif kind == "jobs":
        if item["failing"] is False:
            return
        require(item["failing"] is True, "job status unavailable")
    else:
        root = Path(name)
        require(root.is_dir(), "directory unavailable")
        if any(p.is_file() and p.stat().st_size for p in (root / "result.json", root / "summary.json")):
            return
    since = timestamp(item["since"])
    require(since <= now, "future observation")
    if now - since <= WEEK:
        return
    if item.get("reason", "").strip():
        if item.get("decision") == "dropped":
            return
        if item.get("decision") == "kept" and timestamp(item["until"]) > now:
            return
    report.append(f"{kind} {name} open since {since.date()}: finish, drop with reason or keep with reason and expiry")


def error(exc):
    if isinstance(exc, subprocess.CalledProcessError):
        return f"{Path(exc.cmd[0]).name} exit {exc.returncode}"
    return str(exc)[:200]


def evaluate(config, now, control=None):
    report = []
    for check in (records, checkin, leftovers):
        if control and control != check.__name__:
            continue
        try:
            if check == leftovers:
                check(config, report, now)
            else:
                check(config, report)
        except ERRORS as exc:
            report.append(f"{check.__name__}: not checked ({error(exc)})")
    return report


def urgent(config, now):
    item_id = config["approval"]
    require(re.fullmatch(r"[a-z0-9-]{1,200}", item_id), "invalid decision id")
    result = subprocess.run(["sirsi", "router", "show", item_id, "--json"],
                            check=True, text=True, capture_output=True, timeout=15)
    item = json.loads(result.stdout)
    expected = f"URGENT-REPAIR {config['product']} {config['current']['tag']}"
    require(item["Status"] == "open", "repair decision is closed")
    require(item["ID"] == item_id and item["From"] == "ra" and item["To"] == config["lane"]
            and item["Type"] == "decision" and item["Title"] == expected,
            "repair decision does not match sender, recipient, product or version")
    fields = {}
    for line in item["Instructions"].splitlines():
        name, _, value = line.partition(":")
        key = name.strip().lower()
        if key in ("reason", "open points", "end time"):
            require(key not in fields and value.strip(), "ambiguous or empty repair field")
            fields[key] = value.strip()
    issued = timestamp(item["Opened"])
    require(len(fields) == 3, "missing repair fields")
    end = timestamp(fields["end time"])
    require(issued <= now < end <= issued + timedelta(hours=24), "repair outside approval window")
    return f"Urgent repair approved by ra: {fields['reason']}. Open until {end}: {fields['open points']}"


def lane_repo(lane):
    registry = Path.home() / ".sirsi/registry/agents.json"
    agent = json.loads(registry.read_text())["agents"].get(lane)
    require(agent and agent["id"] == lane, "lane not checked: missing registry entry")
    repo = Path(agent["cwd"])
    require(repo.is_absolute() and repo.is_dir(), "lane not checked: folder unavailable")
    return str(repo)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("config", type=Path)
    parser.add_argument("--control", choices=["records", "checkin", "leftovers"])
    args = parser.parse_args()
    try:
        config = json.loads(args.config.read_text())
        require(isinstance(config["lane"], str) and config["lane"].strip(), "missing lane")
        if args.control != "records":
            config["repo"] = lane_repo(config["lane"])
        config.setdefault("main_ref", "refs/remotes/origin/main")
        now = datetime.now(timezone.utc)
        report = evaluate(config, now, args.control)
    except ERRORS as exc:
        print(f"not checked: {error(exc)}")
        return 2
    for line in report:
        print(line)
    unknown = sum(line.startswith("unknown owner:") for line in report)
    blocked = len(report) > unknown
    if config.get("approval") and blocked:
        try:
            print(f"{urgent(config, now)} (unknown owners: {unknown})")
            return 0
        except ERRORS as exc:
            print(f"repair not checked or invalid ({error(exc)})")
            blocked = True
    verdict = "Review required" if blocked else "Clear"
    print(f"{verdict} (unknown owners: {unknown})")
    return int(blocked)


if __name__ == "__main__":
    raise SystemExit(main())
