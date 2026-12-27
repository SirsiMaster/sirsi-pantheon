# Fabric reconciliation census

## Ordinary work shares machines (owner correction, Oct20)

Registration, heartbeats, mailbox work and source coordination do not need a
compute reservation. Ordinary launcher jobs now default to `build`, with a
cooperative one-CPU mask (`--cpu-cores N` changes that budget). They can consume
a sufficient build floor beside another lane instead of demanding its full
machine. This mask is cooperative, not an OS CPU limit. The existing wire
regimes and share values are unchanged; no server-only protocol fence is added.

GPU/model launchers must explicitly request `--regime loaded`; isolated
measurements must explicitly request `--regime quiet --register-executor`.
Neither mode may borrow or relabel another job's reservation. Existing running
jobs and their reservations are not modified by this default change. Actual
memory pressure and lease/executor identity checks remain in force.

The raw CLI reserve default is also `build` in this source. An older installed
CLI may still default to quiet; use an explicit regime until its normal signed
update. Source changes are not proof of fleet adoption.

## Explicit quiet qualification

The native launcher accepts `--regime quiet` only together with
`--register-executor`. It asks the canonical scheduler for a new reservation
and refuses unless that exact executor receives a fresh full-share **quiet**
grant. A same-lane loaded grant is not borrowed or renamed; a CPU build floor
cannot authorize quiet work. The exact confirmed regime remains bound during
renewal and original supervisor deadline/cleanup rules still apply. Ordinary
GPU launches explicitly request loaded; CPU masks remain build-only.

This is a necessary interface correction, not a clean-host assertion. Before
publishing a quiet result, qualify actual competing CI/payload admission,
host/resource evidence, sample continuity and final ownership cleanup. Never
hide a `Runner.Worker`, relabel a loaded sample, run a second nested reservation
without an explicit owner, or stop foreign payloads to manufacture quiet. The
installed runner does not gain this interface until normal reviewed rollout.

Tests: `test_admitted_run.py` covers actual requested regime, no loaded borrowing,
wrong-regime/floor prelaunch refusal, missing native executor, unchanged default
placement and refusal of renewal scope changes. Test results must be recorded
separately; authored tests alone prove nothing about physical quiet.

## Native release executor (Oct20)

The self-hosted release job is an execution placement, not implicitly M5.
Its build/sign/notary payload runs through the checked-in `admitted-run.py`
as a destination-native `codex-pantheon` executor, with a fresh maintained
canonical CPU grant and a 1,500-second bound. Go and Swift compilation are
cooperatively limited to one compiler job; ordinary DMG builds also default to
one validated Swift job without Bash empty-array expansion. This is not an OS CPU quota or
security sandbox. A registration/admission refusal launches no
build; terminal release or executor-close failure prevents publication. The
existing rail-lock start hook is not admission. No signing credentials,
runner services, firewall settings or foreign payloads are changed by this
wrapper. Retain the supervisor's `~/.sirsi/evidence/maat-runs/*/terminal.json`
and qualify the actual GitHub signing run, not merely its runner's idle flag.

Source controls: `python3 scripts/maat/test_release_admission.py` and the
existing `test_admitted_run.py` lifecycle/refusal/cleanup tests. The contract
tests execute no signing, model, network or release payload.

This checkout's selector, when given v0.24.164/v0.24.165, uses the immutable
`release-snapshots/admitted-run-70503f210929.py` source snapshot and checks its
hash against the same pin as the protected installed supervisor. Other release
versions compare the maintained `admitted-run.py` with the installed runner.
The snapshot predates the fresh-executor provider identity fix; it is retained
only for the protected route and is not evidence of an installed host's bytes,
release qualification, or inclusion of later fixes. Existing v164/v165 tags
contain their own earlier selector and source; they are not changed by this
snapshot. The signature, host, ownership and installed-hash checks remain separate.

## Local scope and another agent's quiet window (warn-first)

Local scope never consults the scheduler, so it cannot defer for a booking. Before
admission it reads `sirsi maat should-defer <host> --json`; if another agent holds an
active quiet/loaded booking it prints one `Ma'at: quiet window active on <host> (held by
<agent> until <HH:MMZ>, booking <id>) ...` line to stderr, records it as
`quiet_window_notice` in the run's `terminal.json`, and runs anyway. An unreadable
reader fails open ("could not check"). `SIRSI_MAAT_QUIET_ENFORCE_LOCAL=1` (default off;
enabling it is an owner decision, owner rule 2026-12-19: new build rules warn first)
refuses such runs with exit 78. The frozen `release-snapshots/` copy is not edited.

## Registry snapshot continuity (Oct19)

The CLI compares thread payloads at save time using its own decoded schema, not raw
service JSON. Key ordering, normalized timestamps and newer unknown fields do
not make unrelated rows dirty. Registration, heartbeat and close leave those
rows byte-exact in the canonical store; actual target lifecycle and host fences
remain enforced. A closed unrelated row must not block a new executor. This is
a CLI correction, not a runner retry or a second registration. Qualify with
`TestRegistrationLeavesUnchangedServicePayloadsByteExact`,
`TestUnchangedThreadIsNotDirtyAcrossEncodings` and the existing
thread lifecycle/authority tests before signed client rollout. Do not change
the installed CI CLI hash until the exact signed successor is qualified.

## Job stop ownership (Oct19)

A compute grant is not permission to stop a process by pattern or PID. The
native runner rejects known direct/wrapped process-stop commands before
admission; its own launched-child teardown is unchanged. See
`docs/runbooks/maat-job-stop-ownership.md` for the adopted-service controller
protocol and the explicit same-UID/non-sandbox limitation.

For the already-installed three-part Claude hook chain, stage this runner as
`~/.claude/hooks/maat-job-stop-policy.py` and `job-stop-hook-chain.py` as the
existing `guard-pretool`, preserving original bytes first. This chain requires
the existing regular `guard-pretool.original-20261016` and
`maat-heavy-launch.py`; do not install it over an unrelated hook layout.
Validate staged hashes, make the files private executable, and replace the
chain only after the policy is in place. `check-installed-stop-hook.py` submits
inert tool JSON to that chain: it executes none of the supplied command text.
Test on each host under CPU-only admission. Do not replace an active recurring
job's hash-bound helper or restart any job to install the hook policy.

The wrapper, heavy-launch classifier, and stop-policy entry point accept a
complete UTF-8 JSON envelope up to 8 MiB; oversized, malformed, and non-finite
JSON is refused. The stop policy's separate shell-command length limit still
applies. This source change does not establish the installed legacy guard's
input limit or the timing and behavior of the complete installed chain.

### Foreground command whitespace

`heavy-launch.py` is the versioned source for the existing
`~/.claude/hooks/maat-heavy-launch.py` admission classifier. The imported
installed baseline is SHA256
`1c616cbeffd95e19989887a65c209e7643228b6e571c495bb6f595fff5d85a1a`.
The correction normalizes only outer shell whitespace before classification:
a terminal newline is not another executable command. Interior separators,
background execution, expansion and direct unadmitted workload checks remain
unchanged. Parser-only tests execute none of the supplied command text.
Preserve the installed baseline and original three-part chain during rollout;
replace only this admission classifier after exact-source review and test
qualification. A passing parser fixture is not proof of an attended lane's
actual front-door operation; retain that separate runtime readback.

The exact CompassPoint read payload additionally exposed `2>/dev/null` being
refused by the blanket redirection rule. Read/control command classification
now permits only that fixed null-stderr sink; the foreground runner path still
rejects redirection, and arbitrary targets, append/descriptor duplication,
direct workloads and extra executable commands remain refused. Retain the
actual payload separately: it had no newline, so the newline reproduction alone
must not be cited as its cause.

The fixed null-stderr recognition preserves raw quote/escape state and requires
an adjacent unquoted IO-number `2>` at a shell-word boundary. Never delete
quote-stripped argv tokens: `2 > /dev/null cat ...` names an executable `2`,
not a descriptor. Quoted/escaped/word-prefixed numbers and spaced `2 >` remain
refused; only the literal null-device target is supported. The rejected84d68503
token-deletion candidate is retained in Git and was never installed.

Unquoted carriage returns are refused, not normalized into whitespace: CR is
part of a shell word and stripping it can change the executable being checked.
Quoted CR remains data. Ordinary SP/TAB/LF padding and the exact CompassPoint
payload remain supported; no supplied command text runs in these fixtures.

## Safe native job and observer launchers

### Scoped native worker transport

Install `fabric-run.sh` as `~/.local/bin/sirsi-fabric-run` (0700), together with
`fabric-endpoints.py` at `~/.local/bin/fabric-endpoints.py` (0700). A peer's
tailnet address comes from this Mac's `tailscale status` (the one device whose
host name is the machine id), then from the private peer file
`~/.sirsi/fleet-peers.json` (your own file, mode 0600;
`{"peers":{"<machine id>":{"dest":"user@alias","alias":"alias",
"hosts":["<tailnet address>","<name>.local"],
"links":{"<origin machine id>":["<direct link address of this peer>"]}}}}`,
machine ids `M1`, `M5`, `M5-Studio`). The selector says when the two disagree or
when it falls back to the file. With neither, both commands refuse (exit 78).
Publish the
pair from the same reviewed source. This is an
operator shell helper using macOS OpenSSH/netcat, not a new model or router
store. Newly started declared Codex consumers select the `sirsi-router` named
profile: command networking is proxy-enforced and allows only the three
enrolled Tailscale IPs and two existing pinned LAN paths. Broad private-network
access, upstream proxy chaining and SOCKS UDP stay disabled. There is no public
wildcard or direct fallback. Managed administrator restrictions still apply;
this does not rewrite an already-running session's immutable instruction mask.

For an existing runtime that supplies the scoped local SOCKS proxy, use:

    ~/.local/bin/sirsi-fabric-run m1 --work my-own-work --cpu-cores 1 --timeout 90 -- /usr/bin/true

For remote dispatch, the default selects direct transport when no runtime proxy
is configured and uses a valid loopback SOCKS proxy when supplied. Conflicting
proxy variables, unsupported types and invalid ports are refused. Explicit
`--transport socks` requires a proxy; `--transport direct` refuses to bypass
one. A proven same-host dispatch remains local and preserves the payload's
environment. Planning does not select or probe a route; actual dispatch retains
the existing admission and strict host-key checks.

For a proven own target, the adjacent selector checks exact enrolled numeric
endpoint ownership in the kernel, non-loopback UP interface, native UUID and
real/effective UID against the existing target account. It uses the existing
normal registered local executor directly, with exact work/CPU/timeout/argv. The
UUID is executor observation, not invented target enrollment or a grant. Native
admission/registration remains authoritative. Local failure is terminal.

For remote/unknown targets, the helper takes only enrolled names, uses existing
strict host pins and public-key-only authentication, quotes every destination
argv element as data, and retains the caller's own logical lane. Remote origin SSH is
supervised as one CPU; the destination's actual local executor independently
registers/admit/heartbeats/releases with the requested capacity. No credentials
are copied into another runtime, and no arbitrary destination shell is exposed
as a new authority. This is cooperative same-user execution attribution, not a
new command-restricted SSH principal or protection against a malicious owner
account. For network routes, missing pins, keys, helper, proxy or supported managed policy fail
closed. Native destinations retain their own CLI/runtime/identity and the one
canonical router; no router database is copied.

The endpoint policy is in `fabric-endpoints.py`. When local link-monitor
metadata is available, it supplies current direct Thunderbolt candidates whose
local route uses a Thunderbolt port or Thunderbolt Bridge. When metadata is unavailable,
the policy tries the direct links listed in the peer file (`links`). Without them
there is no surveyed direct or relay candidate. It also classifies direct addresses
discovered via mDNS before trying the existing pinned Studio SSH-forwarding
path for M1↔M5, followed by RFC1918 LAN and Tailscale. Local metadata and route classification
do not prove peer identity or successful traffic, and the local route does not
prove a proxy's egress path. `.local` alone does not mean LAN: Thunderbolt, link-local,
loopback and public answers are not relabeled as Wi-Fi. Both hop identities
remain pinned; there is no new relay daemon or network bridge. If no enrolled
local path is permitted/reachable through a supplied SOCKS proxy, selection
uses that same proxy for later candidates; it never probes around the mask.

The bounded local link-monitor response is decoded as strict UTF-8. Invalid,
unavailable or oversized metadata remains unavailable; a reported address is
only a candidate until the pinned SSH connection authenticates its peer.

`/usr/bin/python3 ~/.local/bin/fabric-endpoints.py ssh-config` renders the native
`~/.ssh/sirsi_fleet.conf` profile from the same selector, without DNS or network
probes. OpenSSH takes the first value it finds: an earlier matching block can
override this profile's trust settings. Place the include before matching
settings and verify each effective alias with `ssh -G` before relying on its
dedicated host-key file. SHA owns reviewed per-host installation/readback. Preserve the old
profile as evidence and publish the complete new profile only after validating
it with `ssh -G`; do not restart sessions or rewrite keys. New connections use
the new policy; existing streams finish untouched. A host-key/authentication
failure is terminal, not a reason to try a less-trusted route. TCP availability
checks are not successful SSH, workload, payload or throughput evidence.
Native netcat probes use `-G 2` for the TCP connect deadline: `-w` alone is not
a macOS connect timeout. Actual tunnels use a bounded connect without an idle
timeout that would kill a healthy quiet SSH session.

Deterministic qualification: `python3 scripts/maat/fabric-endpoints.test.py`,
`python3 scripts/maat/fabric-run.test.py`,
`python3 scripts/maat/fabric-locality.test.py`, and
`python3 scripts/maat/fabric-self-dispatch.test.py` under an ordinary CPU-one admission.
Mocks cover six directed peer pairs, relay identity refusal and proxy behavior;
real `ssh -G` checks parser output only. Native qualification must separately
show each actual selected route, unchanged strict end/jump pins, a harmless
destination result and terminal cleanup. No M1 bulk-inference role is added.

`--plan` renders literal argv without launching anything; it is not execution
evidence. Actual qualification requires each lane's destination terminal and
cleanup readback. Do not count a configured/wakeable lane or source fixture as
an actual three-host pass. Roll out by updating the canonical pinned registry
and letting existing attended workers finish; never create a competing consumer
or disable their managed mask merely to claim success.

Classification: internal-tool. Users are Sirsi operators and registered execution lanes. The pain is orphan expensive work and repeated unsigned-observer prompts; the workflow is register → admit → supervise → prove cleanup. This reduces interruptions and operational support risk, not a separate priced product. SSA/Ma’at owns the launcher; Ra owns tool-hook integration; Claude Apollo M5 Rail approves Apollo enrollment and private telemetry. No credentials, permission-mode changes, global firewall changes, model downloads or benchmark claims are part of these tools.

Install `admitted-run.py` as `~/.local/bin/sirsi-maat-run` (0700). A caller supplies its **own** registered `SIRSI_AGENT_ID` and `SIRSI_THREAD_ID`, not another lane’s IDs:

With `--register-executor`, the spawned payload receives the fresh executor's
agent and thread, but not the launching conversation's Claude or Codex session
IDs. This prevents the parent's router marker or session lookup from replacing
the executor binding. Payloads that need a provider conversation must establish
their own session; ordinary runs without a fresh executor retain their environment.

```
~/.local/bin/sirsi-maat-run --work exact-work-label --timeout 300 -- /absolute/program argument
```

The actual local host is mapped to m1/m5/studio. The registered process anchor must be in the launcher's ancestry with unchanged kernel start time. A current reservation can be borrowed only with exact resource/holder/work, full share and fresh heartbeat; it is never released by a borrower. If the resource is free, the runner requests its own reservation, refuses any floor/denial/malformed/error reply, heartbeats that own reservation, and releases only its own ID. Child exit, timeout, lost admission and covered interruption lead to process-group termination/reap. Private terminals under `~/.sirsi/evidence/maat-runs/` hash argv rather than copying its content; release failures record debt. No model is loaded by a refusal test. Registration is observation, never automatic impersonation.

### Any fabric agent on any enrolled execution host

Owner policy (2026-10-18): a lane is not restricted to the Mac named in its id.
Use the existing authenticated, pinned fabric transport to the destination and
run its installed supervisor with `--agent <own-logical-lane> --register-executor`.
This creates a job-lifetime execution thread anchored to the actual destination
supervisor process, heartbeats it, and closes it after cleanup. It does not start
a new inbox consumer, change the logical agent, or move the canonical router.
Never pass the origin Mac's PID/thread as if it existed on the destination.
For example, from an already authenticated Studio shell:

```
~/.local/bin/sirsi-maat-run --agent claude-apollo-m5-rail --register-executor --work exact-work --timeout 300 -- /absolute/program argument
```

The destination's actual m1/m5/studio resource still requires an exact fresh
reservation (a sufficient build floor is valid for ordinary CPU work).
Another holder/work, an expired or unknown reservation,
wrong runtime, malformed registration, or unavailable canonical router refuses.
No home-machine affinity is imposed. This authenticates the destination execution
instance; it is NOT a portable assertion that a foreign origin PID is alive.
Existing transport credentials and service-side lane scopes still apply. No new
SSH trust, credential, permission-mode or model privileges are granted.

On Darwin the supervisor reads parent PID and start time from the public
`proc_pidinfo(PROC_PIDTBSDINFO)` kernel interface, not an external `ps` command.
This supports managed workers whose sandbox denies spawning `/bin/ps` while
retaining local ancestry/start verification. A denied, short, disappeared or
PID-mismatched kernel observation refuses; there is no cached-identity fallback.
The compatibility start string remains Go `time.ANSIC` in host-local time.

Local process-group cleanup also uses Darwin `proc_listpids(PROC_PGRP_ONLY)`
and BSD-info metadata in the actual supervisor process. Each call clears and
checks errno: the libproc wrapper returns zero both on an empty successful
enumeration and on syscall failure, so zero alone is not absence. Fresh
same-executor enumeration must include the supervisor's known-live PID, and
target membership must agree before/after metadata reads. BSD-info group reads
explicitly include the zombie table so the exact unreaped child remains an
observable cleanup anchor. Denial, truncation, malformed ABI/status, missing
member metadata or membership drift retain cleanup debt, never signal or
release on uncertainty. Darwin does not spawn `ps` or fall back to it after a
native failure. Non-Darwin retains the existing strict ps parser.

Source/ABI references: Apple's XNU `libsyscall/wrappers/libproc/libproc.c`
(`proc_listpids`), `bsd/kern/proc_info.c` (group enumeration, zombie-table arg)
and the installed SDK `sys/proc_info.h`/`sys/proc.h`. Unit controls in
`test_local_native_group.py` include denial-zero, partial/malformed lists,
positive-control failure, zombie metadata and a bounded actual own-child
natural-exit/no-signal check. Candidate source is not installed qualification;
the runtime custodian must retain fresh normal-admission evidence before
normal publication/install. No new reconciliation or replay path is added.

Use the installed CLI's `thread heartbeat --thread ID --json` as the exact
canonical row observation, avoiding the full-list OS reaper. This is an ordinary
own-session heartbeat, not a read-only fleet sweep: terminal/suspended records
cannot be revived. Destination executors recheck their retained handshake's local
kernel identity before that heartbeat and validate its returned row again after.
Every path checks exact owner/thread/status and actual kernel ancestry/start
before admission and immediately before child spawn. No foreign PID is trusted.
The selected observation is uncached and bounded to30seconds. Other control calls have
a60second bound because the deployed reservation command can publish its durable
grant before finishing its decision projection. Exact fresh admission and expiry
checks still run after every reply; no stale positive cache or lease grace is used.
The former whole-fleet registry read took18.29seconds for151 rows on M5, with a
separate SHA observation at45.289seconds, against the old eight-second deadline.

These are cooperative operational controls, not an OS security sandbox against same-user tampering, deliberately hidden workloads, escaped descendant sessions or supervisor SIGKILL. A native tool hook and per-runtime adoption must be proven separately. The execution timeout begins at child spawn; metadata and cleanup calls have their separate bounds. Do not mistake a receipt file's existence for live admission.

The fabric supervisor uses a separate Popen/session-group binding. It observes
the direct leader with non-reaping `waitid(WNOWAIT)` and takes a fresh
process-group snapshot before any reap (native libproc on Darwin). A terminal
leader whose snapshot contains exactly that retained zombie is reaped without
signaling. If live group members remain, cleanup sends TERM, observes both
leader status and group membership, escalates to KILL after the grace interval,
and requires the exact singleton leader zombie before the single final
`Popen.wait()`. Additional zombie members retain cleanup debt. The leader's
unreaped PID prevents reuse of the group identifier while any signal can be
sent. Snapshot denial, malformed or changing membership, and signal errors
are never interpreted as group absence. After TERM, snapshot failures are
reobserved within the grace and KILL deadlines while the leader remains
waitable; KILL still requires fresh WNOWAIT custody. Unresolved observation or
terminal status retains cleanup debt. For EPERM or ESRCH from a group signal,
cleanup performs an independent WNOWAIT and group snapshot; it accepts the
failed signal only when that predicate proves the exact singleton leader zombie.
`proc_listpids`
with before/after enumeration and per-PID metadata is a bounded, non-atomic
observation: a process can join or leave between reads, and descendants that
escape the session/group are outside its scope. This is not a proof of complete
descendant containment.

### Long runs, transport uncertainty and recurring jobs

`--timeout` is a total **per-child execution budget**, not a heartbeat TTL.
The 900- and 1700-second Studio preparation attempts stopped at those configured
limits despite continuing heartbeat renewal. Set an appropriate explicit budget
(at most 7200 seconds) for a long transfer. For large transfers use an owned
partial file, resumable transport and complete hash readback before publication;
a timeout is not permission to overwrite a destination or discard its partial.
The abandoned optional Studio training transaction must not be restarted.

New owned grants explicitly request a 240-second TTL. Only the server-confirmed
grant establishes authority; a shorter or different returned grant is not
silently extended. The supervisor retries transient control failures within the
remaining proven grant, with exact readback before renewal. A recovered read
alone never extends its deadline. Explicit denial, revocation, scope change or
expiry still stops immediately. Initial registration observations retry for at
most 120 seconds without starting compute; an uncertain registration is resolved
using the same generated thread ID, not a second registration.

Terminal evidence distinguishes `execution_timeout`, `proven_lease_expired`
and a recurring `job_timeout`; it includes the configured execution budget,
elapsed time and remaining proven grant. Reservation decisions preserve the
actual conflict's ID, holder, resource and expiry inputs plus pending cede IDs.
An uncertain release is resolved by exact ID and retained ownership fields.
Only a read proving that same owned grant remains active permits a release
retry; unavailable or changed readback remains explicit cleanup debt. This does
not authorize releasing other jobs or guessing the ID of an uncertain create.

`--register-executor` always requests its own canonical reservation, even when
`who-is-on` selects a foreign or old same-lane/work row. That observation is not
an admission decision for a new executor. The scheduler still determines the
actual permitted share; a returned CPU floor is never promoted to model/GPU
permission. A new executor does not borrow another job's unrenewable grant.

One foreground supervisor can own a finite recurring job without depending on
an IDE process remaining in its ancestry:

```
~/.local/bin/sirsi-maat-run --agent OWN-LANE --register-executor \
  --work OWN-WORK --iterations 18 --interval 60 --job-timeout 28800 \
  --timeout 1500 -- /absolute/program argument
```

Use the actual enrolled host's existing authenticated service environment.
A supported service manager may own this foreground process; do not use a
foreign desktop thread or wrap detached payloads in shell loops. Each iteration
obtains a new admission, records its result durably and releases its own grant.
Waiting retains no compute grant and only maintains executor liveness. The first
failed iteration or explicit control denial stops the entire job. Maximums are
1000 iterations, 3600 seconds between iterations and 86400 seconds total. There
is no automatic payload retry, indefinite lease, second inbox consumer, model
grant or silent background service installation. Actual service-manager and
lane-owned qualification must be recorded separately from source tests.

Install `observer-launch.sh` as `~/.local/bin/sirsi-apollo-observer-launch` (0700). Existing observer LaunchAgents prepend `/bin/sh` and this launcher to their unchanged executable/arguments. Only the enrolled executable locations, strict Sirsi Team9D382WV988/identifier requirement and lead-approved CDHash are executable; unsigned or different signed replacements refuse **before** opening a listener. `--verify-only <file>` checks staged/rollback files without executing them. The deployment preserves original binaries/plists. Rollback of the launcher means restoring its original plist while retaining the verified signed binary; never silently restore an unsigned listening service. Approval for the three unchanged private Tailscale endpoints is a separate durable lead decision, not a global firewall exception.

Verification: `python3 -B -m unittest discover -s scripts/maat -p 'test_*.py' -v`, `sh -n scripts/maat/observer-launch.sh`, actual signed/unsigned verify-only controls, actual registration/refusal/success/timeout controls, per-host binary and launcher hashes, strict signature checks, private-listener and peer health readback. Report native hook adoption gaps explicitly; source tests alone do not establish full fleet enforcement.

`python3 -B scripts/maat/fabric-reconcile.py > census.json` inspects the current host's pinned lane registry, conventional project roots, and every worktree linked by their Git common directories. Run it separately on each host. It makes no Git changes and never stages, commits, resets, cleans, prunes or deletes work.

`python3 -B -m unittest discover -s scripts/maat -p test_fabric_reconcile.py -v` verifies dirty/clean classification, unusual status names, empty-inventory refusal, and preservation of the real Git index.

Counts are **Git status entries**, not requirements, bytes, or logically distinct files: renames are deliberately represented without expensive rename detection. A clean worktree may still be detached or ahead of its upstream. Missing temporary worktree paths do not prove lost changes; reconcile their retained refs/objects before any administrative cleanup. Repeated worktrees sharing one common directory are enumerated once.

Reports contain private local path metadata and must remain in the operator's private evidence home, not public issues. They never read source contents or credentials. Ignored caches are not source work; private non-project home untracked files are deliberately excluded. A missing registry, unreadable repository, changing HEAD, unfinished Git operation or missing linked worktree prevents a global clean claim. Cloud helpers and other hosts require separate receipts.

Disposition order: observe → identify the real writer and ledger → checkpoint a coherent source unit → validate and scan → commit/publish through normal authority → repeat the census. Never manufacture a clean result by deleting work, hiding a stash, mixing unrelated changes, or closing the parent implementation request after a partial handoff.
# CPU build floor and exact grant lookup (Oct18)

`--cpu-cores N` explicitly declares a cooperative **CPU-only build** mask. It
may consume an active `regime=build` floor only when the canonical granted core
count is at least N. The child receives matching Go/OpenMP/BLAS thread limits.
This is not an OS sandbox or GPU/model permission; model launches retain the
default full-share requirement. Unknown, foreign, insufficient, stale, or
revoked grants still refuse. Exact newly acquired grants are observed through
their own heartbeat response, not the first holder on a shared machine.


### Restricted worker local write boundary

Future named `sirsi-router` consumers retain the existing relay root and add
only the local Ma’at `decisions.jsonl`, its `.decisions.jsonl.lock`, and the
supervisor's `~/.sirsi/evidence/maat-runs` directory. The journal lock is required
by the current append implementation; no whole-home, whole-`.sirsi`, keychain,
credentials, configuration or SSH directory is granted. Existing home rebasing
applies to these quoted registry paths on the destination host. The native
custodian must provision the ledger parent and evidence parent on a new host
before launching a restricted worker; the worker cannot create arbitrary
siblings. This registry source does not rewrite a live worker's immutable mask.
No reservation retry is authorized by a failed local write: inspect/release the
exact already-committed own grant before retrying admission.

Selective port of reviewed source `3fc331931730b78f23d9246fbe9b99b934a6b436`
onto released06cf; preserve all current identity, grants and network policy.
Source declarations/home-rebase regression are not permission-engine acceptance.
After reviewed publication, SSA must qualify a newly launched nominated worker's
actual effective policy: own journal append/lock and terminal evidence succeed,
while a synthetic unrelated sibling write is denied. Use a fresh own grant and
custodian-provisioned parents; never replay an earlier reservation or restart
existing workers to manufacture this proof. Installed acceptance remains open.

### Bounded heartbeat transport recovery

The supervisor reads an owned existing ID through `maat status --id <full-id>`;
it supplies no resource positional and accepts only the one returned row with
that exact ID. An older installed CLI without `status --id` support cannot run
this recovery path; update through the normal signed rollout before use. There
is no history-query fallback. Reads never refresh a lease. Only a confirmed
reserve/heartbeat response advances a monotonic deadline anchored before that
request, discounted by the returned heartbeat age and bounded by the actual
accepted TTL. Each renewal requires
fresh matching active ID/resource/holder/work/executor/share/capacity readback
and unchanged kernel executor ancestry. A failed mutation is never blindly
replayed and never triggers reserve, a new ID, or a share promotion.

Healthy remote exact-ID read/renewal runs at most once per30 seconds, shortened
for remaining accepted TTL. Local child completion is checked at most every two
seconds without inventory RPCs. Explicit revocation is observed on the next
healthy remote check (up to30 seconds plus bounded RPC latency, always before
the proven deadline); terminal acceptance requires its own exact readback.
After transport uncertainty, remote readback retries on1/2/4/8-second backoff.

For a newly submitted `MaatRead` that the relay determines never reached the
service, the relay returns 503 rather than enqueueing a read whose result can
no longer reach its caller. The supervisor recognizes this exact response only
for its own admission and deadline. Existing queued reads retain their legacy
classifier, including its risk of retrying ambiguous errors that may be
post-send. No durable lane frontier is added; this risk remains a release hold,
not a safety endorsement. Mutation custody and post-send unknown outcomes
otherwise retain their existing behavior. Pre-launch reads
and session mint failures still fail closed. Revocation during an outage cannot
be observed until a successful read; no read extends the proven lease deadline.

Recognized HTTP 502/503/504, TLS handshake timeout, relay outcome-unknown and
bounded RPC timeouts may retry with 1/2/4/8-second backoff only inside the proven
interval. RPC timeouts and child waits are clamped to the earlier execution/lease
deadline. Reads do not extend that interval even if an uncertain heartbeat may
have committed. Explicit denial, revocation, missing/expired/mismatched state,
malformed JSON and unclassified errors stop immediately. A borrowed reservation
is neither renewed nor released, and cannot extend the initial proven interval.
A terminal child receives no subsequent renewal. Cleanup terminates/reaps only
the launched child group and releases only the acquired reservation; unresolved
release or executor-close failures remain explicit cleanup debt.

Reproduce the deterministic clock/transport fixtures with:
`python3 -m unittest discover -s scripts/maat -p test_admitted_run.py -v`.
Tests mock transport/time for outages and also exercise a harmless real child
termination/reap and Darwin kernel identity. Run them under ordinary own Ma'at
admission. They do not qualify deployed long-running Apollo workloads; SSA owns
independent review, release and installed qualification.

Self-dispatch contract and actual module/fixture/proof boundaries:
`docs/stacklab/ra/canon/NATIVE_FABRIC_SELF_DISPATCH_V1.md`. `--plan` observes no
native state and displays locality only conditionally. Actual dispatch emits a
bounded closed JSON diagnostic to stderr, never payload stdout or a caller-chosen
path. Main correlates selector parent PID -> exec supervisor -> normal native
receipt; no new receipt framework is added. `admitted-run.py` is unchanged and
still derives its own resource/registration/admission under its existing policy.

Metadata cleanup uncertainty is terminal78 (no later route). The configured
account query shares the bounded owned-child mechanism with ioreg/ifconfig;
confirmed timeout/error is ordinary unknown, never invented local ownership.
