"""Run with python3 scripts/maat/test_release_controls.py."""
import contextlib
import hashlib
import io
import json
import sys
import tempfile
import unittest
from datetime import datetime, timedelta, timezone
from pathlib import Path
from unittest.mock import patch

import release_controls as gate


class Controls(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name).resolve()
        self.repo = self.root / "source"
        self.registry = self.root / "registry"
        self.now = datetime.now(timezone.utc)
        for repo in [self.repo, self.registry]:
            repo.mkdir()
            gate.git(repo, "init", "-b", "main")
            gate.git(repo, "remote", "add", "origin", str(repo))
            gate.git(repo, "config", "user.name", "Fixture")
            gate.git(repo, "config", "user.email", "fixture@example.invalid")
        self.memory = self.repo / ".thoth/memory.yaml"
        self.memory.parent.mkdir()
        self.memory.write_text("## Session Decisions\n")
        previous = self.commit(self.repo)
        self.memory.write_text("## Session Decisions\n# 2026-01-01: v1.0 restored receipt readback\n")
        current = self.commit(self.repo)
        artifact = self.root / "bundle.pkg"
        artifact.write_bytes(b"fixture")
        self.config = dict(lane="sample", product="sample", main_ref="refs/remotes/origin/main", repo=str(self.repo), registry=str(self.registry),
                           wing="wings/sample.json", artifact=str(artifact),
                           inventory=dict(observed_at=self.now.isoformat(), worktrees=[dict(name=str(self.repo), owner="sample")],
                                          branches=[], jobs=[], directories=[]))
        self.links = []
        for key, tag, commit in [("current", "v1.1", current), ("previous", "v1.0", previous)]:
            path = f"docs/releases/{tag}.md"
            sha = hashlib.sha256(b"fixture").hexdigest()
            self.config[key] = dict(tag=tag, commit=commit, receipt=path, asset=artifact.name, sha256=sha)
            self.links.append("sirsi-stacklab:" + path)
            receipt = self.registry / path
            receipt.parent.mkdir(parents=True, exist_ok=True)
            receipt.write_text(f"[{tag}](https://example.org/releases/tag/{tag})\n"
                               f"Exact tag commit \x60{commit}\x60\n| bundle.pkg | 7 | {sha} |\n")
        self.wing = self.registry / self.config["wing"]
        self.wing.parent.mkdir()
        self.pin(self.links)

    def pin(self, links):
        self.wing.write_text(json.dumps({"provenance": {"receipt_links": links}}))
        self.commit(self.registry)

    def commit(self, repo):
        gate.git(repo, "add", ".")
        gate.git(repo, "commit", "-qm", "fixture")
        gate.git(repo, "update-ref", "refs/remotes/origin/main", "HEAD")
        return gate.git(repo, "rev-parse", "HEAD")

    def check(self):
        return gate.evaluate(self.config, self.now)

    def test_clean(self):
        self.assertEqual(self.check(), [])

    def test_missing_pin_and_missing_record(self):
        self.pin(self.links[1:])
        self.assertIn("wing lacks receipt pin", self.check()[0])
        (self.registry / self.config["previous"]["receipt"]).unlink()
        self.pin(self.links)
        self.assertIn("receipt missing or unreadable", self.check()[0])

    def test_historical_receipt_identity(self):
        release = self.config["previous"]
        path = self.registry / release["receipt"]
        header = (f"- Merge commit: `{release['commit']}`\n"
                  f"- Release metadata commit: `{'a' * 40}`\n"
                  f"- Release URL: https://example.org/releases/tag/{release['tag']}\n")
        table = f"| `bundle.pkg` | `{release['sha256']}` |\n"
        for identity, reason in [
            (header, None),
            (header.replace("v1.0", "v1.01"), "release tag mismatch"),
            (header.replace(release["commit"], "b" * 40), "source commit mismatch"),
            (header.replace("- Merge commit:", "- Other commit:"), "source commit mismatch"),
        ]:
            with self.subTest(reason=reason):
                path.write_text(identity + table)
                self.commit(self.registry)
                report = gate.evaluate(self.config, self.now, "records")
                if reason:
                    self.assertIn(reason, report[0])
                else:
                    self.assertEqual(report, [])

    def test_records_without_lane_checkout(self):
        config = self.root / "local.json"
        self.config.pop("repo")
        config.write_text(json.dumps(self.config))
        with patch.object(sys, "argv", ["check", str(config), "--control", "records"]), \
                patch.object(gate, "lane_repo") as lookup, \
                contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(gate.main(), 0)
            self.pin(self.links[1:])
            self.assertEqual(gate.main(), 1)
            lookup.assert_not_called()

    def test_wrong_file_bytes(self):
        Path(self.config["artifact"]).write_bytes(b"different")
        self.assertIn("signed file checksum mismatch", self.check()[0])

    def test_memory_before_release_and_empty_automation(self):
        self.memory.write_text("## Session Decisions\n# 2026-01-01: v1.0 auto-generated\n")
        self.commit(self.repo)
        self.assertIn("memory", self.check()[0])
        self.memory.write_text("## Session Decisions\n# 2026-01-01: v1.0 real release note\n")
        self.commit(self.repo)
        self.config["previous"]["commit"] = self.commit_after_note()
        self.assertTrue(any("checkin" in line for line in self.check()))

    def commit_after_note(self):
        (self.repo / "version").write_text("1.0")
        return self.commit(self.repo)

    def test_dirty_worktree_age_and_ownership(self):
        changed = self.repo / "untracked"
        changed.write_text("retain")
        item = dict(name=str(self.repo), owner="sample", since=(self.now - gate.WEEK).isoformat())
        self.config["inventory"]["worktrees"] = [item]
        self.assertEqual(self.check(), [])
        item["since"] = (self.now - timedelta(days=8)).isoformat()
        self.assertIn("worktrees", self.check()[0])
        item.update(decision="kept", reason="pending review", until=(self.now + gate.WEEK).isoformat())
        self.assertEqual(self.check(), [])
        item["until"] = self.now.isoformat()
        self.assertIn("worktrees", self.check()[0])
        item["owner"] = "unknown"
        self.assertIn("unknown owner", self.check()[0])
        self.assertEqual(changed.read_text(), "retain")

    def test_incomplete_inventory_and_other_open_items(self):
        inventory = self.config["inventory"]
        old = dict(owner="sample", since=(self.now - timedelta(days=8)).isoformat())
        inventory["jobs"] = [dict(old, name="build", failing=True)]
        inventory["directories"] = [dict(old, name=str(self.root))]
        del inventory["branches"]
        self.assertEqual(len(self.check()), 3)
        inventory["jobs"][0].update(decision="dropped", reason="retired")
        (self.root / "result.json").write_text("{}")
        self.assertEqual(self.check(), ["branches: not checked"])

    def test_branch_without_pr(self):
        gate.git(self.repo, "checkout", "-qb", "extra")
        (self.repo / "notes").write_text("unmerged")
        gate.git(self.repo, "add", "notes")
        gate.git(self.repo, "commit", "-qm", "pending")
        gate.git(self.repo, "update-ref", "refs/remotes/origin/extra", "HEAD")
        item = dict(name="extra", owner="sample", has_pr=False,
                    since=(self.now - timedelta(days=8)).isoformat())
        self.config["inventory"]["branches"].append(item)
        self.assertIn("branches extra", self.check()[0])
        item["has_pr"] = True
        self.assertEqual(self.check(), [])

    def test_urgent_repair_expiry(self):
        self.config["approval"] = "20261227-020000-sample-decision"
        approval = dict(ID=self.config["approval"], From="ra", To="sample", Type="decision", Status="open",
                        Title="URGENT-REPAIR sample v1.1", Opened=self.now.isoformat(),
                        Instructions="Reason: restore access\nOpen points: follow up\nEnd time: " +
                                     (self.now + timedelta(hours=24)).isoformat())
        with patch.object(gate.subprocess, "run") as run:
            run.return_value.stdout = json.dumps(approval)
            self.assertIn("Open until", gate.urgent(self.config, self.now))
            run.assert_called_once_with(["sirsi", "router", "show", self.config["approval"], "--json"],
                                        check=True, text=True, capture_output=True, timeout=15)
            with self.assertRaises(ValueError):
                gate.urgent(self.config, self.now + timedelta(hours=24))
            for field in ("From", "To", "Type", "Title", "ID", "Instructions", "Status"):
                run.return_value.stdout = json.dumps({**approval, field: "other"})
                with self.assertRaises(ValueError, msg=field):
                    gate.urgent(self.config, self.now)

    def test_bad_wing_and_negative_reasons(self):
        self.wing.write_text("{")
        self.commit(self.registry)
        self.assertIn("wing file unreadable", self.check()[0])

    def test_registry_entry_required(self):
        registry = self.root / ".sirsi/registry/agents.json"
        registry.parent.mkdir(parents=True)
        registry.write_text(json.dumps({"agents": {"sample": {"id": "sample", "cwd": str(self.repo)}}}))
        with patch.object(Path, "home", return_value=self.root):
            self.assertEqual(gate.lane_repo("sample"), str(self.repo))
            with self.assertRaisesRegex(ValueError, "missing registry entry"):
                gate.lane_repo("other")

    def test_duration_above_limit(self):
        self.config["approval"] = "20261227-020000-sample-decision"
        with patch.object(gate.subprocess, "run") as run:
            run.return_value.stdout = json.dumps(dict(
                ID=self.config["approval"], From="ra", To="sample", Type="decision", Status="open",
                Title="URGENT-REPAIR sample v1.1", Opened=self.now.isoformat(),
                Instructions="Reason: repair\nOpen points: review\nEnd time: " +
                             (self.now + timedelta(hours=25)).isoformat()))
            with self.assertRaisesRegex(ValueError, "outside approval window"):
                gate.urgent(self.config, self.now)

    def test_stale_and_unreachable_tracking_refs(self):
        gate.git(self.repo, "update-ref", "refs/remotes/origin/main", "HEAD^")
        self.pin(self.links[1:])
        gate.git(self.registry, "update-ref", "refs/remotes/origin/main", "HEAD^")
        results = self.check()
        self.assertEqual(len(results), 3)
        self.assertTrue(all("stale refs/remotes/origin/main" in line for line in results))
        gate.git(self.registry, "remote", "set-url", "origin", str(self.root / "absent"))
        self.assertIn("origin unreachable", self.check()[0])

    def test_alternative_branch_and_unknown_count(self):
        gate.git(self.repo, "branch", "integration", "HEAD")
        gate.git(self.repo, "update-ref", "refs/remotes/origin/integration", "HEAD")
        self.config["main_ref"] = "refs/remotes/origin/integration"
        self.config["inventory"]["worktrees"] = []
        config = self.root / "local.json"
        config.write_text(json.dumps(self.config))
        with patch.object(sys, "argv", ["check", str(config)]), \
                patch.object(gate, "lane_repo", return_value=str(self.repo)), \
                contextlib.redirect_stdout(io.StringIO()) as output:
            self.assertEqual(gate.main(), 0)
        self.assertIn("Clear (unknown owners: 1)", output.getvalue())

    def test_cli_reports_every_control(self):
        config = self.root / "local.json"
        config.write_text(json.dumps(dict(self.config, registry="", repo="", inventory={})))
        with patch.object(sys, "argv", ["check", str(config)]), \
                patch.object(gate, "lane_repo", return_value=""), \
                contextlib.redirect_stdout(io.StringIO()) as output:
            self.assertEqual(gate.main(), 1)
        for name in ("records", "checkin", "leftovers"):
            self.assertIn(name + ": not checked", output.getvalue())


if __name__ == "__main__":
    unittest.main()
