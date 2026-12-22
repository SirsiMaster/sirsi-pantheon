### Fixed
- **router:** `UpdateTask` now refuses any status change or `blocked_by` edit on a terminal task (done, canceled, withdrawn). Before, a lane could re-block a completed task with no lease; claim and complete then both refused it, and clearing `blocked_by` made it pending so a worker re-claimed it as a second attempt (seen 2026-12-22 on `publish-compasspoint-source-and-signature-285`). Outline, notes and link edits on terminal tasks still work. The check sits in the store, so the CLI, the HTTP service and every other caller get it.

Refs: PANTHEON_RULES A36 (completion evidence), ADR-057
