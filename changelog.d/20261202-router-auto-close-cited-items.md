### Router: auto-close items a reply cites (inbox saturation)

Lanes answer messages but never close them, so inboxes saturate at `RecipientHaltAt`. `SendGuarded` now closes, after a fresh (not deduped, not refused) send from X, the open `proposal`/`review`/`decision` items addressed to X that the new title or body cites: by full item id or `YYYYMMDD-HHMMSS` prefix (any recipient), or by the bare `HHMMSS` stamp (only when the message is addressed to the item's sender and the item is older). Result: `auto-closed: answered by <new id>`. Never closes owner-addressed items, untyped work requests, items not addressed to the sender, or more than 50 per send; a failed close is logged and never fails the send. Lives in the shared store, so a router service deploy activates it with no Mac client release.

Refs: `internal/routerstore/autoclose.go`, `internal/routerstore/facade.go`, ADR-037 (`--ack` semantics), Rule A35.
