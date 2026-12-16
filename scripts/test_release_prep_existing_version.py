import pathlib
import subprocess
import tempfile
import unittest

SCRIPT = pathlib.Path(__file__).with_name("release-prep-changelog.py")


class ExistingVersionTest(unittest.TestCase):
    def fixture(self, changelog=None, canon=None):
        fixture = tempfile.TemporaryDirectory(prefix="pantheon-release-prep-test-")
        self.addCleanup(fixture.cleanup)
        root = pathlib.Path(fixture.name)
        (root / "docs/stacklab/pantheon-pt/canon").mkdir(parents=True)
        (root / "CHANGELOG.md").write_text(changelog or (
            "# Changelog\n\n## [Unreleased]\n\n- Later fix\n\n"
            "## [0.24.183] — 2026-11-29\n\n- Existing release note\n\n"
            "## [0.24.182] — 2026-11-28\n\n- Historical note\n"))
        (root / "docs/stacklab/pantheon-pt/canon/CHANGELOG.md").write_text(canon or (
            "# Canon\n\n## 2026-11-29 — v0.24.183 release candidate\n\n"
            "- Existing release note\n\n## 2026-11-28 — v0.24.182 release candidate\n\n- Historical note\n"))
        return root

    def run_prep(self, root, *args):
        return subprocess.run(["python3", str(SCRIPT), "0.24.183", *args], cwd=root,
                              capture_output=True, text=True)

    def test_explicit_refresh_preserves_existing_notes_without_duplicate_headings(self):
        root = self.fixture()
        result = self.run_prep(root, "--refresh-unpublished")
        self.assertEqual(result.returncode, 0, result.stderr)
        changelog = (root / "CHANGELOG.md").read_text()
        canon = (root / "docs/stacklab/pantheon-pt/canon/CHANGELOG.md").read_text()
        self.assertEqual(changelog.count("## [0.24.183]"), 1)
        self.assertEqual(canon.count("v0.24.183 release candidate"), 1)
        for text in (changelog, canon):
            self.assertIn("Later fix", text)
            self.assertIn("Existing release note", text)
            self.assertIn("Historical note", text)

    def test_reference_paragraph_stays_with_its_change(self):
        root = self.fixture(changelog=("# Changelog\n\n## [Unreleased]\n\n"
                                       "- **First change** Details.\n\nRefs: ADR-065, A35\n\n"
                                       "- Second change\n\n"
                                       "## [0.24.183] — 2026-11-29\n\n- Existing release note\n"))
        result = self.run_prep(root, "--refresh-unpublished")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout.strip(), "2 bullets")
        changelog = (root / "CHANGELOG.md").read_text()
        canon = (root / "docs/stacklab/pantheon-pt/canon/CHANGELOG.md").read_text()
        self.assertIn("  Refs: ADR-065, A35", changelog)
        self.assertNotIn("- Refs:", changelog)
        self.assertNotIn("- Refs:", canon)
        self.assertIn("- First change", canon)

    def test_existing_version_without_explicit_refresh_is_refused_without_writes(self):
        root = self.fixture()
        before = (root / "CHANGELOG.md").read_bytes()
        result = self.run_prep(root)
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual((root / "CHANGELOG.md").read_bytes(), before)
        self.assertFalse((root / "VERSION").exists())

    def test_refresh_refuses_a_nonlatest_version_without_writes(self):
        root = self.fixture(changelog=("# Changelog\n\n## [Unreleased]\n\n- Later fix\n\n"
                                       "## [0.24.184] — today\n\n- Newer\n\n"
                                       "## [0.24.183] — earlier\n\n- Existing\n"))
        before = (root / "CHANGELOG.md").read_bytes()
        self.assertNotEqual(self.run_prep(root, "--refresh-unpublished").returncode, 0)
        self.assertEqual((root / "CHANGELOG.md").read_bytes(), before)

    def test_refresh_refuses_ambiguous_canon_before_writing(self):
        root = self.fixture(canon="# Canon\n\n## Other version\n\n- Unknown\n")
        before = (root / "CHANGELOG.md").read_bytes()
        canon = root / "docs/stacklab/pantheon-pt/canon/CHANGELOG.md"
        canon_before = canon.read_bytes()
        self.assertNotEqual(self.run_prep(root, "--refresh-unpublished").returncode, 0)
        self.assertEqual((root / "CHANGELOG.md").read_bytes(), before)
        self.assertEqual(canon.read_bytes(), canon_before)
        self.assertFalse((root / "VERSION").exists())

    def test_refresh_refuses_duplicate_version_sections(self):
        root = self.fixture(changelog=("# Changelog\n\n## [Unreleased]\n\n- Later fix\n\n"
                                       "## [0.24.183] — first\n\n- Existing\n\n"
                                       "## [0.24.183] — duplicate\n\n- Existing too\n"))
        before = (root / "CHANGELOG.md").read_bytes()
        self.assertNotEqual(self.run_prep(root, "--refresh-unpublished").returncode, 0)
        self.assertEqual((root / "CHANGELOG.md").read_bytes(), before)

    def test_remote_tag_probe_distinguishes_absent_from_query_failure(self):
        train = pathlib.Path(__file__).with_name("release-train.sh").read_text()
        fragment = "tag_probe=0\n" + train.split("tag_probe=0\n", 1)[1].split("\nesac\n", 1)[0] + "\nesac\n"
        for status, should_continue in ((0, False), (2, True), (128, False)):
            shell = (f"VERSION=0.24.183\ngit() {{ return {status}; }}\n"
                     "die() { echo \"$*\"; exit 71; }\n" + fragment + "echo continued\n")
            result = subprocess.run(["bash", "-c", shell], capture_output=True, text=True)
            self.assertEqual(result.returncode == 0, should_continue, result.stdout)


if __name__ == "__main__":
    unittest.main()
