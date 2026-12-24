### Fixed
- One builder worker prompt asked for the full task list before anything else; the output was long enough to be cut, and runnable tasks were missed. It now lists claimable tasks first, then open ones, and reads the full record of the selected task only.
