# Activity history

Activity shows recent recorded Pantheon actions and their retained details. The
local history is limited to the most recent 200 entries; it is not a complete
audit log. Recovery depends on the action.

If the history cannot be read, Pantheon reports that instead of saying there
are no actions. It does not replace malformed history with a new empty list.
If a new entry cannot be confirmed saved, the view keeps it for the current
session and warns that it may not persist. Do not repeat the underlying action
just to create an Activity entry. Inspect the existing history and the action's
own evidence first.

This local file does not coordinate concurrent writers, including older app
versions, and an interrupted write may have an unknown outcome. It is not a
substitute for Ma’at's durable receipts.
