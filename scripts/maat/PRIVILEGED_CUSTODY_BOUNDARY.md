# Privileged child custody boundary

At main 03e324c24, the fabric launcher binds its ordinary direct child before
exec and retains its unreaped PID using non-reaping waits. A credential-changing
exec may make Darwin libproc group-member metadata inaccessible. The observed
receipt reports that lookup failure, but does not itself establish the exact
kernel cause, the installer's final status, or descendant absence. Exit 78 and
retained cleanup debt are not proof that installation failed. Do not retry the
operation or infer completion from this design.

Counterexample: a child bound as an ordinary user execs a privileged program;
its BSD-info lookup fails. Treating that as an empty group or allowing UID drift
would conflate an invisible still-running member with a terminal singleton.
Alternatively, after reaping, a PID/PGID can be reused. A delayed killpg then
can target unrelated work. A group enumeration before killpg is not atomic with
the signal, and a child may leave the group. Neither a remembered PID, a UID,
a timestamp, a successful install transaction nor a double enumeration proves
complete ownership or absence of descendants.

The smallest safe current mitigation is fail closed: preserve the existing
wait/identity checks, never signal after custody becomes uncertain or the leader
is reaped, and retain cleanup/reservation debt rather than claim handback. This
is not a solution for completing privileged jobs; automatic lease expiry remains
possible and retained debt is not a durable process handle. No current receipt
makes that handle transferable to a later supervisor.

A future supported privileged workload needs an independently reviewed native
lifecycle authority established before payload release. It must bind a stable
kernel-held process identity across credential transitions, define a narrow
privilege and executable boundary, account for descendants that change group or
session, and provide an authenticated terminal/handback receipt. It must not
signal by recycled numeric ID or declare an invisible process absent. If the
platform cannot prove containment and race-free signaling under those constraints,
it must refuse before payload release. The mechanism and its platform behavior
remain unproven; no elevated execution is authorized by this document.

The synthetic tests in test_privilege_custody_design.py exercise explicit
observer denial and reaped-handle/reuse refusal using mocks only. They do not
simulate real kernel exec, prove visibility or certify installed behavior.
