"""Checks that sirsi-mail cannot send, trash or spam. Run: python3 scripts/test_sirsi_mail.py"""
import os, sys, tempfile, unittest

sys.path.insert(0, os.path.dirname(__file__))
import sirsi_mail as sm


class Fake:
    """Records every API call; any method not listed here raises, so a new verb cannot silently send."""
    def __init__(self): self.calls = []
    def messages(self): return self
    def drafts(self): return self
    def labels(self): return self
    def modify(self, **k): self.calls.append(("modify", k)); return self
    def create(self, **k): self.calls.append(("create", k)); return self
    def update(self, **k): self.calls.append(("update", k)); return self
    def list(self, **k): self.calls.append(("list", k)); return self
    def get(self, **k): self.calls.append(("get", k)); return self
    def getProfile(self, **k): self.calls.append(("profile", k)); return self
    def execute(self): return {"id": "d1"}


class T(unittest.TestCase):
    def setUp(self):
        root = tempfile.mkdtemp()
        sm.LOG = os.path.join(root, "m.log")
        sm.OWNED = os.path.join(root, "state", "owned.json")
        sm.STAGING = os.path.join(root, "staging"); os.mkdir(sm.STAGING)
        self.outside = os.path.join(root, "secret.json"); open(self.outside, "w").write("KEYMATERIAL")

    def stage(self, name, text):
        open(os.path.join(sm.STAGING, name), "w").write(text); return name

    def test_body_outside_staging_refused_before_any_call(self):
        os.symlink(self.outside, os.path.join(sm.STAGING, "link.txt"))
        os.mkfifo(os.path.join(sm.STAGING, "pipe"))
        self.stage(".hidden", "x")
        sm.record("d1", None)  # own d1 so draft-update reaches the body-file check
        for bad in (self.outside, "../secret.json", "sub/../../secret.json", "link.txt", "pipe", ".hidden", "missing.txt", ""):
            for verb in (["draft-create"], ["draft-update", "d1"]):
                f = Fake()
                with self.assertRaises(SystemExit, msg=bad):
                    sm.run(verb + ["--to", "a@b.c", "--subject", "s", "--body-file", bad], f)
                self.assertEqual(f.calls, [], bad)  # nothing reached Gmail

    def test_staging_dir_symlink_refused(self):
        real = sm.STAGING; sm.STAGING = real + "-link"; os.symlink(real, sm.STAGING)
        self.stage("b.txt", "hi")
        f = Fake()
        with self.assertRaises(OSError):
            sm.run(["draft-create", "--to", "a@b.c", "--subject", "s", "--body-file", "b.txt"], f)
        self.assertEqual(f.calls, [])

    def test_trash_spam_sent_labels_refused(self):
        for lab in ("TRASH", "spam", "SENT", "DRAFT"):
            f = Fake()
            with self.assertRaises(SystemExit):
                sm.run(["label", "m1", "--add", lab], f)
            with self.assertRaises(SystemExit):
                sm.run(["label", "m1", "--remove", lab], f)
            self.assertEqual(f.calls, [])  # refused before any API call

    def test_ordinary_label_allowed(self):
        f = Fake(); sm.run(["label", "m1", "--add", "Label_7", "--remove", "UNREAD"], f)
        self.assertEqual(f.calls[0][0], "modify")

    def test_no_send_delete_verbs(self):
        for verb in ("send", "reply", "forward", "delete", "trash", "draft-send"):
            with self.assertRaises(SystemExit):
                sm.run([verb, "x"], Fake())

    def test_draft_only_calls_create_and_never_send(self):
        f = Fake(); b = self.stage("b.txt", "hi")
        sm.run(["draft-create", "--to", "a@b.c", "--subject", "s", "--body-file", b], f)
        self.assertEqual([c[0] for c in f.calls], ["create"])

    def test_audit_has_ids_not_body(self):
        f = Fake(); b = self.stage("b.txt", "SECRETBODY")
        sm.run(["draft-create", "--to", "a@b.c", "--subject", "s", "--body-file", b], f)
        self.assertNotIn("SECRETBODY", open(sm.LOG).read())

    def test_body_size_limit(self):
        f = Fake()
        big = self.stage("big.txt", "x" * (sm.MAX_BODY + 1))
        with self.assertRaises(SystemExit):
            sm.run(["draft-create", "--to", "a@b.c", "--subject", "s", "--body-file", big], f)
        self.assertEqual(f.calls, [])
        ok = self.stage("ok.txt", "x" * sm.MAX_BODY)
        sm.run(["draft-create", "--to", "a@b.c", "--subject", "s", "--body-file", ok], f)
        self.assertEqual([c[0] for c in f.calls], ["create"])

    def test_search_max_clamped(self):
        for given, sent in (("1000", 100), ("0", 1), ("-5", 1)):
            f = Fake(); sm.run(["search", "q", "--max", given], f)
            self.assertEqual(f.calls[0][1]["maxResults"], sent)

    def test_search_audit_has_no_query(self):
        sm.run(["search", "from:x@y.z subject:SECRETQ"], Fake())
        log = open(sm.LOG).read()
        self.assertIn("search", log); self.assertNotIn("SECRETQ", log)

    def test_bad_ids_refused_before_any_call(self):
        b = self.stage("b.txt", "hi"); sm.record("d1", None)
        draft = ["--to", "a@b.c", "--subject", "s", "--body-file", b]
        for bad in ("a/b", "..", "a?b", "a b", "", "m1\n", "TRASH\n"):
            for argv in (["read", bad], ["draft-get", bad], ["draft-update", bad] + draft,
                         ["draft-create", "--thread-id", bad] + draft,
                         ["label", "m1", "--add", bad], ["label", "m1", "--remove", bad], ["label", bad]):
                f = Fake()
                with self.assertRaises(SystemExit, msg=(bad, argv)):
                    sm.run(argv, f)
                self.assertEqual(f.calls, [], (bad, argv))

    def test_draft_update_only_owned(self):
        b = self.stage("b.txt", "hi")
        f = Fake()
        with self.assertRaises(SystemExit):
            sm.run(["draft-update", "d9", "--to", "a@b.c", "--subject", "s", "--body-file", b], f)
        self.assertEqual(f.calls, [])
        sm.run(["draft-create", "--to", "a@b.c", "--subject", "s", "--body-file", b, "--thread-id", "t1"], f)
        self.assertEqual(sm.owned(), {"d1": "t1"})
        f = Fake(); sm.run(["draft-update", "d1", "--to", "a@b.c", "--subject", "s", "--body-file", b], f)
        self.assertEqual(f.calls[0][0], "update")
        self.assertEqual(f.calls[0][1]["body"]["message"]["threadId"], "t1")


if __name__ == "__main__":
    unittest.main()
