- **Machine addresses are no longer in `machines.json`.** Each Mac reads them from its private peer
  file (`~/.sirsi/fleet-peers.json`, mode 0600), including the fabric route scripts. Without the file,
  `sirsi router machines` lists the machines with empty address columns and says how to create it,
  and the route scripts and lanes that need an address stop with the same advice.
