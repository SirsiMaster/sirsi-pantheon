# 𓆄 Ma'at Quality Charter — The Pantheon Test Plan

## Overview
This document defines the canonical quality standards for the Sirsi Pantheon and its constituent deities (Anubis, Thoth, Ma'at, Horus, Ra, Seba). 

Quality is not a checkbox; it is the **Weighing of the Heart**. A module without tests is a module without truth.

## 1. The QA Sovereign: Ma'at
**Ma'at** is the deity responsible for the stewardship of this plan. 
- **Development**: Ma'at codifies these rules into executable assessments.
- **Administration**: Ma'at executes the tests and parses the results.
- **Validation**: Ma'at calculates the **Feather Weight (0-100)** score.
- **Insight**: Ma'at notifies other deities of their "quality debt." (e.g., "Horus, your index logic is only 40% verified; you are not yet canon.")

## 2. Test Architecture & Storage

### 2.1 Storage Locations
Tests follow the Go standard but are categorized by depth:
1.  **Unit Tests**: `internal/<pkg>/<pkg>_test.go`. Fast, zero side-effects.
2.  **Integration Tests**: `internal/<pkg>/<pkg>_sprint_test.go`. Exercises side-effects via Interface Injection.
3.  **Governance Tests**: `internal/maat/*_test.go`. Tests the testers — verifying that Ma'at's own logic is sound.

### 2.2 The "Interface Injection" Standard (Rule A16)
To achieve the **99% Coverage Target**, no logic may perform a system-level side effect directly.
- **Mocks**: Every side effect MUST have a mock implementation.
- **Determinism**: Tests must be 100% deterministic. No `time.Sleep`, no real network, no real file deletion on the host.

## 3. Metrics & Thresholds

| Metric | Level 1 (Alpha) | Level 2 (Beta) | Level 3 (Canon) |
|:-------|:----------------|:---------------|:----------------|
| **Weighted Coverage** | > 80% | > 90% | **99.0%** |
| **Critical Path Coverage** | 100% | 100% | 100% |
| **Feather Weight** | > 70 | > 85 | **> 95** |
| **Race Conditions** | Zero | Zero | Zero |

### 3.1 The Feather Weight Formula
The Feather Weight is a composite score calculated by Ma'at:
- **60%**: Statement Coverage (Weighted by module importance)
- **20%**: Canon Linkage (Does the code link to ADRs/Rules?)
- **20%**: Pipeline Integrity (Is CI green for this module?)

## 4. Current State (Session 16b)
- **Status**: Level 2 (Beta) achieved — **90.1% Weighted Coverage**.
- **Test Count**: 768 passing.
- **Projected tests needed for 99%**: ~232 more tests (Total: 1,000+).

## 5. Deployment to Tenant Apps
This Quality Charter applies to **Assiduous** and **FinalWishes** by inheritance (Rule 18).
- Ma'at will be deployed to those repos as a standalone binary in the next phase.
- Each tenant app will maintain its own `docs/QA_PLAN.md` mapping to its specific domain (e.g., Estate Planning logic vs Database integrity).

### Completion final-status entry regression (2026-10-24)

Original child scope: `completion-final-status-20261021`, not the entire CompassPoint workflow. The concrete selectors are now implemented rather than merely named:

- `./cmd/sirsi`: `^TestRouterCloseCompletionAuthorization$` invokes `routerCloseCmd.RunE`.
- `./cmd/sirsi-router-mcp`: `^TestHandleCloseCompletionAuthorization$` invokes `handleClose` with a real fixture claim/lease.

Each table contains nine named cases: completed, draft, blocked, ready-for-review, missing-status, malformed-status, completed-with-blockers, failed-verification, and malformed-json. A completed proof must commit its result; all refusals must leave the durable item unchanged, and MCP's existing claim must remain valid. The shared fixture owns HOME, registry, Git caller, and explicit SQLite store before any router API; no live canonical service or worker is involved. It executes the exact retained portfolio helper at SHA256 `a4953e61937d8bf03dfe9fbbcd6a0decb3fa44ad56fd4550fab0b0444cbf8ab9` against a complete contract, nonempty canon, and complete proof adapted from the existing helper scaffold. Instrumentation only records and forwards unchanged argv/stdin to that helper, propagating its exit status; replacing the pathname after capture tests the shared gate's `validate-completion` protocol without substituting validation semantics. Provenance is retained in `internal/completionproof/entryfixture/README.md`. This does not certify whole CompassPoint completion, installed behavior, or future external-helper parity.

Ma'at admission must retain actual JSON test events for both parent selectors and all eighteen subtests; an empty `-run` success is not evidence. Suggested independent negative control: omit the completion-proof gate call in one production entry only, keeping the fixture unchanged; its matrix must fail (missing validator receipt and/or an unauthorized mutation). No gate policy, coordination `--blocked`/`--ack` semantics, or legacy standalone validation is changed here.

### Build rules — warn first (2026-12-19, extends Rule A17)

Owner decision (card "Yes, warn first"): three build rules apply to every agent on every build. For the first few days Ma'at **warns and records; it blocks nothing**. The owner is then shown what *would* have been blocked (`sirsi maat build-rules --summary`) and decides whether any rule blocks. No new rule number: this sits under A17 because Ma'at is the QA Sovereign, and a number is assigned only if the owner turns a rule into a block.

1. **Reuse first.** A change that adds source or script files carries a `Reuses:` or `Evaluated-not-reused:` trailer naming what existing code it reused or evaluated and why that did not fit.
2. **A builder writes, a different agent reviews.** The range carries `Builder-Model:` and `Reviewed-by:`, and the reviewer is not the writer. The writer is read from `Builder-Agent:`, `Builder-Model:` and the commit author, never from `Co-Authored-By:` (it names the session's model even when a subagent wrote the code). Review happens after the push (PR, then a squash merge that keeps the PR's commit text), so the **reviewer trailer is judged on merged commits**: the pre-push hook passes `--pushing`, which records a missing `Reviewed-by:` as `pending` (no warning, not would-block); a reviewer who is the writer still warns. Checking commits already on main, a missing reviewer warns.
3. **One build folder per line of work.** Checkouts of one repository on the same branch or commit under the same folder are reported with count and bytes; nothing is deleted or moved.

Exempt (the whole list): docs and `*.md`, `changelog.d/`, `VERSION`, generated files (`*.pb.go`, `*_gen.go`, `zz_generated*`, `*.generated.*`), `testdata/` and `*_test.go`, and release-prep commits. Evidence: one JSON line per result in `~/.sirsi/evidence/build-rules/build-rules.jsonl` (local only; file names and counts, never file contents or commit text; bounded to 1 MiB). `--summary` counts **distinct** findings per rule + repo + key (range tip, new-file set, or duplicate-folder group, never its size), so a re-push or the same folders seen on every push count once; raw lines stay as written. Implementation: `internal/maat/buildrules`, `cmd/sirsi/maatbuildrules.go`; the pre-push hook calls it through `build_rules_warn` in `.githooks/gate-advise.sh`, which cannot change the gate's verdict. Repos without that hook are covered by the daily Horus duty `build-rules` (also `sirsi maat build-rules --sweep`): read-only, it judges each commit newly merged on the default remote branch of every repo directly under `~/Development` since the last sweep, **only commits dated 2026-12-20 or later** (owner decision 2026-12-19: nothing from before the rules is held against anyone; the date is checked per commit, so out-of-order dates cannot hide a newer commit). State is `sweep-state.json` beside the evidence file, keyed by a hash of the repo (an origin URL can carry a credential and is never written); first sight judges nothing older, and progress is saved after each judged commit, so a sweep cut short by its time bound continues where it stopped. The newest 200 new commits per repo per sweep are judged and the summary says how many were skipped. It runs the folder rule once for the dev folder, never fetches or writes inside a repo, and sends nothing.

---
**Custodian**: 𓆄 Ma'at
**Last Assessment**: Session 16b — 90.1% Passing.
