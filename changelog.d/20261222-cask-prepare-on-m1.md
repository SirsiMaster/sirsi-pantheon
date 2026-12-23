- **Release: the Homebrew Cask is prepared on the M1 and published from Linux.** Hosted Apple
  silicon runners stopped picking the cask job up. The signed CLI now renders and verifies the
  cask on the self-hosted runner, which never receives the tap token. A hosted Linux job does not
  trust that result: it hashes the public DMG itself and checks the exact cask bytes from source,
  before publishing and again on the read-back.
