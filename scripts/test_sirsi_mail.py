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
    def setUp(self): sm.LOG = os.path.join(tempfile.mkdtemp(), "m.log")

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
        f = Fake(); b = os.path.join(tempfile.mkdtemp(), "b.txt"); open(b, "w").write("hi")
        sm.run(["draft-create", "--to", "a@b.c", "--subject", "s", "--body-file", b], f)
        self.assertEqual([c[0] for c in f.calls], ["create"])

    def test_audit_has_ids_not_body(self):
        f = Fake(); b = os.path.join(tempfile.mkdtemp(), "b.txt"); open(b, "w").write("SECRETBODY")
        sm.run(["draft-create", "--to", "a@b.c", "--subject", "s", "--body-file", b], f)
        self.assertNotIn("SECRETBODY", open(sm.LOG).read())


if __name__ == "__main__":
    unittest.main()
