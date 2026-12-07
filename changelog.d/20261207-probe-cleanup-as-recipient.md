## Fixed

- `sirsi router probe` cleanup now closes its leftover probe requests as their recipient. It closed them as the sender, which the router refuses, so on the live service the requests stayed open (`leftover_open=2`). The test fake now enforces the recipient-only close rule, so this class cannot hide behind a permissive double.
