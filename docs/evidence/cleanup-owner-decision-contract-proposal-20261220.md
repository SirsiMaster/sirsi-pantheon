# Cleanup owner-decision contract: source proposal, not authority

**Status: unapproved proposal and isolated fixtures only.** Base: Pantheon main
`fb36b1ffc04f1017b196866ebbf61daf715c7d6d`. No cleanup, owner decision,
production verifier, migration, deployment or approval is created here.

## Finding and existing contracts

`internal/verdict/learn.go` accepts a router item's `from: owner` and a path
anywhere in its rendered text. It does not check whether the owner said go or
no-go, or agreed to generalization. `Store.Record` remembers only the latest
reference, so repeated use adds weight and a previously used reference can
reverse a refusal. The CLI calls that check before recording. The fixture
`TestExistingOwnerReferenceIsNotActionBound` demonstrates both behaviors with
synthetic data; a passing test confirms the defect, not a fix. Existing
owner-weighted learned grants may already be affected.

ADR-121 is **Proposed** and expressly records the action-check gap. Router
decision items have sender/type/status/result metadata, but no documented
cleanup-specific structured action, path, and scope contract. The waiver check
in `internal/routerstore/requirements.go` applies to requirement waivers, not
cleanup, and does not establish that contract. The Ma'at decision journal
(`internal/maat/decisions.go`) identifies itself as an explanatory local
projection, not independent authorization. The owner-decision documents are
human-readable records, not a specified machine-verifiable cleanup format.
Therefore neither free text nor a `from` line can safely be promoted into a
cleanup go/no-go decision.

## Concrete proposed contract and source integration

Before implementing a production verifier, establish and approve a trusted,
owner-authenticated, immutable decision source and canonical wire schema. Each
decision must bind at least: immutable unique decision ID and revision/content
identity; the owner's authenticated identity; operation `cleanup`; explicit
`go` or `nogo`; one exact normalized path (including its host/home context);
and exact versus generalized scope. Generalization must name the actual
resulting pattern or a versioned algorithm, not merely allow an arbitrary CLI
flag. The authority must also provide an unambiguous ordering or explicit
supersession binding, so an earlier go cannot undo a later refusal. Define
revocation, availability and authenticated retrieval semantics, and whether
owner decisions may authorize a native tool command broader than the path.

The CLI should obtain the typed decision from that source and check every field
against the requested operation and scope; missing, ambiguous, unavailable,
changed, non-owner and mismatched evidence must fail closed. Do not parse
approval from narrative text or let caller-supplied fields attest themselves.
Under the existing store lock, persist an append-only, durable set of all used
decision identities and their bound fields, atomically with pattern updates.
Exact retries must have no effect on weight or current verdict; identity reuse
with different content/scope must fail. A fresh explicit owner go may reverse
an owner no-go only if the authority establishes it is later and in scope.
Continue to honor the fixed floor and overlapping no-go precedence.

`internal/verdict/owner_decision_proposal_test.go` contains a deliberately
non-production in-memory model of these constraints and synthetic positive and
negative examples. Its boolean authentication and integer sequence are
placeholders for a real authority, not claims that either exists. It does not
model generalized overlapping patterns, persistence, concurrent writes,
transport authentication, path aliasing, or a trustworthy chronology.
Those require integration fixtures, including duplicate IDs with changed
content, restart and concurrent record, disjoint and overlapping scopes,
legacy path spellings, and immutable-source substitution.

## Compatibility and safe migration decisions still required

Existing prose-only owner references cannot be automatically upgraded to
explicit approvals. Existing weighted aggregates do not preserve each prior
reference or action, so they cannot be reliably deduplicated or attributed.
An approved migration must preserve existing no-go and never protections while
quarantining unverified owner-derived go weight from authorization; preserve
the original store as evidence and require a fresh explicit decision or other
independently verified authority for restored grants. Review lane-derived
weight and mixed owner/lane aggregates instead of silently reclassifying them.
Unknown legacy chronology or overlapping generalized scopes must not grant a
reversal. A fail-closed rollout must cover both recording and weighing existing
data; stopping only new records leaves old weighted grants usable.

Until that contract and migration are approved and implemented, this branch
does not fix or qualify the production path. Do not use the current learned
owner references as proof of cleanup authorization. No fixture is a live
owner decision and no live deletion is authorized by this proposal.
