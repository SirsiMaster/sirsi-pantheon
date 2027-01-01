package maat

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReleaseReviewDigestBindsRootFilesAndVerdict(t *testing.T) {
	firstRoot := makeReleaseContractFixture(t, false)
	secondRoot := makeReleaseContractFixture(t, false)
	first, err := PreflightReleaseContract(firstRoot)
	if err != nil {
		t.Fatal(err)
	}
	again, err := PreflightReleaseContract(firstRoot)
	if err != nil || again.ReviewDigest != first.ReviewDigest {
		t.Fatalf("unstable digest: %v", err)
	}
	other, err := PreflightReleaseContract(secondRoot)
	if err != nil {
		t.Fatal(err)
	}
	if first.Fingerprint != other.Fingerprint || first.ReviewDigest == other.ReviewDigest {
		t.Fatal("identical files at different roots must not share review authority")
	}
	changedVerdict := first
	changedVerdict.Verdict.FeatherWeight--
	changedDigest, err := releaseReviewDigest(changedVerdict)
	if err != nil || changedDigest == first.ReviewDigest {
		t.Fatal("verdict change did not change review digest")
	}
	path := filepath.Join(firstRoot, "scripts", "build-dmg.sh")
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("\n# changed fixture\n"); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	changed, err := PreflightReleaseContract(firstRoot)
	if err != nil || changed.ReviewDigest == first.ReviewDigest {
		t.Fatal("file change did not change review digest")
	}
}

func TestReleasePreflightReadsEachRequiredPathOnce(t *testing.T) {
	root := makeReleaseContractFixture(t, false)
	calls := map[string]int{}
	_, err := preflightReleaseContract(root, func(root, path string) observedReleaseSource {
		calls[path]++
		return observeReleaseSource(root, path)
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, requirement := range releaseContractRequirements {
		if calls[requirement.Path] != 1 {
			t.Fatalf("%s read %d times", requirement.Path, calls[requirement.Path])
		}
	}
}

func TestPreflightReleaseContractConstructsAStableDeliveryVerdict(t *testing.T) {
	root := makeReleaseContractFixture(t, false)
	first, err := PreflightReleaseContract(root)
	if err != nil {
		t.Fatal(err)
	}
	second, err := PreflightReleaseContract(root)
	if err != nil {
		t.Fatal(err)
	}
	if first.Fingerprint != second.Fingerprint || first.Verdict.Gate != GateEscalate || first.Verdict.Floor.Passed != true {
		t.Fatalf("first=%+v second=%+v", first, second)
	}
	if first.Verdict.Subject.Boundary != "delivery" || !strings.Contains(first.Verdict.Subject.HeadSHA, first.Fingerprint) {
		t.Fatalf("subject = %+v", first.Verdict.Subject)
	}
}

func TestPreflightReleaseContractBlocksAChangedOrMissingContract(t *testing.T) {
	root := makeReleaseContractFixture(t, true)
	preflight, err := PreflightReleaseContract(root)
	if err != nil {
		t.Fatal(err)
	}
	if preflight.Verdict.Gate != GateBlock || preflight.Verdict.Floor.Passed || len(preflight.Verdict.Findings) == 0 {
		t.Fatalf("preflight = %+v", preflight)
	}
	if preflight.Verdict.Findings[0].FixHint == "" || preflight.Verdict.Findings[0].Evidence == "" {
		t.Fatalf("finding = %+v", preflight.Verdict.Findings[0])
	}
}

func TestPreflightReleaseContractRejectsSymlinkedContractInput(t *testing.T) {
	root := makeReleaseContractFixture(t, false)
	source := filepath.Join(root, "scripts", "build-dmg.sh")
	copy := filepath.Join(root, "scripts", "build-dmg-copy.sh")
	if err := os.Rename(source, copy); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(copy, source); err != nil {
		t.Fatal(err)
	}
	preflight, err := PreflightReleaseContract(root)
	if err != nil {
		t.Fatal(err)
	}
	if preflight.Verdict.Gate != GateBlock || preflight.Verdict.Floor.Passed {
		t.Fatalf("preflight = %+v", preflight)
	}
}

func TestPreflightReleaseContractBlocksDuplicateCaskPublisher(t *testing.T) {
	root := makeReleaseContractFixture(t, false)
	workflow := filepath.Join(root, ".github", "workflows", "release.yml")
	raw, err := os.ReadFile(workflow)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(workflow, append(raw, []byte("\nperl -0pi\n")...), 0o600); err != nil {
		t.Fatal(err)
	}
	preflight, err := PreflightReleaseContract(root)
	if err != nil {
		t.Fatal(err)
	}
	if preflight.Verdict.Gate != GateBlock || preflight.Verdict.Floor.Passed {
		t.Fatalf("preflight = %+v", preflight)
	}
	for _, finding := range preflight.Verdict.Findings {
		if finding.ID == "canonical-cask-publication-workflow" && strings.Contains(finding.Claim, "perl -0pi") && finding.FixHint != "" {
			return
		}
	}
	t.Fatalf("cask publication finding = %+v", preflight.Verdict.Findings)
}

func TestReleasePublisherSelectsOnlyM1Signer(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "release.yml"))
	if err != nil {
		t.Fatal(err)
	}
	workflow := string(raw)
	step := "      - name: Build + sign + notarize DMG and PKG (arm64 — Apple silicon)\n"
	start := strings.Index(workflow, step)
	if start < 0 {
		t.Fatal("release signing step is missing")
	}
	rest := workflow[start+len(step):]
	end := strings.Index(rest, "      - name:")
	if end < 0 || strings.Count(workflow, "SIRSI_SIGN_HOSTS:") != 1 ||
		!strings.Contains(rest[:end], "\n          SIRSI_SIGN_HOSTS: sirsi-m1\n") {
		t.Fatal("release signing step must select only the enrolled M1 signer")
	}
}

func makeReleaseContractFixture(t *testing.T, broken bool) string {
	t.Helper()
	root := t.TempDir()
	// The notary helper retains published v0.24.130 bytes
	// (60b9963d73f66ed497e90fa127263cc1113f506a).
	// PR1353 d6079f900332d9a627ce9e8072cf562fb6ea5a17 deliberately
	// composes the reviewed exact-ID custody-aware signing client and release
	// workflow. Their exact bytes are pinned below; the client record does not
	// itself establish host-wide admission or prove remote job completion.
	// The builders deliberately bind the reviewed corrective134 mode/upgrade
	// source at6364a72f58847744716d3168f34b8d53d92e9f0c, not private-mode133.
	// The workflow pin adds draft-first publication on released132 base
	// 08843c54272a7ad6f6d2a431724bad98123d823f, not a policy stub.
	// The successor to published134 ba2a07bb adds only explicit Python -B
	// invocation flags to these three pinned scripts; signing/cask policy stays.
	// The unified command and typed retained-app owner below bind the actual
	// reviewed post137 O2/O4 source composed at7ad2bd6e; they are copied as
	// inert source bytes, never executed by this release source preflight.
	// The builder pins bind v149's explicit Apollo capability and shared
	// pre-sign receipt route, including its checked Bash 3.2 receipt reader.
	// Notary and retained-app owner pins remain independent.
	// PR1371 deliberately re-pins the signing client after its signing
	// hardening; the delegated-signing-return-verification needles are unchanged.
	// The sign-r3 follow-up re-pins it again: only the final done-marker branch
	// changes (verified + published but no marker = exit 9, not FAILED/exit 1).
	// No copied script is executed. Future route changes must deliberately
	// update this provenance and the observer together.
	// The v165 native continuation reuses the exact enrolled v164 pair and
	// retains the enrolled v164 pair. The current workflow delegates all tags
	// without importing credentials; its route and retry fixtures are pinned deliberately.
	// Cask custody candidate bf1b40b81beb09b31dfd69faa78f6af214b95268
	// changes only the Cask tail to verify the same-run signed app and use its
	// CLI. Pin the exact workflow and preparation helper; these source checks
	// do not themselves prove signature validation or authorize publication.
	// The cask split renders and verifies on the M1 without the tap token and
	// publishes those digest-bound bytes from a hosted Linux job, which hashes
	// the public DMG and re-verifies the exact bytes from source itself.
	pinned := map[string]string{
		// The read-only JSON check was reviewed separately from the unchanged
		// app installer handoff; update_app_darwin.go still checks direction.
		"cmd/sirsi/update.go":            "ce2f7eab85085a62de4298fbfe00e5d1f6f504fc856797da8e1d547c0110b1d5",
		"cmd/sirsi/update_app_darwin.go": "9f511e04df804f3433e99d0404d8ed606d2d1f9f82f6fbb9d5910fd799f44a4e",
		// macOS 13 CLI target and final executable payload verification.
		"scripts/build-dmg.sh":                 "9fa780518224e552b605027764ec1fc3108e2dbdb1c4f21bf4c1fbe288ac1ded",
		"scripts/build-pkg.sh":                 "21e7db271bcefc8f1dda7e73928e4b0052de17fc5ffc7c0805e7be5427718da9",
		"scripts/publish-release-assets.py":    "08e1f43c0f8ea27542009344728401689f321e6d8e9793312ea0aaea4bf6edc9",
		"scripts/notarize-release-artifact.sh": "cf4112f04f90f1b8ac70e9aecd17ed87652e1718bb82dcecc6801efd03eab433",
		// Keep both reviewed source digests exact; changes require deliberate
		// provenance review while the negative contract controls remain in force.
		// The ancestry candidate adds a prerequisite workflow check and helper;
		// pins attest reviewed source bytes, not execution or publication.
		".github/workflows/release.yml":          "7097ec17b276b47493976683a5a230bb277275f7a2b3a014298af37d1ae35093",
		"scripts/check-release-main-ancestry.sh": "01a2d82200fe53eaca3b3a75d08f0360473c6b9add55c718f2776441e4780663",
		"scripts/prepare-cask-cli.py":            "b382069f39af94608b2d2e80d009eee50d31a43f8ea0fc2299f8a1cb98792418",
		"scripts/release-custody.py":             "f60bd0824e5883ef2eeb41ee57965b06c85641b149cdcebf2e9c2f58da9dd4df",
		"tools/signing/sirsi-sign":               "12829a2eda097571aa6d182ecb46328894e0e9390957649294898461107571ba",
	}
	for _, requirement := range releaseContractRequirements {
		relative := requirement.Path
		content, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(relative)))
		if err != nil {
			t.Fatal(err)
		}
		if expected, ok := pinned[relative]; ok && fmt.Sprintf("%x", sha256.Sum256(content)) != expected {
			t.Fatalf("pinned release source changed: %s; update provenance and contract deliberately", relative)
		}
		path := filepath.Join(root, filepath.FromSlash(relative))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if broken {
		if err := os.WriteFile(filepath.Join(root, "scripts", "build-dmg.sh"), []byte("--development"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestPreflightReleaseContractMissingControlsStillBlock(t *testing.T) {
	for _, tc := range []struct{ name, path, control, check string }{
		{"unified-typed-owner", "cmd/sirsi/update.go", `return installAppReleaseWithMaat(rel)`, "unified-update-install-handoff"},
		{"pending-attempt-before-install", "cmd/sirsi/update.go", `if handled, err := reconcilePendingMaatAppUpdate(); handled || err != nil {`, "unified-update-install-handoff"},
		{"retained-complete-preflight", "cmd/sirsi/update_app_darwin.go", `stored, err := store.RetainPreflightReceipt(receipt)`, "retained-app-update-handoff"},
		{"durable-app-intent", "cmd/sirsi/update_app_darwin.go", `attempt, err := store.BeginAppUpdateAttempt(manifest, stored)`, "retained-app-update-handoff"},
		{"typed-installer-handoff", "cmd/sirsi/update_app_darwin.go", `if err := maatAppUpdateDependencies.handoff(ctx, plan.Package); err != nil {`, "retained-app-update-handoff"},
		{"installed-pair-readback", "cmd/sirsi/update_app_darwin.go", `observation, observeErr := maatAppUpdateDependencies.observe(ctx)`, "retained-app-update-handoff"},
		{"data-only-recovery-owner", "cmd/sirsi/update_app_darwin.go", `func reconcileMaatAppUpdateObserved(ctx context.Context, store maatAppUpdateStore, attempt maat.AppUpdateAttempt)`, "retained-app-update-handoff"},
		{"explicit-mode", "scripts/build-dmg.sh", `[[ -n "$MODE" ]] ||`, "dmg-explicit-artifact-mode"},
		{"mutually-exclusive-mode", "scripts/build-pkg.sh", `[[ -z "$MODE" ]] ||`, "pkg-explicit-artifact-mode"},
		{"application-identity", "scripts/build-dmg.sh", `for required in DEVELOPER_ID_APPLICATION; do`, "dmg-explicit-artifact-mode"},
		{"installer-identity", "scripts/build-pkg.sh", `for required in DEVELOPER_ID_INSTALLER; do`, "pkg-explicit-artifact-mode"},
		{"remote-client", "scripts/build-dmg.sh", `[[ -x "${PANTHEON_SIGN_CLIENT:-}" ]] ||`, "dmg-explicit-artifact-mode"},
		{"notary-delegation", "scripts/build-pkg.sh", `"${PROJECT_ROOT}/scripts/notarize-release-artifact.sh" "$PKG_PATH"`, "pkg-explicit-artifact-mode"},
		{"notary-wait", "scripts/notarize-release-artifact.sh", `--timeout 20m --wait`, "delegated-notarization-contract"},
		{"notary-failure", "scripts/notarize-release-artifact.sh", `exit "$status"`, "delegated-notarization-contract"},
		{"staple-validation", "scripts/build-dmg.sh", `xcrun stapler validate "${DMG_PATH}"`, "dmg-explicit-artifact-mode"},
		{"app-archive-notarization", "scripts/build-dmg.sh", `"${PROJECT_ROOT}/scripts/notarize-release-artifact.sh" "$archive_dir/Pantheon.zip"`, "dmg-explicit-artifact-mode"},
		{"app-stapling", "scripts/build-dmg.sh", `/usr/bin/xcrun stapler staple "$BUNDLE_DIR"`, "dmg-explicit-artifact-mode"},
		{"app-ticket-before-packaging", "scripts/build-dmg.sh", `/usr/bin/xcrun stapler validate "$BUNDLE_DIR"`, "dmg-explicit-artifact-mode"},
		{"image-app-ticket", "scripts/build-dmg.sh", `/usr/bin/xcrun stapler validate "$final_app"`, "dmg-explicit-artifact-mode"},
		{"package-app-ticket", "scripts/build-pkg.sh", `/usr/bin/xcrun stapler validate "$FINAL_EXPANDED_ROOT/Payload/Applications/Pantheon.app"`, "pkg-explicit-artifact-mode"},
		{"publication-app-ticket", "scripts/publish-release-assets.py", `["/usr/bin/xcrun", "stapler", "validate", str(app)]`, "publication-app-ticket"},
		{"remote-return-identity", "tools/signing/sirsi-sign", `[ $vok = 1 ] ||`, "delegated-signing-return-verification"},
		{"delegated-client", ".github/workflows/release.yml", `      - name: Select delegated signing client`, "delegated-workflow-signing"},
		{"main-ancestry-workflow", ".github/workflows/release.yml", `      - name: Verify release commit is on main
        run: bash scripts/check-release-main-ancestry.sh "$GITHUB_SHA"`, "tag-workflow-main-ancestry"},
		{"native-attempt-ancestry", ".github/workflows/release.yml", `      - name: Verify native attempt commit is on main
        run: bash scripts/check-release-main-ancestry.sh "$GITHUB_SHA"`, "tag-workflow-main-ancestry"},
		{"cask-attempt-ancestry", ".github/workflows/release.yml", `      - name: Verify cask attempt commit is on main
        run: bash scripts/check-release-main-ancestry.sh "$GITHUB_SHA"`, "tag-workflow-main-ancestry"},
		{"cask-publish-ancestry", ".github/workflows/release.yml", `      - name: Verify cask publish commit is on main
        run: bash scripts/check-release-main-ancestry.sh "$GITHUB_SHA"`, "tag-workflow-main-ancestry"},
		{"npm-attempt-ancestry", ".github/workflows/release.yml", `      - name: Verify npm attempt commit is on main
        run: bash scripts/check-release-main-ancestry.sh "$GITHUB_SHA"`, "tag-workflow-main-ancestry"},
		{"main-ancestry-helper", "scripts/check-release-main-ancestry.sh", `git merge-base --is-ancestor "$event" "$main"`, "tag-main-ancestry-helper"},
		{"delegated-enforced", ".github/workflows/release.yml", `[[ "${PANTHEON_SIGNING_EXECUTION:-}" == remote-service ]] ||`, "delegated-workflow-signing"},
		{"modcache-env", ".github/workflows/release.yml", `      - name: Use release-only module cache`, "delegated-workflow-signing"},
		{"modcache-preflight", ".github/workflows/release.yml", `bash scripts/ci-private-sdk.sh bash scripts/release-check-modcache.sh`, "delegated-workflow-signing"},
		{"delegated-daemon", ".github/workflows/release.yml", `launchctl print "gui/$(id -u)/ai.sirsi.signd"`, "delegated-workflow-signing"},
		{"cask-checkout", ".github/workflows/release.yml", `[[ "$(git rev-parse HEAD)" == "$COMMIT" ]] ||`, "cask-custody-workflow"},
		{"cask-prepare", ".github/workflows/release.yml", `CLI="$(python3 -B scripts/prepare-cask-cli.py`, "cask-custody-workflow"},
		{"cask-render", ".github/workflows/release.yml", `"${PANTHEON_CASK_CLI:?}" cask-release render`, "cask-custody-workflow"},
		{"cask-verify", ".github/workflows/release.yml", `"${PANTHEON_CASK_CLI:?}" cask-release verify`, "cask-custody-workflow"},
		{"cask-handoff-digest", ".github/workflows/release.yml", `echo "${CASK_SHA256}  sirsi-pantheon.rb" | sha256sum --check --strict`, "cask-custody-workflow"},
		{"cask-public-dmg-digest", ".github/workflows/release.yml", `[[ "$PUBLIC_SHA" == "$SHA256" ]] ||`, "cask-custody-workflow"},
		{"cask-check-build", ".github/workflows/release.yml", `go build -o "$RUNNER_TEMP/cask-check" ./tools/cask-check`, "cask-custody-workflow"},
		{"cask-before-publish", ".github/workflows/release.yml", `"$RUNNER_TEMP/cask-check" "$VERSION" "$SHA256" sirsi-pantheon.rb`, "cask-custody-workflow"},
		{"cask-readback", ".github/workflows/release.yml", `"$RUNNER_TEMP/cask-check" "$VERSION" "$SHA256" published-cask.rb`, "cask-custody-workflow"},
		{"cask-hosted-verifier", "tools/cask-check/main.go", `caskrelease.Verify(raw, caskrelease.Input{Version: os.Args[1], DMGSHA256: os.Args[2]})`, "cask-hosted-verifier"},
		{"custody-source-version", "scripts/prepare-cask-cli.py", `record.get('commit') != commit or record.get('version') != version`, "cask-custody-verification"},
		{"custody-input-digest", "scripts/prepare-cask-cli.py", `custody.sha(regular(source / name)) != expected`, "cask-custody-verification"},
		{"custody-public-dmg", "scripts/prepare-cask-cli.py", `custody.sha(regular(public_dmg)) != record['sha256'][names[0]]`, "cask-custody-verification"},
		{"custody-archive", "scripts/prepare-cask-cli.py", `custody.inspect_app_archive(archive)`, "cask-custody-verification"},
		{"custody-team", "scripts/prepare-cask-cli.py", `certificate leaf[subject.OU] = "9D382WV988"`, "cask-custody-verification"},
		{"custody-code-signature", "scripts/prepare-cask-cli.py", `'/usr/bin/codesign', '--verify', '--strict', '--deep', '-R', requirement`, "cask-custody-verification"},
		{"custody-archive-traversal", "scripts/release-custody.py", `raise RuntimeError('app archive entry traverses symlink')`, "cask-custody-archive"},
		{"custody-digest-implementation", "scripts/release-custody.py", `h = hashlib.sha256()`, "cask-custody-archive"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := makeReleaseContractFixture(t, false)
			path := filepath.Join(root, filepath.FromSlash(tc.path))
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(raw), tc.control) {
				t.Fatalf("mutation target absent: %q", tc.control)
			}
			replacement := "REMOVED_CONTROL"
			// Keep the older generic command-presence check intact while
			// independently removing the verified-CLI binding.
			if strings.HasSuffix(tc.name, "-ancestry") || tc.name == "main-ancestry-workflow" {
				replacement = strings.Replace(tc.control, "bash scripts/check-release-main-ancestry.sh", "echo REMOVED", 1)
			} else if tc.name == "cask-render" {
				replacement = "REMOVED_CONTROL cask-release render"
			} else if tc.name == "cask-verify" {
				replacement = "REMOVED_CONTROL cask-release verify"
			}
			if err := os.WriteFile(path, []byte(strings.ReplaceAll(string(raw), tc.control, replacement)), 0o600); err != nil {
				t.Fatal(err)
			}
			result, err := PreflightReleaseContract(root)
			if err != nil {
				t.Fatal(err)
			}
			if result.Verdict.Gate != GateBlock || result.Verdict.Floor.Passed {
				t.Fatalf("missing control accepted: %+v", result)
			}
			if len(result.Verdict.Findings) != 1 || result.Verdict.Findings[0].ID != tc.check {
				t.Fatalf("not a causal single-check refusal: %+v", result.Verdict.Findings)
			}
		})
	}
}
