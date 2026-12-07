## Fixed

- The CI private-SDK fixture script no longer inherits the real pull request's `CI_AUTHOR_LOGIN`, `CI_AUTHOR_ASSOCIATION`, `CI_HEAD_REPO`, `GITHUB_EVENT_NAME` or `GITHUB_REPOSITORY`. On App-authored PRs the job env leaked `sirsi-fleet[bot]` into cases that expect refusal (exit 77), so they were admitted and Lint failed on every such PR. Each fixture now sets what it relies on explicitly.
