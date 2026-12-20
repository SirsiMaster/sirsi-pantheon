# Router service runbook

Scope: operating the shared router service. Each step says whether it has been **rehearsed** (run end to end with
recorded evidence) or **documented only**.

## Run the service

```bash
SIRSI_ROUTER_SERVE_TOKEN=<token> sirsi router serve --store postgres://user@host:5432/db --listen :8080
sirsi router serve --store /path/router.db        # single-host SQLite, for small installs and tests
```

Self-hosted TLS: add `--tls-cert` and `--tls-key`. On Cloud Run, TLS is terminated by the platform and `$PORT` overrides `--listen`.

## Tokens (mint, list, revoke, rotate)

Run on the service host against the service's own backend. These verbs are never served over the wire.

```bash
sirsi router token mint <host> --label "<machine name>" --store <dsn-or-path>   # plaintext printed once
sirsi router token list --store <dsn-or-path>                                  # ids, hosts, labels, state
sirsi router token revoke <token-id> --store <dsn-or-path>                     # takes effect on that host's next request
```

- **Revoke**: kills the host's token and every session minted under that host. Rehearsed (ADR-062; unit test `TestHostTokenRevocationKillsItsSessionsOnNextRequest`).
- **Rotate** (documented only): mint a new token for the host, set `SIRSI_ROUTER_TOKEN` in the relay's environment, restart the relay, confirm `sirsi router status` works on that host, then revoke the old token id.

## Deploy (Cloud Run)

```bash
bash scripts/router-service/stage.sh
```

Run it from a checkout where the private `sirsi-inference` module builds (your Go module cache, or under `scripts/ci-private-sdk.sh`). It cross-compiles the linux/amd64 binary locally and deploys a COPY-only image, because Cloud Build cannot fetch the private module. The new revision first gets no traffic and must answer `/v1/healthz` three times. In the default mode, the script then shifts 100% and removes the temporary tag. Do not run `gcloud run deploy --source .` from the repo root: the root Dockerfile deliberately refuses. `scripts/router-service/deploy.sh` does the same with the full service configuration.

To stop after health checks with the revision still tagged at zero traffic, use:

```bash
bash scripts/router-service/stage.sh --stage-only
```

This mode requires an existing service and prints `PREV=`, `NEW=`, `TAG=`, `TURL=`, and `PHASE=zero-traffic` after rechecking the tagged revision and serving target. It does not shift traffic or remove the tag. The printed identity tuple is a handoff for review, not promotion authority: the release operator separately owns any explicitly authorized promotion or rollback, its traffic readback, and cleanup of the retained tag. The script never resumes or promotes this stage automatically.

Deploy the service before any client that uses a new Store method. `scripts/release-train.sh <version> --deploy-service` does this in order through `stage.sh`.

## Roll back

```bash
gcloud run revisions list --service sirsi-router --region <region> --project <project>
gcloud run services update-traffic sirsi-router --to-revisions <previous-revision>=100 --region <region> --project <project>
```

Documented only for Cloud Run. The node-side rollback (unset `SIRSI_ROUTER_URL`) is rehearsed and timed in `docs/evidence/ADR-062-RS20-CUTOVER-EVIDENCE-20260910.md`.

## Stand the fabric down and back up

```bash
sirsi router quarantine        # durable off switch: no dispatcher revives a label or spawns a consumer
sirsi router unquarantine
```

It does not stop running sessions; pair it with `sirsi router quarantine-worker` for that. It survives a supervisor restart.

## Relay guard (the backstop for `ai.sirsi.router.relay`)

KeepAlive does nothing for a job that is not loaded. On 2026-12-19 a bootout whose bootstrap raced the asynchronous teardown left the M1 relay unloaded for 26 minutes. `ai.sirsi.router.relay-guard` is a second root LaunchDaemon (`sirsi router relay guard`, KeepAlive, RunAtLoad, ProcessType Standard) that checks launchd every 5 s and depends on nothing the relay provides.

| It sees | It does |
|---|---|
| relay not loaded on 2 consecutive checks | verifies the plist (regular, not a symlink, root-owned, 0600, parses, right label and program), `launchctl bootstrap system <plist>`; retries with backoff 5/10/20/30 s forever; success only when loaded **and** a pid appears on a later check |
| loaded, no pid for over a minute | `kickstart -k` |
| an unclaimed window: polls that see a request in some `req/` at least 5 s old add up to 45 s (150 s if any `inflight/` held a file at one of those polls; at least 5 polls either way) since the last relay activity | `kickstart -k`, at most once per 5 minutes; after 2 restarts with no activity in between it stops and reports `restarts did not help` until the relay shows activity |
| plist missing or invalid | restores the last-known-good copy and logs `RESTORED` |
| bootstrap of a valid plist failing for over a minute | restores the last-known-good copy if it differs |
| a valid plist that merely differs from the copy | nothing: the copy never overwrites a valid plist |

Why the stall signal is safe: a live relay claims a request (rename into `inflight/`) within about 150 ms, before it forwards, and every client withdraws its own request after 30 s and retries. So a frozen relay on a busy Mac never leaves one old file; it leaves a steady supply of 5–30 s old ones. The guard adds up the time of the polls that saw such a request, across different files. Activity (any change in the newest `inflight/`, `outbox/` or `res/` modification time, in any lane) resets the window. Claimed work in `inflight/` does not reset it but raises the bar from 45 s to 150 s: a frozen relay on a busy Mac nearly always holds claimed work, and a live relay under a slow cloud still claims new requests (a claim changes an `inflight/` folder), with each forward bounded by the relay's 25 s client timeout (about 50 s with a re-dial) and at most 8 forwards at once per lane, so 150 s with waiting requests and not one claim, hold or answer in any lane is above two forward timeouts plus 30 s and is not a slow cloud; an empty poll between two requests neither adds nor resets; a gap of over 30 s between the guard's own polls (sleep, or the guard starved) adds nothing, resets the window and starts a 60 s grace. A slow cloud keeps claiming and answering, which is activity; no internet moves it to `outbox/` under a live relay; an idle Mac has no requests; a wedged lane beside lanes that keep working keeps changing directories; a healthy relay under constant traffic never has a 5 s old request when the guard looks. A restart marks in-flight requests outcome-unknown, so with work in flight it waits for the higher bar. It would rather miss a partial stall than restart a working relay. Files present in a window that already earned a restart never count again, so an unreadable leftover cannot loop.

Files: `/Library/LaunchDaemons/ai.sirsi.router.relay-guard.plist` (0644, no secrets); `/var/db/sirsi-relay-guard/` (root 0700: `last-known-good.plist`, `rejected.plist`, `hold`, `guard.lock`, `last-kick`, `stall-window`); `/var/log/sirsi-relay-guard/` (root:wheel 0755, created by install: `relay-guard.log` with state changes only, 256 KiB cap and one `.1`; `status.json`, 0644, with state, last action, reason, time, counts and `unclaimed_seconds`; `guard.err`; no secrets). `/var/sirsipantheon` is owned by `_sirsipantheon`, so root never writes there: the guard checks that the log folder is a real directory owned by root and not writable by group or others before every write, and writes nothing if the check fails. The relay plist's `--spool` may be spelled `/var/sirsipantheon/relay` or `/private/var/sirsipantheon/relay` (the Studio's); any other path is "wrong program". A plist with no `ProcessType` key is valid.

**The copy holds the host token.** The guard refreshes `last-known-good.plist` (0600, file to file, `O_NOFOLLOW`) only after the relay has run 10+ minutes on the current plist. **When you rotate or revoke the host token, delete `/var/db/sirsi-relay-guard/last-known-good.plist` and `rejected.plist` (or let the guard refresh after 10 healthy minutes on the new plist)**, or a revoked token could come back.

Install or refresh (root, from the signed system copy; idempotent; replaces a running guard):

```bash
sudo /usr/local/libexec/sirsi-pantheon/sirsi router relay guard install
```

The pkg has no postinstall script today (`scripts/build-pkg.sh` passes no `--scripts`, and the package contract checks would need updating), so a pkg update does not install it. After an update the running guard notices its own binary was replaced and exits so launchd starts the new one; rerun `guard install` after a re-sign if it crash-loops (launchd pins a launch constraint at bootstrap).

Rollback: `sudo launchctl bootout system/ai.sirsi.router.relay-guard; sudo rm /Library/LaunchDaemons/ai.sirsi.router.relay-guard.plist; sudo rm -r /var/db/sirsi-relay-guard`. The relay is untouched.

Intentional relay stop (maintenance): `sudo sirsi router relay guard hold --minutes 20`. At most 30 minutes from the file's mtime, whatever it says inside. End early with `sudo rm /var/db/sirsi-relay-guard/hold`. The installer's own relay refresh holds `/Library/LaunchDaemons/.ai.sirsi.router.relay.plist.lifecycle-lock`; while it is held the guard does nothing.

Remote backstop, one fixed command from another Mac: `ssh <user>@<mac> /usr/local/libexec/sirsi-pantheon/sirsi router relay guard --once` evaluates and repairs once with the resident guard's own decision code and lock (about 25 s), reloads the guard daemon if it is not loaded, prints one JSON line (a frozen relay needs longer than 25 s to prove, so `--once` also acts when the resident guard's fresh `stall-window` record says stalled) `{"state","action","reason"}`. Exit codes: 0 healthy, 10 repaired, 11 held, 12 tried and failed, 13 cannot act. Not root, it re-executes itself through `/usr/bin/sudo -n` with no environment. A relay that is loaded with a pid is never restarted just because the caller could not reach the Mac.

`sirsi router doctor` warns when the system relay's live spawn type is background or the guard is not loaded.

## Danger

`sirsi router migrate-store` mirrors the source into the destination and **deletes** what the destination holds. Never point it at a live service.

## Pin the service's TLS key (opt-in)

By default a node trusts any certificate that verifies normally. To require the service's own key as well, set `SIRSI_ROUTER_SPKI_PIN` in the environment of the process that opens the https connection: the per-host relay (`sirsi router relay serve`, which holds the host token and so matters most), or a node using `SIRSI_ROUTER_URL=https://...` directly. Lanes on `spool://` need nothing. Install the relay with the variable exported and its launch agent carries it (launchd runs no shell, so `~/.zshenv` alone would never reach it); the relay refuses to start on a malformed pin instead of forwarding the host token unpinned.

```bash
# the pin of one certificate (leaf or CA) the service presents
echo | openssl s_client -connect <service-host>:443 -servername <service-host> 2>/dev/null \
  | openssl x509 -pubkey -noout | openssl pkey -pubin -outform der | openssl dgst -sha256 -binary | base64
```
`scripts/router-service/deploy.sh` prints the leaf pin at deploy time (recorded in the release manifest).

- The client still verifies the certificate normally; the pin is an additional requirement. It matches ANY certificate in the verified chain, so **pin the issuing CA, not the leaf**: managed certificates renew on a schedule and a leaf pin would lock every node out at the next renewal.
- Several pins, comma separated, allow rotation: add the new pin, roll it out, then drop the old one.
- Fails closed: a malformed pin, or a pin with a non-https URL, makes every call fail with an error naming `SIRSI_ROUTER_SPKI_PIN`. A wrong pin fails with "TLS public-key pin mismatch". Remove the variable to return to default trust.
- Status: supported and tested (`remote_pin_test.go`); **not enabled on the fleet**. Choosing which key to pin, and the rotation policy, is a security decision for the owner.
