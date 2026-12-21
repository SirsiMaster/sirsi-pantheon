#!/usr/bin/env python3
"""sirsi-mail: the ONLY mailbox interface for the claude-mail lane (owner 2026-12-21: draft-only).

Reads and labels mail, creates and edits drafts. It has no send, reply, forward, delete, trash,
spam, filter or settings verb. The Gmail scope the robot holds (gmail.modify) could send, so the
limit lives here: the verbs below are the whole surface, labels that trash or spam are refused,
and the mailbox is fixed (no --user), so the delegation cannot be pointed at another person.
Every call appends one line (verb and ids, never message text) to ~/.sirsi/logs/sirsi-mail.log.

Usage: sirsi-mail profile | search QUERY [--max N] | read ID | labels
       sirsi-mail label ID [--add L ...] [--remove L ...]
       sirsi-mail drafts | draft-get ID
       sirsi-mail draft-create --to A --subject S --body-file F [--thread-id T]
       sirsi-mail draft-update ID --to A --subject S --body-file F
"""
import argparse, base64, json, os, sys, time
from email.message import EmailMessage

MAILBOX = "cylton@sirsi.ai"
KEY = os.path.expanduser("~/.config/gcloud/legacy_credentials/claude-agent@sirsi-nexus-live.iam.gserviceaccount.com/adc.json")
SCOPES = ["https://www.googleapis.com/auth/gmail.modify"]
LOG = os.path.expanduser("~/.sirsi/logs/sirsi-mail.log")
# Adding any of these via modify would trash, spam or fake-send a message; removing SENT/DRAFT is also refused.
FORBIDDEN_LABELS = {"TRASH", "SPAM", "SENT", "DRAFT"}


def service():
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
    g = svc or service()
    v = a.verb
    if v == "profile":
        out = g.getProfile(userId="me").execute(); audit(v)
    elif v == "search":
        out = g.messages().list(userId="me", q=a.query, maxResults=min(a.max, 100)).execute(); audit(v, q=a.query)
    elif v == "read":
        out = g.messages().get(userId="me", id=a.id, format="full").execute(); audit(v, id=a.id)
    elif v == "labels":
        out = g.labels().list(userId="me").execute(); audit(v)
    elif v == "label":
        check_labels(a.add + a.remove)
        out = g.messages().modify(userId="me", id=a.id, body={"addLabelIds": a.add, "removeLabelIds": a.remove}).execute()
        audit(v, id=a.id, add=a.add, remove=a.remove)
    elif v == "drafts":
        out = g.drafts().list(userId="me").execute(); audit(v)
    elif v == "draft-get":
        out = g.drafts().get(userId="me", id=a.id).execute(); audit(v, id=a.id)
    elif v == "draft-create":
        body = mime(a.to, a.subject, open(a.body_file).read(), a.thread_id)
        out = g.drafts().create(userId="me", body=body).execute(); audit(v, id=out.get("id"))
    else:  # draft-update
        body = mime(a.to, a.subject, open(a.body_file).read())
        out = g.drafts().update(userId="me", id=a.id, body=body).execute(); audit(v, id=a.id)
    return out


if __name__ == "__main__":
    json.dump(run(sys.argv[1:]), sys.stdout, indent=1)
    print()
