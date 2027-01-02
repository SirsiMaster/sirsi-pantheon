# Vault code search

Run `sirsi vault index <directory>` to index the source files under a project, then `sirsi vault code-search <query>` to search the saved snapshots. Run the index command again after edits or deletions. A failed scan leaves the previous index in place; fix the reported error and retry. Other projects remain indexed. Files over 500 KiB and the standard generated or dependency directories are excluded. Source paths that are symbolic links or other non-regular files cause a clear refusal; the previous snapshot is retained.

Results show their source path and are snapshots: they do not establish that files have remained unchanged since indexing. Older index entries have no reliable project identity and are labeled legacy, with origin and freshness unverified. They are preserved rather than assigned to a project or silently removed. Older Pantheon clients only read the older index tables; use an updated client to search entries created by this version.
