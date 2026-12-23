- **A release is no longer marked failed when the published Homebrew cask is read back too soon.** The
  release now reads it again for up to a minute, and still fails if it never matches.
