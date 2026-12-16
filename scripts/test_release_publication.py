"""Inert publication state fixtures. No gh, Apple tool, network, or app runs."""
import importlib.util
import json
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest import mock

SPEC = importlib.util.spec_from_file_location(
    "release_publication", Path(__file__).with_name("publish-release-assets.py"))
publication = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(publication)
VERSION = "0.24.999"
HEAD = "a" * 40
NAMES = ["SirsiPantheon-" + VERSION + "-arm64." + ext for ext in ("dmg", "pkg")]
PAYLOADS = dict(zip(NAMES, (b"owned inert dmg", b"owned inert pkg")))
EXPECTED_INLINE_REQUIREMENT = (
    '=anchor apple generic and certificate leaf[subject.OU] = "9D382WV988" '
    'and certificate 1[field.1.2.840.113635.100.6.2.6] exists '
    'and certificate leaf[field.1.2.840.113635.100.6.1.13] exists')


class FakeGH:
    """A deterministic in-process gh transport; all other commands are fake too."""
    def __init__(self, draft=None, assets=None):
        self.draft = draft
        self.assets = dict(assets or {})
        self.calls = []
        self.fail = None
        self.download_directories = []
        self.release_id = 314
        self.hide_draft = True  # Actual private-draft tag lookup may404.
        self.discovery = None
        self.discovery_pages = None
        self.create_response = None

    def __call__(self, argv):
        self.calls.append(list(argv))
        self.assert_no_overwrite(argv)
        out, err, code = b"", b"", 0
        if argv[0] == "git":
            head = "b" * 40 if self.fail == "tag" else HEAD
            out = ("f" * 40 + "\trefs/tags/v" + VERSION + "\n" + head +
                   "\trefs/tags/v" + VERSION + "^{}\n").encode()
        elif argv[0] == "/usr/bin/codesign":
            expected = ["/usr/bin/codesign", "--verify"]
            if argv[-1].endswith(".app"):
                expected.append("--deep")
            expected += ["--strict", "-R", EXPECTED_INLINE_REQUIREMENT, argv[-1]]
            if argv != expected:
                raise AssertionError("codesign must receive exact inline requirement argv")
            if self.fail == "signature":
                code = 1
        elif argv[0] == "/usr/sbin/pkgutil":
            team = "FOREIGNTEAM" if self.fail == "installer" else publication.TEAM
            out = ("Status: signed by a developer certificate issued by Apple\n"
                   "Developer ID Installer: Owned Fixture (" + team + ")\n").encode()
        elif argv[0] == "/usr/bin/xcrun":
            is_app = argv[-1].endswith(".app")
            if (self.fail == "staple" and not is_app) or (self.fail == "app-staple" and is_app):
                code = 1
        elif self.is_create(argv) and argv[:2] == ["gh", "api"]:
            expected = [
                "gh", "api", "--hostname", "github.com", "--include", "--method", "POST",
                "--jq", "{id,tag_name,draft}", "-f", "tag_name=v" + VERSION,
                "-f", "target_commitish=" + HEAD, "-f", "name=Sirsi Pantheon " + VERSION,
                "-F", "draft=true", "-F", "generate_release_notes=true",
                "repos/" + publication.REPO + "/releases"]
            if argv != expected or self.draft is not None:
                raise AssertionError("must create exactly one private source-bound draft")
            self.draft = True
            if self.fail == "create-unknown":
                return subprocess.CompletedProcess(argv, 1, b"", b"inert transport interrupted")
            identity = (self.create_response if self.create_response is not None else
                        {"id": self.release_id, "tag_name": "v" + VERSION, "draft": True})
            out = b"HTTP/2.0 201 Created\r\n\r\n" + json.dumps(identity).encode()
        elif argv[:2] == ["gh", "api"]:
            if self.fail == "lookup":
                return subprocess.CompletedProcess(argv, 1, b"HTTP/2.0 503 Unavailable\r\n\r\n{}", b"")
            endpoint = argv[-1]
            release_root = "repos/" + publication.REPO + "/releases"
            if endpoint.startswith(release_root + "?"):
                base = ["gh", "api", "--hostname", "github.com", "--include"]
                if "--jq" in argv and argv != base + ["--jq", "map({id,tag_name,draft})", endpoint]:
                    raise AssertionError("discovery must use the exact metadata-only projection argv")
                if "--jq" not in argv and argv != base + [endpoint]:
                    raise AssertionError("unexpected discovery argv")
                if self.fail == "discovery":
                    return subprocess.CompletedProcess(argv, 1, b"HTTP/2.0 403 Forbidden\r\n\r\n{}", b"")
                page = int(endpoint.rsplit("page=", 1)[1])
                data = (self.discovery_pages.get(page, []) if self.discovery_pages is not None else
                        self.discovery if self.discovery is not None else
                        [] if self.draft is None else [self.metadata()])
                # Simulate gh's exact --jq projection, not a smaller synthetic
                # source response: historical bodies/assets really exist here.
                if "--jq" in argv and isinstance(data, list):
                    data = [{key: value.get(key) for key in ("id", "tag_name", "draft")}
                            if isinstance(value, dict) else value for value in data]
                body = json.dumps(data).encode()
                if self.fail == "discovery-headerless":
                    return subprocess.CompletedProcess(argv, 0, body, b"")
                if self.fail == "discovery-status":
                    return subprocess.CompletedProcess(argv, 0, b"HTTP/2.0 503 Unavailable\r\n\r\n" + body, b"")
                return subprocess.CompletedProcess(argv, 0, b"HTTP/2.0 200 OK\r\n\r\n" + body, b"")
            if argv != ["gh", "api", "--hostname", "github.com", "--include", endpoint]:
                raise AssertionError("selected-ID/tag metadata must remain full and unprojected")
            tag_lookup = endpoint == release_root + "/tags/v" + VERSION
            id_lookup = endpoint == release_root + "/" + str(self.release_id)
            if not (tag_lookup or id_lookup):
                raise AssertionError("unexpected release metadata endpoint " + endpoint)
            if self.draft is None or (tag_lookup and self.hide_draft and self.draft):
                if self.fail == "stderr-404":
                    return subprocess.CompletedProcess(argv, 1, b"", b"gh: Not Found (HTTP 404)\n")
                return subprocess.CompletedProcess(argv, 1, b"HTTP/2.0 404 Not Found\r\n\r\n{}", b"")
            if id_lookup and self.fail == "id-missing":
                return subprocess.CompletedProcess(argv, 1, b"HTTP/2.0 404 Not Found\r\n\r\n{}", b"")
            data = self.metadata()
            if id_lookup and self.fail == "id-drift":
                data["id"] += 1
            if id_lookup and self.fail == "tag-drift":
                data["tag_name"] = "v0.0.0"
            if self.fail == "duplicate":
                data["assets"] = [data["assets"][0], data["assets"][0]]
            out = b"HTTP/2.0 200 OK\r\n\r\n" + json.dumps(data).encode()
        elif argv[:3] == ["gh", "release", "create"]:
            if "--draft" not in argv or self.draft is not None:
                raise AssertionError("must create only an absent draft")
            self.draft = True
        elif argv[:3] == ["gh", "release", "upload"]:
            if self.draft is not True:
                raise AssertionError("never upload to a public release")
            path = Path(argv[-1])
            if path.name in self.assets:
                raise AssertionError("never overwrite an existing asset")
            if self.fail == "partial-upload" and path.name.endswith(".pkg"):
                code = 1
            else:
                self.assets[path.name] = path.read_bytes()
        elif argv[:3] == ["gh", "release", "download"]:
            name = argv[argv.index("--pattern") + 1]
            directory = Path(argv[argv.index("--dir") + 1])
            self.download_directories.append(directory)
            data = self.assets[name]
            if self.fail == "readback":
                data = b"x" * len(data)
            (directory / name).write_bytes(data)
        elif argv[:3] == ["gh", "release", "edit"]:
            if argv[-1] != "--draft=false" or self.draft is not True or self.assets != PAYLOADS:
                raise AssertionError("publish requires the exact owned pair")
            downloads = [a[a.index("--pattern") + 1] for a in self.calls if a[:3] == ["gh", "release", "download"]]
            if not all(n in downloads for n in NAMES):
                raise AssertionError("publish occurred before paired byte readback")
            self.draft = False
            if self.fail == "publish-unknown":
                code = 1  # Remote accepted, but transport could not confirm it.
        else:
            raise AssertionError("unexpected process/command: " + repr(argv))
        return subprocess.CompletedProcess(argv, code, out, err)

    def metadata(self):
        return {"id": self.release_id, "tag_name": "v" + VERSION, "draft": self.draft,
                "assets": [{"name": name, "size": len(value), "state": "uploaded"}
                           for name, value in self.assets.items()]}

    @staticmethod
    def assert_no_overwrite(argv):
        if "--clobber" in argv or argv[:3] == ["gh", "release", "delete-asset"]:
            raise AssertionError("destructive publication route")

    def mutations(self):
        return [a for a in self.calls if self.is_create(a) or
                (a[:2] == ["gh", "release"] and a[2] in ("upload", "edit"))]

    @staticmethod
    def is_create(argv):
        return (argv[:3] == ["gh", "release", "create"] or
                (argv[:2] == ["gh", "api"] and "--method" in argv and
                 argv[argv.index("--method") + 1] == "POST"))

    def mutation_kinds(self):
        return ["create" if self.is_create(a) else a[2] for a in self.mutations()]


class ReleasePublicationTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(prefix="owned-publication-fixture-")
        self.addCleanup(self.tmp.cleanup)
        self.directory = Path(self.tmp.name)
        for name, data in PAYLOADS.items():
            (self.directory / name).write_bytes(data)
        # Even an accidental omitted fake-run seam cannot execute production
        # commands or reach a host/network during these fixtures.
        guard = mock.patch.object(publication.subprocess, "run", side_effect=AssertionError("real process forbidden"))
        guard.start()
        self.addCleanup(guard.stop)

    def publish(self, fake):
        record = {}
        publication.publish(VERSION, HEAD, self.directory, self.directory / "inert.app", record, run=fake)
        self.assertTrue(all(not d.exists() for d in fake.download_directories))
        return record

    def test_new_release_is_draft_until_paired_verified_readback(self):
        fake = FakeGH()
        result = self.publish(fake)
        self.assertFalse(fake.draft)
        self.assertEqual(result["prepublication_readback"], result["assets"])
        self.assertEqual(len(result["verification"]), 6)
        self.assertEqual([a for a in fake.calls if a[0] == "/usr/bin/codesign"], [
            ["/usr/bin/codesign", "--verify", "--deep", "--strict", "-R", EXPECTED_INLINE_REQUIREMENT,
             str(self.directory / "inert.app")],
            ["/usr/bin/codesign", "--verify", "--strict", "-R", EXPECTED_INLINE_REQUIREMENT,
             str(self.directory / NAMES[0])],
        ])
        self.assertEqual(fake.mutation_kinds(), ["create", "upload", "upload", "edit"])

    def test_unstapled_app_refuses_before_any_publication_mutation(self):
        fake = FakeGH()
        fake.fail = "app-staple"
        with self.assertRaises(publication.Refusal):
            self.publish(fake)
        self.assertEqual(fake.mutations(), [])

    def test_partial_upload_failure_keeps_draft_and_retry_resumes_without_overwrite(self):
        fake = FakeGH()
        fake.fail = "partial-upload"
        with self.assertRaises(publication.Refusal):
            self.publish(fake)
        self.assertTrue(fake.draft)
        self.assertEqual(fake.assets, {NAMES[0]: PAYLOADS[NAMES[0]]})
        self.assertFalse(any(a[2] == "edit" for a in fake.mutations()))
        fake.calls.clear()
        fake.fail = None
        self.publish(fake)
        uploads = [a for a in fake.mutations() if a[2] == "upload"]
        self.assertEqual([Path(a[-1]).name for a in uploads], [NAMES[1]])

    def test_existing_complete_draft_is_verified_then_published_without_upload(self):
        fake = FakeGH(True, PAYLOADS)
        self.publish(fake)
        self.assertEqual([a[2] for a in fake.mutations()], ["edit"])

    def test_private_draft_404_resumes_same_exact_id_without_duplicate_creation(self):
        fake = FakeGH(True)
        result = self.publish(fake)
        self.assertEqual(result["release_id"], 314)
        self.assertEqual([a[2] for a in fake.mutations()], ["upload", "upload", "edit"])
        apis = [a[-1] for a in fake.calls if a[:2] == ["gh", "api"]]
        self.assertIn("repos/" + publication.REPO + "/releases?per_page=100&page=1", apis)
        self.assertGreaterEqual(apis.count("repos/" + publication.REPO + "/releases/314"), 4)
        self.assertFalse(fake.draft)

    def test_private_draft_identity_or_discovery_refusal_never_mutates(self):
        for defect in ("discovery", "id-missing", "id-drift", "tag-drift"):
            with self.subTest(defect=defect):
                fake = FakeGH(True)
                fake.fail = defect
                with self.assertRaises(publication.Refusal):
                    self.publish(fake)
                self.assertEqual(fake.mutations(), [])

    def test_duplicate_same_tag_private_records_refuse_before_creation_or_upload(self):
        fake = FakeGH(True)
        fake.discovery = [fake.metadata(), {**fake.metadata(), "id": 315}]
        with self.assertRaisesRegex(publication.Refusal, "duplicate exact-tag"):
            self.publish(fake)
        self.assertEqual(fake.mutations(), [])

    def test_malformed_or_incomplete_discovery_does_not_prove_absence(self):
        for records in ({"not": "a list"}, [{"id": True, "tag_name": "v" + VERSION, "draft": True}],
                        [{"id": 1, "tag_name": "unrelated", "draft": None}]):
            with self.subTest(records=records):
                fake = FakeGH()
                fake.discovery = records
                with self.assertRaises(publication.Refusal):
                    self.publish(fake)
                self.assertEqual(fake.mutations(), [])
        fake = FakeGH()
        fake.discovery = [{"id": i + 1, "tag_name": "unrelated", "draft": False} for i in range(100)]
        # Repeated page identities are ambiguous rather than absent.
        with self.assertRaisesRegex(publication.Refusal, "ambiguous"):
            self.publish(fake)
        self.assertEqual(fake.mutations(), [])

    def test_draft_exact_id_disappearing_after_readback_never_recreates(self):
        fake = FakeGH(True)
        original = fake.__call__
        count = 0

        def disappear(argv):
            nonlocal count
            if argv[:2] == ["gh", "api"] and argv[-1].endswith("/releases/314"):
                count += 1
                if count == 2:
                    fake.fail = "id-missing"
            return original(argv)

        with self.assertRaises(publication.Refusal):
            publication.publish(VERSION, HEAD, self.directory, self.directory / "inert.app", {}, run=disappear)
        self.assertEqual(fake.mutations(), [])

    def test_private_draft_on_second_page_and_complete_absence_bound(self):
        first = [{"id": i + 1000, "tag_name": "unrelated", "draft": False} for i in range(100)]
        fake = FakeGH(True, PAYLOADS)
        fake.discovery_pages = {1: first, 2: [fake.metadata()]}
        result = self.publish(fake)
        self.assertEqual(result["release_id"], 314)
        self.assertEqual([a[2] for a in fake.mutations()], ["edit"])
        self.assertTrue(any(a[-1].endswith("?per_page=100&page=2") for a in fake.calls))

        fake = FakeGH()
        fake.discovery_pages = {
            page: [{"id": page * 1000 + i, "tag_name": "unrelated", "draft": False} for i in range(100)]
            for page in range(1, publication.MAX_RELEASE_PAGES + 1)
        }
        with self.assertRaisesRegex(publication.Refusal, "incomplete at bound"):
            self.publish(fake)
        self.assertEqual(fake.mutations(), [])
        pages = [a for a in fake.calls if a[:2] == ["gh", "api"] and "?per_page=" in a[-1]]
        self.assertEqual(len(pages), publication.MAX_RELEASE_PAGES)

    def heavy_history(self):
        # All100 historical records retain their large body/asset metadata in
        # the fake source. Only the exact list projection fits the unchanged cap.
        records = [{"id": 1000 + i, "tag_name": "v0.0." + str(i), "draft": False,
                    "body": "inert historical metadata " + "h" * 21000,
                    "assets": [{"name": "historical-private-fixture", "url": "inert-not-requested"}]} for i in range(100)]
        self.assertGreater(len(json.dumps(records).encode()), 1024 * 1024)
        projected = [{key: item[key] for key in ("id", "tag_name", "draft")} for item in records]
        self.assertLess(len(json.dumps(projected).encode()) + 100, 1024 * 1024)
        return records

    def test_created_draft_identity_survives_postcreate_ambiguous_pages(self):
        history = self.heavy_history()

        class MovingCreatedDraftGH(FakeGH):
            def __init__(self):
                super().__init__()
                self.discovery_pages = {1: history, 2: []}

            def __call__(self, argv):
                root = "repos/" + publication.REPO + "/releases"
                if (self.draft is True and argv[:2] == ["gh", "api"] and
                        argv[-1].startswith(root + "?")):
                    # A post-create list walk cannot provide stable identity:
                    # repeat a boundary page, matching the live error class.
                    self.discovery_pages = {1: history, 2: history}
                return super().__call__(argv)

        fake = MovingCreatedDraftGH()
        result = self.publish(fake)
        self.assertEqual(result["release_id"], fake.release_id)
        self.assertEqual(result["status"], "published_verified_pair")
        self.assertEqual(fake.assets, PAYLOADS)
        self.assertEqual(len([a for a in fake.calls if "?per_page=" in a[-1]]), 2)

    def test_creation_identity_invalid_never_rediscovers_uploads_or_recreates(self):
        valid = {"id": 314, "tag_name": "v" + VERSION, "draft": True}
        variants = [[], {}, {**valid, "id": True}, {**valid, "id": 0},
                    {**valid, "id": -1}, {**valid, "id": 314.0},
                    {**valid, "id": "314"}, {**valid, "tag_name": "v0.0.0"},
                    {**valid, "draft": False}, {**valid, "draft": 1},
                    {**valid, "unexpected": "refuse"}]
        for identity in variants:
            with self.subTest(identity=identity):
                fake = FakeGH()
                fake.create_response = identity
                record = {}
                with self.assertRaisesRegex(publication.Refusal, "creation identity invalid"):
                    publication.publish(VERSION, HEAD, self.directory,
                                        self.directory / "inert.app", record, run=fake)
                self.assertTrue(record["creation_attempted"])
                self.assertEqual(record["creation_outcome"], "unknown")
                self.assertIsNone(record["published"])
                self.assertEqual(fake.mutation_kinds(), ["create"])
                self.assertEqual(fake.assets, {})
                self.assertEqual(len([a for a in fake.calls if "?per_page=" in a[-1]]), 1)

    def test_unknown_creation_preserves_unknown_and_does_not_repeat_mutation(self):
        fake = FakeGH()
        fake.fail = "create-unknown"
        record = {}
        with self.assertRaises(publication.Refusal):
            publication.publish(VERSION, HEAD, self.directory,
                                self.directory / "inert.app", record, run=fake)
        self.assertTrue(fake.draft)  # Server may have accepted the one POST.
        self.assertTrue(record["creation_attempted"])
        self.assertIsNone(record["published"])
        self.assertEqual(record["creation_outcome"], "unknown")
        self.assertNotIn("release_id", record)
        self.assertEqual(fake.mutation_kinds(), ["create"])
        self.assertFalse(record["publish_attempted"])

    def test_creation_http_status_and_json_must_be_observed_before_id_binding(self):
        for response in (b'HTTP/2.0 200 OK\r\n\r\n{}',
                         b'HTTP/2.0 201 Created\r\n\r\nnot-json',
                         b'HTTP/2.0 201 Created\r\n\r\nnull'):
            with self.subTest(response=response):
                fake = FakeGH()
                original = fake.__call__

                def malformed(argv):
                    result = original(argv)
                    if fake.is_create(argv):
                        return subprocess.CompletedProcess(argv, 0, response, b"")
                    return result

                record = {}
                with self.assertRaises(publication.Refusal):
                    publication.publish(VERSION, HEAD, self.directory,
                                        self.directory / "inert.app", record, run=malformed)
                self.assertIsNone(record["published"])
                self.assertNotIn("release_id", record)
                self.assertEqual(fake.mutation_kinds(), ["create"])

    def test_created_id_disappearance_or_drift_never_falls_back_to_discovery(self):
        for defect in ("id-missing", "id-drift", "tag-drift"):
            with self.subTest(defect=defect):
                fake = FakeGH()
                fake.fail = defect
                record = {}
                with self.assertRaises(publication.Refusal):
                    publication.publish(VERSION, HEAD, self.directory,
                                        self.directory / "inert.app", record, run=fake)
                self.assertEqual(record["release_id"], 314)
                self.assertEqual(record["creation_outcome"], "draft_identity_received")
                self.assertIsNone(record["published"])
                self.assertEqual(fake.mutation_kinds(), ["create"])
                self.assertEqual(len([a for a in fake.calls if "?per_page=" in a[-1]]), 1)

    def test_remote_tag_is_revalidated_after_absence_before_create(self):
        fake = FakeGH()
        original = fake.__call__
        tag_reads = 0

        def drift(argv):
            nonlocal tag_reads
            if argv[0] == "git":
                tag_reads += 1
                if tag_reads == 2:
                    fake.fail = "tag"
            return original(argv)

        record = {}
        with self.assertRaisesRegex(publication.Refusal, "tag does not peel"):
            publication.publish(VERSION, HEAD, self.directory,
                                self.directory / "inert.app", record, run=drift)
        self.assertEqual(tag_reads, 2)
        self.assertFalse(record["creation_attempted"])
        self.assertEqual(fake.mutations(), [])

    def test_creation_projection_byte_cap_preserves_unknown_without_id_or_upload(self):
        fake = FakeGH()
        fake.create_response = {"id": 314, "tag_name": "x" * (1024 * 1024), "draft": True}
        record = {}
        with self.assertRaisesRegex(publication.Refusal, "command metadata exceeds bound"):
            publication.publish(VERSION, HEAD, self.directory,
                                self.directory / "inert.app", record, run=fake)
        self.assertTrue(record["creation_attempted"])
        self.assertIsNone(record["published"])
        self.assertNotIn("release_id", record)
        self.assertEqual(fake.mutation_kinds(), ["create"])

    def test_main_retains_unknown_creation_and_received_id_in_exclusive_receipt(self):
        original_publish = publication.publish
        for defect in ("create-unknown", "id-missing"):
            with self.subTest(defect=defect):
                fake = FakeGH()
                fake.fail = defect
                receipt = self.directory / (defect + ".json")

                def inert_publish(version, head, directory, app, record, **kwargs):
                    return original_publish(version, head, directory, app, record, run=fake, **kwargs)

                argv = ["publish-release-assets.py", "--version", VERSION,
                        "--expected-commit", HEAD, "--directory", str(self.directory),
                        "--app", str(self.directory / "inert.app"), "--receipt", str(receipt)]
                with mock.patch("sys.argv", argv), mock.patch.dict(publication.os.environ), \
                        mock.patch.object(publication, "publish", side_effect=inert_publish):
                    with self.assertRaises(publication.Refusal):
                        publication.main()
                retained = json.loads(receipt.read_text())
                self.assertEqual(retained["status"], "failed")
                self.assertTrue(retained["creation_attempted"])
                self.assertIsNone(retained["published"])
                self.assertEqual(retained.get("release_id"), 314 if defect == "id-missing" else None)
                self.assertEqual(fake.mutation_kinds(), ["create"])

    def test_heavy_history_complete_absence_precedes_create_and_publish_last(self):
        records = self.heavy_history()
        fake = FakeGH()
        fake.hide_draft = False  # Newly created draft visible on subsequent view.
        fake.discovery_pages = {1: records, 2: []}
        try:
            result = self.publish(fake)
        except publication.Refusal as error:
            self.fail("projected heavy history must fit without reducing coverage: " + str(error))
        endpoints = [a[-1] for a in fake.calls if a[:2] == ["gh", "api"] and "?per_page=" in a[-1]]
        self.assertEqual(endpoints, ["repos/" + publication.REPO + "/releases?per_page=100&page=" + str(p) for p in (1, 2)])
        for argv in fake.calls:
            if argv[:2] == ["gh", "api"] and "?per_page=" in argv[-1]:
                self.assertEqual(argv, ["gh", "api", "--hostname", "github.com", "--include", "--jq", "map({id,tag_name,draft})", argv[-1]])
        last_page = next(i for i, a in enumerate(fake.calls) if a[-1] == endpoints[-1])
        create = next(i for i, a in enumerate(fake.calls) if fake.is_create(a))
        self.assertLess(last_page, create)
        self.assertEqual(fake.mutation_kinds(), ["create", "upload", "upload", "edit"])
        self.assertEqual(result["status"], "published_verified_pair")
        self.assertNotIn("inert historical metadata", json.dumps(result))
        self.assertNotIn("historical-private-fixture", json.dumps(result))

    def test_heavy_history_selects_existing_exact_draft_id_without_overwrite(self):
        records = self.heavy_history()
        fake = FakeGH(True, PAYLOADS)
        fake.discovery_pages = {1: records, 2: [fake.metadata()]}
        result = self.publish(fake)
        self.assertEqual(result["release_id"], 314)
        self.assertEqual([a[2] for a in fake.mutations()], ["edit"])
        self.assertTrue(any(a[-1].endswith("/releases/314") for a in fake.calls))
        self.assertTrue(all("--jq" not in a for a in fake.calls if a[-1].endswith("/releases/314")))
        self.assertEqual(fake.assets, PAYLOADS)

    def test_heavy_history_creation_pins_id_without_postcreate_tag_or_list_lookup(self):
        history = self.heavy_history()

        class HiddenCreatedDraftGH(FakeGH):
            def __init__(self):
                super().__init__()
                self.list_observations = []
                self.tag_responses = []

            def __call__(self, argv):
                root = "repos/" + publication.REPO + "/releases"
                if argv[:2] == ["gh", "api"] and argv[-1].startswith(root + "?"):
                    # Before creation:100 historical records then empty. After
                    # creation: the fresh private draft shifts the100-record
                    # boundary; it is not visible through the tag endpoint.
                    values = ([] if self.draft is None else [self.metadata()]) + history
                    self.discovery_pages = {1: values[:100], 2: values[100:]}
                    page = int(argv[-1].rsplit("page=", 1)[1])
                    self.list_observations.append((self.draft, page, len(self.discovery_pages[page])))
                result = super().__call__(argv)
                if argv[:2] == ["gh", "api"] and argv[-1] == root + "/tags/v" + VERSION:
                    self.tag_responses.append((result.returncode, result.stdout.startswith(b"HTTP/2.0 404 ")))
                return result

        fake = HiddenCreatedDraftGH()
        try:
            result = self.publish(fake)
        except publication.Refusal as error:
            self.fail("creation identity must remain pinned: " + str(error))
        self.assertTrue(fake.hide_draft)
        self.assertEqual(fake.tag_responses, [(1, True)])
        self.assertEqual(fake.list_observations, [(None, 1, 100), (None, 2, 0)])
        self.assertEqual(result["release_id"], 314)
        self.assertEqual(result["status"], "published_verified_pair")
        self.assertEqual(result["prepublication_readback"], result["assets"])
        self.assertEqual(len(result["verification"]), 6)
        self.assertEqual(fake.assets, PAYLOADS)
        self.assertEqual(fake.mutation_kinds(), ["create", "upload", "upload", "edit"])
        lists = [i for i, a in enumerate(fake.calls) if a[:2] == ["gh", "api"] and "?per_page=" in a[-1]]
        selected = [i for i, a in enumerate(fake.calls) if a[:2] == ["gh", "api"] and a[-1].endswith("/releases/314")]
        create = next(i for i, a in enumerate(fake.calls) if fake.is_create(a))
        upload = next(i for i, a in enumerate(fake.calls) if a[:3] == ["gh", "release", "upload"])
        self.assertEqual(len(lists), 2)
        self.assertGreaterEqual(len(selected), 5)
        self.assertLess(lists[1], create)
        self.assertLess(create, selected[0])
        self.assertLess(selected[0], upload)
        for i in lists:
            self.assertEqual(fake.calls[i][:-1], ["gh", "api", "--hostname", "github.com", "--include", "--jq", "map({id,tag_name,draft})"])
        for i in selected:
            self.assertEqual(fake.calls[i][:-1], ["gh", "api", "--hostname", "github.com", "--include"])
        self.assertNotIn("historical-private-fixture", json.dumps(result))

    def test_single_heavy_discovery_page_over_byte_cap_refuses_without_mutation(self):
        fake = FakeGH()
        fake.discovery = [{"id": 1000, "tag_name": "h" * (1024 * 1024),
                           "draft": False, "body": "discarded"}]
        record = {}
        with self.assertRaisesRegex(publication.Refusal, "release metadata exceeds bound"):
            publication.publish(VERSION, HEAD, self.directory, self.directory / "inert.app", record, run=fake)
        self.assertIsNone(record["published"])
        self.assertEqual(fake.mutations(), [])

    def test_discovery_page_over_hundred_records_refuses_without_mutation(self):
        fake = FakeGH()
        fake.discovery = [{"id": i + 1000, "tag_name": "unrelated", "draft": False} for i in range(101)]
        with self.assertRaisesRegex(publication.Refusal, "invalid release discovery page"):
            self.publish(fake)
        self.assertEqual(fake.mutations(), [])

    def test_projected_discovery_still_requires_valid_http_headers_and_status(self):
        for defect in ("discovery-headerless", "discovery-status"):
            with self.subTest(defect=defect):
                fake = FakeGH()
                fake.fail = defect
                record = {}
                with self.assertRaisesRegex(publication.Refusal, "lookup is unknown"):
                    publication.publish(VERSION, HEAD, self.directory, self.directory / "inert.app", record, run=fake)
                self.assertIsNone(record["published"])
                self.assertEqual(fake.mutations(), [])

    def test_explicit_gh_stderr_404_is_absent_not_unknown_transport(self):
        fake = FakeGH()
        fake.fail = "stderr-404"
        self.publish(fake)
        self.assertFalse(fake.draft)

    def test_published_identical_retry_is_read_only(self):
        fake = FakeGH(False, PAYLOADS)
        result = self.publish(fake)
        self.assertEqual(result["status"], "verified_existing_published")
        self.assertFalse(result["remote_mutation"])
        self.assertEqual(fake.mutations(), [])

    def test_published_same_size_changed_bytes_refuse_without_mutation(self):
        changed = {**PAYLOADS, NAMES[0]: b"x" * len(PAYLOADS[NAMES[0]])}
        fake = FakeGH(False, changed)
        with self.assertRaisesRegex(publication.Refusal, "bytes differ"):
            self.publish(fake)
        self.assertEqual(fake.mutations(), [])
        self.assertEqual(fake.assets, changed)

    def test_partial_published_record_is_ambiguous_and_never_repaired_in_place(self):
        for assets in ({}, {NAMES[0]: PAYLOADS[NAMES[0]]}):
            with self.subTest(assets=list(assets)):
                fake = FakeGH(False, assets)
                with self.assertRaisesRegex(publication.Refusal, "exact complete asset set"):
                    self.publish(fake)
                self.assertEqual(fake.mutations(), [])

    def test_draft_wrong_bytes_also_refuse_without_overwrite(self):
        fake = FakeGH(True, {NAMES[0]: b"x" * len(PAYLOADS[NAMES[0]])})
        with self.assertRaisesRegex(publication.Refusal, "bytes differ"):
            self.publish(fake)
        self.assertEqual(fake.mutations(), [])

    def test_duplicate_metadata_refuses_without_mutation(self):
        fake = FakeGH(False, PAYLOADS)
        fake.fail = "duplicate"
        with self.assertRaisesRegex(publication.Refusal, "duplicate"):
            self.publish(fake)
        self.assertEqual(fake.mutations(), [])

    def test_publish_transport_failure_retains_unknown_not_false_unpublished(self):
        fake = FakeGH()
        fake.fail = "publish-unknown"
        record = {}
        with self.assertRaises(publication.Refusal):
            publication.publish(VERSION, HEAD, self.directory, self.directory / "inert.app", record, run=fake)
        self.assertFalse(fake.draft)  # Fake server accepted the mutation.
        self.assertTrue(record["publish_attempted"])
        self.assertIsNone(record["published"])
        self.assertTrue(all(not d.exists() for d in fake.download_directories))

    def test_failed_readback_cannot_publish_and_temp_is_cleaned(self):
        fake = FakeGH()
        fake.fail = "readback"
        with self.assertRaisesRegex(publication.Refusal, "bytes differ"):
            self.publish(fake)
        self.assertTrue(fake.draft)
        self.assertFalse(any(a[2] == "edit" for a in fake.mutations()))
        self.assertTrue(all(not d.exists() for d in fake.download_directories))

    def test_signature_installer_staple_and_unknown_lookup_fail_before_mutation(self):
        for defect in ("signature", "installer", "staple", "lookup", "tag"):
            with self.subTest(defect=defect):
                fake = FakeGH()
                fake.fail = defect
                with self.assertRaises(publication.Refusal):
                    self.publish(fake)
                self.assertEqual(fake.mutations(), [])
                if defect == "staple":
                    self.assertTrue(any(
                        a[:3] == ["/usr/bin/xcrun", "stapler", "validate"] and a[-1].endswith(".dmg")
                        for a in fake.calls))

    def test_unobserved_public_release_stays_unknown_on_lookup_or_verifier_failure(self):
        for defect in ("lookup", "signature"):
            with self.subTest(defect=defect):
                fake = FakeGH(False, PAYLOADS)
                fake.fail = defect
                record = {}
                with self.assertRaises(publication.Refusal):
                    publication.publish(VERSION, HEAD, self.directory, self.directory / "inert.app", record, run=fake)
                self.assertIsNone(record["published"])
                self.assertFalse(record["publish_attempted"])
                self.assertEqual(fake.mutations(), [])

    def test_main_serializes_unobserved_failures_as_null_in_exclusive_receipt(self):
        original_publish = publication.publish
        for defect in ("lookup", "signature"):
            with self.subTest(defect=defect):
                fake = FakeGH(False, PAYLOADS)
                fake.fail = defect
                receipt = self.directory / (defect + ".json")

                def inert_publish(version, head, directory, app, record, **kwargs):
                    return original_publish(version, head, directory, app, record, run=fake, **kwargs)

                argv = ["publish-release-assets.py", "--version", VERSION, "--expected-commit", HEAD,
                        "--directory", str(self.directory), "--app", str(self.directory / "inert.app"),
                        "--receipt", str(receipt)]
                with mock.patch("sys.argv", argv), mock.patch.dict(publication.os.environ), \
                        mock.patch.object(publication, "publish", side_effect=inert_publish):
                    with self.assertRaises(publication.Refusal):
                        publication.main()
                retained = json.loads(receipt.read_text())
                self.assertIsNone(retained["published"])
                self.assertFalse(retained["publish_attempted"])
                self.assertEqual(retained["status"], "failed")
                self.assertEqual(fake.mutations(), [])

    def test_missing_or_symlink_local_pair_refuses_before_creation(self):
        pkg = self.directory / NAMES[1]
        pkg.unlink()
        fake = FakeGH()
        with self.assertRaises(OSError):
            self.publish(fake)
        self.assertEqual(fake.mutations(), [])
        pkg.symlink_to(self.directory / NAMES[0])
        with self.assertRaises(OSError):
            self.publish(fake)
        self.assertEqual(fake.mutations(), [])


if __name__ == "__main__":
    unittest.main()
