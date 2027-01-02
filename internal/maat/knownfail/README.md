# Known failures

The embedded catalog is the installed recognition source. Local proposals are
create-only evidence and are not consulted by `Match`; catalog changes follow
the source review and release process. `sirsi maat known-failures list --json`
projects the validated embedded catalog with its SHA-256 digest so clients can
compare proposals against the exact installed catalog without changing it.
The native review is a read-only comparison, not a promotion or a claim that
similar text establishes equivalence. See the Ma’at casebook user guide.
