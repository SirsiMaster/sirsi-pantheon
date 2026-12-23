- **Release train: a failed GitHub read no longer ends a release wait.** It is retried (6 in a
  row stop the train); writes are never retried. The hosted cask and npm jobs now have time limits.
