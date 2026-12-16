# Supervisor import status

Before store cutover, the supervisor imports legacy router items on each pass.
If an import reports issues, `sirsi horus supervise` warns that the operational
store may be incomplete. The shared `board.json` includes `legacy_import`
counts for that pass; the field is absent when the supervisor skips the import
after cutover. Other supervisor work continues.

The issue count is the number of import and sample-check diagnostics, not a
count of distinct failed items: one item may produce more than one diagnostic.
The board does not include the diagnostic text. A zero count means no issues
were reported during that pass; it does not prove that a cutover is complete
or that every source field was verified.
