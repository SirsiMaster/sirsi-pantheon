#!/usr/bin/env python3
"""sirsi-mail: the ONLY mailbox interface for the claude-mail lane (owner 2026-12-21: draft-only).

Reads and labels mail, creates drafts and edits only drafts this tool created (recorded in OWNED). It has no send, reply, forward, delete, trash,
spam, filter or settings verb. The Gmail scope the robot holds (gmail.modify) could send, so the
limit lives here: the verbs below are the whole surface, labels that trash or spam are refused,
and the mailbox is fixed (no --user), so the delegation cannot be pointed at another person.
Every call appends one line (verb and ids, never message text) to ~/.sirsi/logs/sirsi-mail.log.

Usage: sirsi-mail profile | search QUERY [--max N] | read ID | labels
       sirsi-mail label ID [--add L ...] [--remove L ...]
       sirsi-mail drafts | draft-get ID
       sirsi-mail draft-create --to A --subject S --body-file NAME [--thread-id T]
       sirsi-mail draft-update ID --to A --subject S --body-file NAME

--body-file is a bare file NAME inside ~/.sirsi/handoff/claude-mail/ (the lane's only writable
directory), never a path: the wrapper runs with the user's full file access, so an unconfined path
would let a mail body exfiltrate any readable file (e.g. the robot key) into a draft.
"""
import argparse, base64, json, os, re, stat, sys, time
from email.message import EmailMessage

MAILBOX = "cylton@sirsi.ai"
KEY = os.environ.get("SIRSI_MAIL_KEY", "")  # path to the robot key; the wrapper written by scripts/install_sirsi_mail.sh sets it
OWNED = os.path.expanduser("~/.sirsi/state/sirsi-mail-drafts.json")  # draft id -> threadId; outside the lane's writable dir on purpose
ID_RE = re.compile(r"^[A-Za-z0-9_-]+$")
SCOPES = ["https://www.googleapis.com/auth/gmail.modify"]
LOG = os.path.expanduser("~/.sirsi/logs/sirsi-mail.log")
STAGING = os.path.expanduser("~/.sirsi/handoff/claude-mail")
MAX_BODY = 1 << 20
# Adding any of these via modify would trash, spam or fake-send a message; removing SENT/DRAFT is also refused.
FORBIDDEN_LABELS = {"TRASH", "SPAM", "SENT", "DRAFT"}


def service():
    if not KEY:
        raise SystemExit("SIRSI_MAIL_KEY is not set")
    from google.oauth2 import service_account
    from googleapiclient.discovery import build
    c = service_account.Credentials.from_service_account_file(KEY, scopes=SCOPES, subject=MAILBOX)
    return build("gmail", "v1", credentials=c, cache_discovery=False).users()


def audit(verb, **ids):
    os.makedirs(os.path.dirname(LOG), exist_ok=True)
    with open(LOG, "a") as f:
        f.write(json.dumps({"t": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()), "verb": verb, **ids}) + "\n")


def check_labels(labels):
    bad = sorted({l.upper() for l in labels} & FORBIDDEN_LABELS)
    if bad:
        raise SystemExit("refused: label(s) %s would trash, spam or fake-send mail; this lane is draft-only" % ", ".join(bad))


def check_id(x):
    if not ID_RE.fullmatch(x or ""):  # fullmatch: "$" alone would accept a trailing newline
        raise SystemExit("refused: %r is not a valid Gmail id" % x)


def owned():
    try:
        with open(OWNED) as f:
            return json.load(f)
    except FileNotFoundError:
        return {}


def record(draft_id, thread_id):
    # ponytail: no file lock (single lane); add fcntl lock if more than one writer appears
    d = owned(); d[draft_id] = thread_id
    os.makedirs(os.path.dirname(OWNED), exist_ok=True)
    tmp = OWNED + ".tmp"
    with open(tmp, "w") as f:
        json.dump(d, f)
    os.replace(tmp, OWNED)


def read_body(name):
    """Read a body file by bare name from STAGING; refuses paths, dotfiles, symlinks and non-regular files before reading."""
    if not name or "/" in name or "\0" in name or name.startswith("."):
        raise SystemExit("refused: --body-file must be a bare file name inside %s" % STAGING)
    dfd = os.open(STAGING, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    try:
        try:
            fd = os.open(name, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=dfd)
        except OSError as e:
            raise SystemExit("refused: cannot open %s in staging (%s)" % (name, e.strerror))
    finally:
        os.close(dfd)
    with os.fdopen(fd, "rb") as f:
        st = os.fstat(f.fileno())
        if not stat.S_ISREG(st.st_mode) or st.st_size > MAX_BODY:
            raise SystemExit("refused: %s is not a regular file under %d bytes" % (name, MAX_BODY))
        return f.read(MAX_BODY).decode("utf-8")


def mime(to, subject, body, thread_id=None):
    m = EmailMessage()
    m["To"], m["Subject"] = to, subject
    m.set_content(body)
    msg = {"raw": base64.urlsafe_b64encode(m.as_bytes()).decode()}
    if thread_id:
        msg["threadId"] = thread_id
    return {"message": msg}


def run(argv, svc=None):
    p = argparse.ArgumentParser(prog="sirsi-mail")
    s = p.add_subparsers(dest="verb", required=True)
    s.add_parser("profile")
    q = s.add_parser("search"); q.add_argument("query"); q.add_argument("--max", type=int, default=20)
    r = s.add_parser("read"); r.add_argument("id")
    s.add_parser("labels")
    lb = s.add_parser("label"); lb.add_argument("id"); lb.add_argument("--add", nargs="*", default=[]); lb.add_argument("--remove", nargs="*", default=[])
    s.add_parser("drafts")
    dg = s.add_parser("draft-get"); dg.add_argument("id")
    for name in ("draft-create", "draft-update"):
        d = s.add_parser(name)
        if name == "draft-update":
            d.add_argument("id")
        else:
            d.add_argument("--thread-id")
        d.add_argument("--to", required=True); d.add_argument("--subject", required=True); d.add_argument("--body-file", required=True)
    a = p.parse_args(argv)
    for x in (getattr(a, "id", None), getattr(a, "thread_id", None)):
        if x is not None:
            check_id(x)
    if a.verb == "label":
        check_labels(a.add + a.remove)
        for l in a.add + a.remove:
            check_id(l)
    if a.verb == "draft-update" and a.id not in owned():
        raise SystemExit("refused: draft %s was not created by sirsi-mail; only its own drafts can be updated" % a.id)
    text = read_body(a.body_file) if a.verb.startswith("draft-") and a.verb != "draft-get" else None
    g = svc or service()
    v = a.verb
    if v == "profile":
        out = g.getProfile(userId="me").execute(); audit(v)
    elif v == "search":
        out = g.messages().list(userId="me", q=a.query, maxResults=max(1, min(a.max, 100))).execute(); audit(v)
    elif v == "read":
        out = g.messages().get(userId="me", id=a.id, format="full").execute(); audit(v, id=a.id)
    elif v == "labels":
        out = g.labels().list(userId="me").execute(); audit(v)
    elif v == "label":
        out = g.messages().modify(userId="me", id=a.id, body={"addLabelIds": a.add, "removeLabelIds": a.remove}).execute()
        audit(v, id=a.id, add=a.add, remove=a.remove)
    elif v == "drafts":
        out = g.drafts().list(userId="me").execute(); audit(v)
    elif v == "draft-get":
        out = g.drafts().get(userId="me", id=a.id).execute(); audit(v, id=a.id)
    elif v == "draft-create":
        body = mime(a.to, a.subject, text, a.thread_id)
        out = g.drafts().create(userId="me", body=body).execute(); audit(v, id=out.get("id")); record(out["id"], a.thread_id)
    else:  # draft-update
        body = mime(a.to, a.subject, text, owned()[a.id])
        out = g.drafts().update(userId="me", id=a.id, body=body).execute(); audit(v, id=a.id)
    return out


if __name__ == "__main__":
    json.dump(run(sys.argv[1:]), sys.stdout, indent=1)
    print()
