# Installed Apollo app bridge

Platform-foundation source increment, not an installed-client or runtime certification.

The normal command sends any model the installed Apollo app lists (its default,
Qwen 4, included) and the shared Gemma (`sirsi/gemma-4-12B-it-abliterated-8bit`,
`gemma.SharedModel`) to that app:

```sh
sirsi apollo catalog --json
sirsi apollo chat --model sirsi/gemma-4-12B-it-abliterated-8bit --mode plain --max-output-tokens 64 --prompt 'Explain why the sky is blue.' --json
```

Modes: `plain` and `flash`. Leaving `--mode` out on this route means `flash`,
or `plain` when the app lists flash as unavailable or the model as not exact.
For exact models both give the same text; `flash` uses a drafter. The old names
`flash-max` and `mlx-certified` are refused. `--precision` belongs to the native
profile path and is ignored here. A model id with a `@apollo:X.Y.Z` suffix is
also accepted, but the request always names the bare model id.

The binding is the app's code signature, not file hashes: bundle id
`ai.sirsi.apollo`, signed with a Developer ID Application certificate of team
`9D382WV988` (`codesign --verify --strict --deep` against that requirement).
Every signed Apollo release is accepted without a Pantheon change; a modified,
re-signed or unsigned bundle refuses. The version comes from the signed bundle's
`CFBundleShortVersionString`. Pantheon pins no checkpoint revision, tokenizer or
template hash: Apollo checks its own models.

Before any completion the client asks `GET /v1/models`, which loads nothing, and
requires an entry for the requested model (engine versions are not compared; the
shared Gemma must be on the `apollo` backend). If it is not listed no completion
is sent. The reply must then be HTTP 200 and, for the shared Gemma and every
model listed as exact, carry `apollo.exact == true`,
`apollo.guarantee == "exact"` and `apollo.mode` equal to the mode asked for. A
model listed as not exact is reported with `exact: false` and no guarantee. The
top-level `model` must be the requested model name,
optionally followed by `@apollo:<version>` (not yet confirmed from a live reply).

Only a person running `sirsi apollo chat` sends a completion. `sirsi apollo
catalog` only checks the app's signature and reads its version. Nothing starts a
model on its own.

There is no endpoint/profile/environment override or fallback. The signed app
must be at `~/Applications/Apollo.app` or `/Applications/Apollo.app` (the first
present is authoritative; a symlinked bundle refuses). A catalog entry
(`apollo-app-gemma`) proves an installed signed binding, not that the model is
resident or that inference succeeded. The signature check is not process
attestation of the loopback listener. On a Mac that cannot run the 8-bit Gemma
itself the answer can come from another Mac (header `X-Apollo-Machine`).

The existing installed Apollo service at 127.0.0.1:8520 owns admission, switching,
cancellation and idle teardown. The client does not start/restart/stop anything
or reserve/release native fleet fences. HTTP refusals, model/mode/exactness
drift, incomplete replies and transport failures fail without retry. HTTP proxy
environment variables and redirects cannot move a prompt off loopback.

This increment returns one bounded non-streamed text completion (1..4096 output
tokens; 32 KiB prompt; 4 MiB response; client timeout 120 seconds). It does not
execute tools, support native request/session IDs, or assert full 32768-position
context qualification. Models the app does not list keep the
signed-native-profile execution path. No native fleet profile, Gemma setting or service registry is
rewritten.
