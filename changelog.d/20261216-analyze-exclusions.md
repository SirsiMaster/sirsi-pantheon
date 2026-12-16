### Added
- `sirsi analyze --exclude` skips exact root-relative paths before its metadata lookup and descent and distinguishes a complete included scope from a complete whole-root inventory. Exclusions are lexical and do not provide isolation from concurrent filesystem changes.
