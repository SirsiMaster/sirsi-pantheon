### Fixed
- Release: the source-bound draft reservation waits (bounded, read-only, never recreating) for GitHub's eventually consistent release list to show the draft it just created. v0.24.175 stopped at "reserved release not uniquely visible" and stays an unpublished draft; its changes ship in v0.24.176.
