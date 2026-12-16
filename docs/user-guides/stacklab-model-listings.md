# Inspecting a Stack Lab model listing

Run `sirsi stacklab model hub:org/name@revision` to look up a pinned model in
the configured Stack Lab hub. Use `--json` for machine-readable output. A
missing account, unavailable hub, mismatched revision, or invalid listing
returns an error rather than selecting a different model.

A successful result is **listing metadata only**. It reports the hub's file
names, sizes, and SHA-256 values; it does not verify local checkout bytes or
model qualification. JSON results include `evidence_scope: "hub_listing_only"`.
Use the producer's supported checkout and qualification process before using
the model. This command does not perform a checkout.

Listings with ambiguous JSON keys, unsafe or colliding paths, missing or
negative sizes, or invalid hashes are refused. Case and Unicode normalization
collisions are conservatively refused for compatibility with macOS volumes.
