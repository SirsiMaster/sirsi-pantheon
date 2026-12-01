package maat

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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
	// preserves legacy keychain checks while excluding their execution and
	// imported signing secrets for the protected v165 route. Its reviewed
	// workflow bytes and causal route/retry/CI fixtures are pinned deliberately.
	pinned := map[string]string{
		"cmd/sirsi/update.go":            "6afdb9391a36adf4d1ca46d630bdeaa863f04002c4923ece204e41dafef09567",
		"cmd/sirsi/update_app_darwin.go": "9f511e04df804f3433e99d0404d8ed606d2d1f9f82f6fbb9d5910fd799f44a4e",
		// macOS 13 CLI target and final executable payload verification.
		"scripts/build-dmg.sh":                 "a30de50b3d7a0b664c0ad54b07fc7003ec966e516730f8c70933bd8df78198e3",
		"scripts/build-pkg.sh":                 "21e7db271bcefc8f1dda7e73928e4b0052de17fc5ffc7c0805e7be5427718da9",
		"scripts/publish-release-assets.py":    "08e1f43c0f8ea27542009344728401689f321e6d8e9793312ea0aaea4bf6edc9",
		"scripts/notarize-release-artifact.sh": "cf4112f04f90f1b8ac70e9aecd17ed87652e1718bb82dcecc6801efd03eab433",
		// Keep both reviewed source digests exact; changes require deliberate
		// provenance review while the negative contract controls remain in force.
		".github/workflows/release.yml": "1a9af4fbadd53039a7eb91f4778d56ea0c754a156830dcefb9d07fa7126bb988",
		"tools/signing/sirsi-sign":      "12829a2eda097571aa6d182ecb46328894e0e9390957649294898461107571ba",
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
		{"selected-keychain-existence", ".github/workflows/release.yml", `test -f "$KEYCHAIN"`, "installer-identity-keychain-preflight"},
		{"selected-keychain-absence-refusal", ".github/workflows/release.yml", `|| { echo "Selected signing keychain is absent: $KEYCHAIN" >&2; exit 1; }`, "installer-identity-keychain-preflight"},
		{"selected-keychain-comparison", ".github/workflows/release.yml", `if [ "$IMPORTED_INSTALLER" != "$DEVELOPER_ID_INSTALLER" ]; then`, "installer-identity-keychain-preflight"},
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
			if err := os.WriteFile(path, []byte(strings.ReplaceAll(string(raw), tc.control, "REMOVED_CONTROL")), 0o600); err != nil {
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
