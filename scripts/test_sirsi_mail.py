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
        sm.STAGING = os.path.join(root, "staging"); os.mkdir(sm.STAGING)
        self.outside = os.path.join(root, "secret.json"); open(self.outside, "w").write("KEYMATERIAL")

    def stage(self, name, text):
        open(os.path.join(sm.STAGING, name), "w").write(text); return name

    def test_body_outside_staging_refused_before_any_call(self):
        os.symlink(self.outside, os.path.join(sm.STAGING, "link.txt"))
        os.mkfifo(os.path.join(sm.STAGING, "pipe"))
        self.stage(".hidden", "x")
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


if __name__ == "__main__":
    unittest.main()
