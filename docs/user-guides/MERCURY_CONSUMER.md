# Mercury monitor in Pantheon

`sirsi mercury` reads the existing Mercury dashboard and presents its current
state. `sirsi mercury --json` returns the complete structured read, including
source timestamps, nodes, links, calibration, unknown values and run state.
It does not start a run, probe bandwidth, sample a device or change a service.

The MCP tool `mercury_status` returns the same Go read model. It takes no
arguments: a model cannot turn it into an arbitrary URL fetcher or a run-control
tool. Mercury remains the authority for measurements; Pantheon is a consumer.

## Connection and recovery

By default, the reader uses the existing local monitor at
`http://127.0.0.1:8099/api/v1/dashboard`. An operator can select an existing
private monitor with `SIRSI_MERCURY_DASHBOARD_URL`. An explicitly empty value
disables reading and reports unconfigured. There is no automatic discovery,
public-network destination, proxy use, redirect, authentication change or
monitor installation.

Each read is bounded to two seconds, 8192 response-header bytes and 262144
response-body bytes. A failed read
reports unavailable, refused permission or incompatible data rather than
inventing a live snapshot. Refresh means invoking the read again; no background
cache is promoted to live state. If the monitor is unconfigured, select the
existing approved monitor. If it is unavailable, inspect its owned service and
Ra connectivity through their normal controls; this read-only command does not
silently restart it. Unknown measurements are null, not zero.

The snapshot retains the producer's original observations as evidence. Use the
assessed headline, scene and totals for current claims, not a raw historical
number inside that snapshot. Eligibility is evaluated at response completion;
expired or excessively future observations cannot animate traffic or contribute
to a current aggregate. Unavailable measurements are not labelled idle, and an
incomplete aggregate is not presented as a complete total.
The native link count is the number of links reported in the retained
snapshot, not the smaller number contributing to a throughput rate. It is
withheld if the snapshot has expired, the read failed, an older reader does not
provide the count, or the count disagrees with the snapshot. The count does
not certify that a cable is currently up or transferring data.
`read_at` records when the request started; it is not a measurement timestamp.
Producer `generated_at` and observation timestamps remain the measurement
evidence, and freshness is assessed once after the response is decoded.

Wire rates use the producer's decimal units. Compressed payload, gain,
calibration and run status retain their producer meaning. A successful GET does
not establish throughput qualification, quiet-window acceptance or all-machine
availability. The state and source timestamps must be interpreted together.

## Native app and web scope

The native Mercury workspace reads `sirsi mercury --json`, so the canonical Go
dashboard/v1 reader owns schema validation, units, calibration and projection.
The existing web console's Mercury view uses the same projection through its
GET-only `/api/mercury` adapter; it never takes a browser-supplied monitor URL.
Native Ra lane/admission and this Mac's hardware-transport receipts remain
separately labelled evidence. GPU work is calibrated work, not residency; power
is explicitly Unknown because dashboard/v1 does not expose it. The broader
native power obligation remains open without inventing producer fields.

The source restoration reuses the retained black/emerald/gold hardware and
card-edge cable scene, shared headline, run state and expandable measurement
details. Cable endpoints are diagram edges, not physical port positions.
Unknown family remains generic; reduced motion stops pulses. The retained wide
scene scrolls on narrow windows; independent narrow-layout fidelity remains a
producer/design obligation. Restoration and proof limits are tracked in
`docs/stacklab/MERCURY_CONSUMER_ADOPTION_20261023.md` and
`docs/stacklab/MERCURY_ORIGINAL_PARITY_20261025.md`. Authored source and fixtures
are not a claim of installed or independently approved web/native parity.

Refresh is a new read, never a restart, installer, run control or performance
probe. Offline, invalid, permission-required and partial states remain distinct;
elapsed time can make formerly current observations stale. A partial read may
still show fresh individual directions while withholding totals/gain. Changing
or leaving the native workspace cancels its owned read task; web navigation
aborts its own fetch. In-app endpoint editing remains the original documented
follow-up: use the existing explicit deployment configuration and ordinary Ra
connectivity/service inspection, not a new discovery or privilege path.

## Start a one-way run

In the native Mercury workspace, choose a current reported cable route, TCP or
RDMA, and a duration, then confirm **Start run**. Mercury checks its current
cable graph and admission again; it can refuse the request or queue it behind
existing work. “Accepted” does not mean measurements have started. If the
route changes before confirmation, choose it again. If the outcome is unknown,
check Mercury before trying again, including after an app restart.

The explicit `sirsi mercury start` command provides the same mutating action;
see `sirsi mercury start --help` for its sender, receiver, cable and duration
flags. Each confirmed request can queue a separate run. The initial native
control is one-way, uses Mercury with CPU decode and includes all offered cables
for the selected route. Native Stop, multi-city and round-trip controls remain
unavailable. Older Mercury forwarding monitors may mishandle a Stop request, so
the presence of Start does not certify Stop safety on an installed fleet.

## Method and release

Stack Lab recipe: `contracts/stacklab/mercury-consumer-recipe-v1.json`.
The shared core is `internal/mercury`; CLI and MCP remain thin adapters. Its
fixture suite covers producer samples, unknown fields, units, stale/future
snapshots, private address boundaries, malformed responses and cancellation.
The package inventory admits the exact recipe name, not an arbitrary folder.

Classification: platform-foundation until the integrated signed successor is
qualified. The operator and their local agents gain the same truthful monitor
view without a paid model. No independent willingness-to-pay validation is
claimed. Mercury owns producer operations, Pantheon owns consumer behavior, and
SSA owns signed release/installation. Completion evidence for this increment is
source review, focused normal/race/refusal tests, CLI/MCP parity and a bounded
live CLI readback; those do not substitute for installed-product evidence.

Repository source is authoritative. Reading Room and Workspace mirrors await
SSA's integrated runbook publication and are not claimed synchronized here.
