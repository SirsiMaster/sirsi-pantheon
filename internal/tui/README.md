# Console implementation

The console uses Bubble Tea screens with commands registered in `command.go`.
Screens read the running Sirsi binary through the injectable `Runner`; they do
not implement independent Ma'at policy. The Activity screen's Ma'at casebook
read is cancellation- and generation-fenced in `maat_history.go`.

Historical preflight inspection is an explicit case-detail action. The reader
in `maat_receipt.go` accepts the captured receipt/action/registry identity,
uses the canonical read-only CLI command with non-waiting lock acquisition and checks its response against the
selected case. A typed case reference binds the returned store; absent that
reference or for legacy custody without a store UUID, the UI says case-to-store
custody is unverified. Receipt text is
escaped before terminal rendering. Historical results never grant authority,
and this path does not initialize, repair or recover a store. Late reads are
discarded on navigation or cancellation.

Tests under this directory exercise command wiring, bounded rendering, response
identity, cancellation and synthetic receipt data. They do not establish an
installed binary or live store's behavior.

Receipt lock acquisition is non-waiting; an individual filesystem operation can
still block and remains subject to the existing subprocess timeout. The CLI
`receipt --no-wait` option is read-only and cannot be combined with recovery.
