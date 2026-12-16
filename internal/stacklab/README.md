# Stack Lab integration

`hubmodel.go` resolves pinned hub listings and validates their metadata before
returning them. The `hub_listing_only` evidence scope is set locally; a hub
response cannot upgrade it. The resolver neither checks checkout bytes nor
establishes producer or model qualification. SNE owns those producer contracts.

The parser bounds response size and nesting, rejects ambiguous JSON keys and
unsafe, duplicate, case-folded, or normalization-colliding file paths, and
requires nonnegative explicit sizes and SHA-256 values. Tests use local fake
servers and do not contact the hub. Extend `hubmodel_integrity_test.go` when
changing these boundaries; do not treat parser tests as checkout evidence.
