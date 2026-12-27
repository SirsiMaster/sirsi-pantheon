### Changed

- The fabric endpoint selector finds peer Macs through Tailscale status (by host name) first and the private `~/.sirsi/fleet-peers.json` second, and says when the two disagree or when it falls back. It no longer holds Thunderbolt peer addresses in the source: list them per peer as `links.<origin machine id>` in that file, otherwise no surveyed direct or relay candidate is offered.
