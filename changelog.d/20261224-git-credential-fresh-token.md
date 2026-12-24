### Fixed
- A push behind a long pre-push gate no longer starts with a nearly expired GitHub token: the git credential path reuses a cached token only when it is under 5 minutes old (other calls still reuse up to 30 minutes). A gate longer than about 55 minutes still cannot push this way.
