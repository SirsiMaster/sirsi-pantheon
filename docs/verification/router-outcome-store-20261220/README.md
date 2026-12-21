# Isolated worker-outcome store verification

Base: `181f49a18` (`origin/main` at worktree creation). Host toolchain:
`go1.27.1 darwin/arm64`. Only temporary test directories and local compiler
outputs were used; no router service or production state was exercised.

* `go test -race -count=1 -v ./internal/routeroutcome` — final run PASS; exact
  output in `03-race-pass.log`. Independent-process contention is included.
* `go vet ./internal/routeroutcome` — exit 0, no output.
* `GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go test -c -o /tmp/router-outcome-store-linux.test ./internal/routeroutcome`
  — exit 0, no output; cross-compilation only, not a Linux execution test.

The first race command failed to compile on Darwin because `Stat_t.Mode` is
`uint16`; its raw output is `01-build-failure.log`. After that fix, the next
run failed because the test framework created fixture directories with mode
0755; the store correctly refused them. Its raw output is
`02-fixture-failure.log`. The fixture now explicitly sets mode 0700. Neither
failure is counted as a passing test. These tests do not prove power-loss
semantics or exercise a live integration.

## Consumed-state correction

Based on prototype commit `d04ed4b934529997be5fd05c4ce362fb7dbec082`,
`go test -race -count=1 -v ./internal/routeroutcome` passed on
`go1.27.1 darwin/arm64`; exact output is `04-consumed-race-pass.log`. It
includes every prior state, independent-process competing prepares, stale
generations, and injected uncertain consumption and failed resync.
`go vet ./internal/routeroutcome` exited 0 without output.
`GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go test -c -o /tmp/router-outcome-consumed-linux.test ./internal/routeroutcome`
exited 0 without output; this is cross-compilation only. The earlier
`03-race-pass.log` belongs to the pre-correction prototype, not this test run.
