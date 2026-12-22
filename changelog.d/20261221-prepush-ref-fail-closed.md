### Fixed

- Refuse pre-push checks that cannot safely qualify multiple content refs, a range that reaches a shallow-history boundary, or an unresolved comparison, and always run deep checks when VERSION changes.
