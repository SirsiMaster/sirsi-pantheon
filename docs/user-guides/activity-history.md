# Activity history

Activity shows recent recorded Pantheon actions and their retained details. New
actions use a separate private local store, limited to the most recent 200 new
entries. Older history is read separately; it is never rewritten by the new app.
Older app versions can continue changing their own history, but cannot overwrite
the new store or display new-store entries. Entries from the two sources are grouped by source, so their
combined order is not a precise timeline. Activity is not a complete audit log.
Recovery depends on the action.

If either history cannot be read, Pantheon reports it and preserves the file.
Legacy history over 20 MiB is not displayed; Pantheon leaves it unchanged and
continues to show available new-store history. Even a valid older file can
exceed this limit.
If a new entry cannot be confirmed saved, the view keeps it for the current
session. Select **Retry saving** to retry the same entry; do not repeat the
underlying action. If its retry window has expired, the result is unknown:
inspect Activity and the action's own evidence rather than assuming it failed.
Session-only entries may be lost if the app exits before they are saved.
If an entry exceeds a storage limit, the warning asks you to record its evidence
elsewhere. Pantheon continues trying other pending entries independently; it
does not repeat the underlying actions.

New writers coordinate using a private directory lock. The store retains bounded
reconciliation receipts and rotates them as it fills; an old unresolved retry is
refused rather than duplicated. Filesystem replacement, access errors, crashes,
and power loss can leave an outcome uncertain. Activity is not a substitute for
Ma’at's durable receipts.
