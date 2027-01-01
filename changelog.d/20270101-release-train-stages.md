### Added
- **The release train can run one stage at a time** (`release-train.sh <version> --stage NAME`): prepare, pr-ci,
  merge, main-ci, deploy, tag, publish, cask. Each stage re-checks the earlier ones from git, GitHub and Cloud Run,
  refuses if they are not done, and is safe to re-run. A wait takes one look and exits 75 ("not yet"). Without
  `--stage` the train behaves as before. A staged deploy labels the service `release-sha`, and a failure after the
  deploy stage does not roll the service back.
