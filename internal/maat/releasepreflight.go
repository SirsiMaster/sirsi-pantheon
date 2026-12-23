package maat

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// ReleaseContractPreflight is Ma'at's local, non-executing observation of the
// source-level commercial-release boundary. It is evidence about a checkout,
// not evidence that a DMG, PKG, notarization, tag, cask, or installation exists.
type ReleaseContractPreflight struct {
	SchemaVersion int                  `json:"schema_version"`
	Root          string               `json:"root"`
	Fingerprint   string               `json:"fingerprint"`
	ReviewDigest  string               `json:"review_digest"`
	Files         []ObservedSourceFile `json:"files"`
	Verdict       MaatVerdict          `json:"verdict"`
}

// ObservedSourceFile is a stable local source snapshot. The path is relative
// to the resolved root so a user can inspect the same artifact that Ma'at
// assessed without treating an ambient absolute path as portable authority.
type ObservedSourceFile struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256,omitempty"`
	Size   int64  `json:"size,omitempty"`
	Error  string `json:"error,omitempty"`
}

type releaseContractRequirement struct {
	ID        string
	Path      string
	Needles   []string
	Forbidden []string
	Hint      string
}

var releaseContractRequirements = []releaseContractRequirement{
	{
		ID: "dmg-explicit-artifact-mode", Path: "scripts/build-dmg.sh",
		Needles: []string{
			`MODE="development"`, `MODE="release"`, `[[ -z "$MODE" ]] ||`, `[[ -n "$MODE" ]] ||`,
			`"${PANTHEON_SIGNING_EXECUTION:-}" == "remote-service"`, `[[ -x "${PANTHEON_SIGN_CLIENT:-}" ]] ||`,
			`if [[ "$REMOTE_SIGNING" != true ]]; then`, `for required in DEVELOPER_ID_APPLICATION; do`,
			`[[ -n "${!required:-}" ]] ||`, `if [[ -z "${APPLE_NOTARY_PROFILE:-}" ]]; then`,
			`for required in APPLE_ID APPLE_TEAM_ID APPLE_APP_PASSWORD; do`,
			`SirsiPantheon-${VERSION}-dev-${ARCH}.dmg`,
			`"${PANTHEON_SIGN_CLIENT}" "${BUNDLE_DIR}" app`, `"${PANTHEON_SIGN_CLIENT}" "${DMG_PATH}" dmg`,
			`codesign --verify --deep --strict`, `"${PROJECT_ROOT}/scripts/notarize-release-artifact.sh" "${DMG_PATH}"`,
			`xcrun stapler validate "${DMG_PATH}"`,
			`"${PROJECT_ROOT}/scripts/notarize-release-artifact.sh" "$archive_dir/Pantheon.zip"`,
			`/usr/bin/xcrun stapler staple "$BUNDLE_DIR"`, `/usr/bin/xcrun stapler validate "$BUNDLE_DIR"`,
			`/usr/bin/xcrun stapler validate "$final_app"`,
		},
		Hint: "Restore the explicit development/release DMG contract, then re-run this Ma'at preflight.",
	},
	{
		ID: "pkg-explicit-artifact-mode", Path: "scripts/build-pkg.sh",
		Needles: []string{
			`MODE="development"`, `MODE="release"`, `[[ -z "$MODE" ]] ||`, `[[ -n "$MODE" ]] ||`,
			`"${PANTHEON_SIGNING_EXECUTION:-}" == "remote-service"`, `[[ -x "${PANTHEON_SIGN_CLIENT:-}" ]] ||`,
			`if [[ "$REMOTE_SIGNING" != true ]]; then`, `for required in DEVELOPER_ID_INSTALLER; do`,
			`[[ -n "${!required:-}" ]] ||`, `if [[ -z "${APPLE_NOTARY_PROFILE:-}" ]]; then`,
			`for required in APPLE_ID APPLE_TEAM_ID APPLE_APP_PASSWORD; do`,
			`SirsiPantheon-${VERSION}-dev-${ARCH}.pkg`, `PKGBUILD_ARGS+=(--sign "$DEVELOPER_ID_INSTALLER")`,
			`"${PANTHEON_SIGN_CLIENT}" "${PKG_PATH}" pkg`, `/usr/sbin/pkgutil --check-signature "$PKG_PATH"`,
			`"${PROJECT_ROOT}/scripts/notarize-release-artifact.sh" "$PKG_PATH"`, `xcrun stapler validate "$PKG_PATH"`,
			`/usr/bin/xcrun stapler validate "$EXPANDED_ROOT/Payload/Applications/Pantheon.app"`,
			`/usr/bin/xcrun stapler validate "$FINAL_EXPANDED_ROOT/Payload/Applications/Pantheon.app"`,
		},
		Hint: "Restore the explicit development/release PKG contract, then re-run this Ma'at preflight.",
	},
	{
		ID: "publication-app-ticket", Path: "scripts/publish-release-assets.py",
		Needles: []string{`["/usr/bin/xcrun", "stapler", "validate", str(app)]`},
		Hint:    "Restore app ticket validation before publication, then re-run this Ma'at preflight.",
	},
	{
		ID: "delegated-notarization-contract", Path: "scripts/notarize-release-artifact.sh",
		Needles: []string{
			`xcrun_bin="/usr/bin/xcrun"`, `"$xcrun_bin" notarytool submit "$artifact"`,
			`--keychain-profile "$APPLE_NOTARY_PROFILE" --timeout 20m --wait`,
			`--apple-id "${APPLE_ID:?APPLE_ID is required}"`, `--team-id "${APPLE_TEAM_ID:?APPLE_TEAM_ID is required}"`,
			`--password "${APPLE_APP_PASSWORD:?APPLE_APP_PASSWORD is required}"`, `--timeout 20m --wait`,
			`if ! is_transient_upload_failure "$output" || [[ "$attempt" -eq "$attempt_limit" ]]; then`, `exit "$status"`,
		},
		Hint: "Restore the shared notarization helper's credential alternatives, awaited submission, and bounded fail-closed error handling; then re-run this source preflight. This does not inspect credentials or prove notarization.",
	},
	{
		ID: "delegated-signing-return-verification", Path: "tools/signing/sirsi-sign",
		Needles: []string{
			`TEAM=9D382WV988`, `pkgutil --check-signature "$V/$o"`, `Developer ID Installer: Sirsi Technologies Inc. ($TEAM)`,
			`codesign --verify --strict --deep "$V/$o"`, `^TeamIdentifier=$TEAM$`,
			`^Authority=Developer ID Application: Sirsi Technologies Inc. ($TEAM)$`, `[ $vok = 1 ] ||`, `exit 5;`,
		},
		Hint: "Restore the enrolled signing client's returned-artifact identity verification, then re-run this source preflight. Actual signing, notarization, and publication require separate release evidence.",
	},
	{
		ID: "tag-workflow-commercial-mode", Path: ".github/workflows/release.yml",
		Needles: []string{"scripts/build-dmg.sh --release", "scripts/build-pkg.sh --release"},
		Hint:    "Route tag publication only through --release packaging mode, then re-run this Ma'at preflight.",
	},
	{
		// Presence checks do not establish workflow ordering or execution.
		ID: "tag-workflow-main-ancestry", Path: ".github/workflows/release.yml",
		Needles: []string{
			`      - name: Verify release commit is on main
        run: bash scripts/check-release-main-ancestry.sh "$GITHUB_SHA"`,
			`      - name: Verify native attempt commit is on main
        run: bash scripts/check-release-main-ancestry.sh "$GITHUB_SHA"`,
			`      - name: Verify cask attempt commit is on main
        run: bash scripts/check-release-main-ancestry.sh "$GITHUB_SHA"`,
			`      - name: Verify cask publish commit is on main
        run: bash scripts/check-release-main-ancestry.sh "$GITHUB_SHA"`,
			`      - name: Verify npm attempt commit is on main
        run: bash scripts/check-release-main-ancestry.sh "$GITHUB_SHA"`,
		},
		Hint: "Restore the tag workflow's source ancestry check; this preflight does not establish execution or protect an altered workflow.",
	},
	{
		ID: "tag-main-ancestry-helper", Path: "scripts/check-release-main-ancestry.sh",
		Needles: []string{`git fetch --no-tags origin refs/heads/main`, `git rev-parse --verify 'FETCH_HEAD^{commit}'`, `git merge-base --is-ancestor "$event" "$main"`},
		Hint:    "Restore the fresh-main ancestry helper and test it independently; source text alone is not a release receipt.",
	},
	{
		ID: "delegated-workflow-signing", Path: ".github/workflows/release.yml",
		Needles: []string{
			`PANTHEON_CI_PRIVATE_CACHE_ONLY: '1'`,
			`      - name: Use release-only module cache`,
			`bash scripts/ci-private-sdk.sh bash scripts/release-check-modcache.sh`,
			`      - name: Verify delegated signer before reserving a draft`,
			`cmp -s "$HOME/sirsi-sign/bin/sirsi-signd.sh" tools/signing/sirsi-signd.sh`,
			`launchctl print "gui/$(id -u)/ai.sirsi.signd"`,
			`      - name: Select delegated signing client`,
			`echo "PANTHEON_SIGNING_EXECUTION=remote-service" >> "$GITHUB_ENV"`,
			`[[ "${PANTHEON_SIGNING_EXECUTION:-}" == remote-service ]] ||`,
		},
		Forbidden: []string{`secrets.MACOS_CERTIFICATE`, `secrets.MACOS_CERTIFICATE_PWD`, `secrets.KEYCHAIN_PWD`, `secrets.APPLE_APP_PASSWORD`, `secrets.APOLLO_CI_INFERENCE_READ_KEY`, `secrets.APOLLO_CI_MERCURY_READ_KEY`, `security import certificate.p12`, `security create-keychain`},
		Hint:      "Restore the workflow's delegated signer selection and pre-draft checks, then re-run this source preflight. This does not establish signer readiness or notarization; verify those through the qualified release route.",
	},
	{
		ID: "canonical-cask-publication-workflow", Path: ".github/workflows/release.yml",
		Needles: []string{"Publish canonical Homebrew Cask", "cask-release render", "cask-release verify"},
		Forbidden: []string{
			"Bump Homebrew Cask in tap",
			"perl -0pi",
			"git clone --depth 1",
		},
		Hint: "Publish the cask through the one canonical render, readback, and verify route; remove every mutable duplicate publisher.",
	},
	{
		// Presence checks only: they do not prove workflow ordering or that
		// the helper was executed. Artifact and fixture evidence is separate.
		ID: "cask-custody-workflow", Path: ".github/workflows/release.yml",
		Needles: []string{
			`name: pantheon-release-custody-${{ github.run_id }}`,
			`[[ "$(git rev-parse HEAD)" == "$COMMIT" ]] ||`,
			`CLI="$(python3 -B scripts/prepare-cask-cli.py`,
			`"${PANTHEON_CASK_CLI:?}" cask-release render`,
			`"${PANTHEON_CASK_CLI:?}" cask-release verify`,
			`echo "${CASK_SHA256}  sirsi-pantheon.rb" | sha256sum --check --strict`,
			`[[ "$PUBLIC_SHA" == "$SHA256" ]] ||`,
			`go build -o "$RUNNER_TEMP/cask-check" ./tools/cask-check`,
			`"$RUNNER_TEMP/cask-check" "$VERSION" "$SHA256" sirsi-pantheon.rb`,
			`"$RUNNER_TEMP/cask-check" "$VERSION" "$SHA256" published-cask.rb`,
		},
		Hint: "Restore same-run custody and the verified bundled CLI for Cask render and readback, then re-run this source preflight.",
	},
	{
		ID: "cask-hosted-verifier", Path: "tools/cask-check/main.go",
		Needles: []string{`caskrelease.Verify(raw, caskrelease.Input{Version: os.Args[1], DMGSHA256: os.Args[2]})`, `os.Exit(1)`},
		Hint:    "Restore the hosted exact-byte cask check that does not trust the preparing runner.",
	},
	{
		ID: "cask-custody-verification", Path: "scripts/prepare-cask-cli.py",
		Needles: []string{
			`record.get('commit') != commit or record.get('version') != version`,
			`custody.sha(regular(source / name)) != expected`,
			`custody.sha(regular(public_dmg)) != record['sha256'][names[0]]`,
			`custody.inspect_app_archive(archive)`,
			`info.get('CFBundleIdentifier') != 'ai.sirsi.pantheon'`,
			`info.get('CFBundleShortVersionString') != version`,
			`certificate leaf[subject.OU] = "9D382WV988"`,
			`(app, 'ai.sirsi.pantheon'), (cli, 'sirsi')`,
			`'/usr/bin/codesign', '--verify', '--strict', '--deep', '-R', requirement`,
		},
		Hint: "Restore source, public artifact, archive, bundle and signer identity checks before using the custody CLI.",
	},
	{
		ID: "cask-custody-archive", Path: "scripts/release-custody.py",
		Needles: []string{
			`def sha(path):`, `h = hashlib.sha256()`, `def inspect_app_archive(path):`,
			`raise RuntimeError('app archive entry traverses symlink')`,
			`raise RuntimeError('app archive symlink escapes app')`,
		},
		Hint: "Restore the shared custody digest and bounded app archive inspection used by the Cask helper.",
	},
	{
		ID: "make-target-separation", Path: "Makefile",
		Needles: []string{"dmg-dev:", "pkg-dev:", "release-dmg:", "release-pkg:", "macapp/Package.swift", "StackLab"},
		Hint:    "Keep local and commercial targets separate while composing the native menubar, CLI, and Stack Lab payload together.",
	},
	{
		ID: "stacklab-release-recipe", Path: "contracts/stacklab/pantheon-release-artifact-recipe-v1.json",
		Needles: []string{"stacklab.recipe.pantheon-release-artifact", "release-artifact-class-contract", "release-native-payload-composition", "commercial-sign-notary-publication-route", "canonical-cask-publication"},
		Hint:    "Restore the Stack Lab release-artifact recipe so the release boundary remains inspectable and replaceable.",
	},
	{
		ID: "canonical-cask-renderer", Path: "internal/caskrelease/cask.go",
		Needles: []string{"func Render", "func Verify", "exact canonical rendering"},
		Hint:    "Restore the side-effect-free canonical cask renderer and exact-byte verifier before re-running this Ma'at preflight.",
	},
	{
		ID: "canonical-cask-command", Path: "cmd/sirsi/cask_release.go",
		Needles: []string{"cask-release", "caskrelease.Render", "caskrelease.Verify"},
		Hint:    "Restore the typed cask render/verify command used by the tagged release workflow.",
	},
	{
		ID: "commercial-update-payload-eligibility", Path: "internal/updater/updater.go",
		Needles: []string{"ErrNoCompleteCommercialRelease", "IsCompleteCommercialRelease", "assetless or partial record"},
		Hint:    "Restore complete commercial-payload eligibility so a bare or partial GitHub release record cannot become an update.",
	},
	{
		ID: "unified-update-install-handoff", Path: "cmd/sirsi/update.go",
		Needles: []string{
			"Commercial Pantheon updates ship one app payload", "unified app installer",
			"installed version remains active", "Recovery: recheck later",
			`if handled, err := reconcilePendingMaatAppUpdate(); handled || err != nil {`,
			`return installAppRelease(rel)`, `return installAppReleaseWithMaat(rel)`,
			`return installAppRollbackWithMaat(rel)`,
			`report, err := reconcileMaatAppUpdateReport()`,
		},
		Forbidden: []string{"installCLIRelease", "schemaCompatibilityGate("},
		Hint:      "Restore the one unified app-update handoff; do not advertise a standalone CLI replacement outside the commercial payload.",
	},
	{
		ID: "retained-app-update-handoff", Path: "cmd/sirsi/update_app_darwin.go",
		// These are non-executing source-presence checks, not Go AST/order
		// proof or evidence of an installed update/rollback. The actual typed
		// owner fixtures qualify admission, readback and no-replay behavior.
		Needles: []string{
			`receipt, preflightErr := store.PreflightAppUpdate(manifest)`,
			`stored, err := store.RetainPreflightReceipt(receipt)`,
			`if err := maat.ProjectFailureMemoryPreflight(journal, stored); err != nil {`,
			`if receipt.Decision != maat.PreflightPass {`,
			`attempt, err := store.BeginAppUpdateAttempt(manifest, stored)`,
			`if err := maatAppUpdateDependencies.handoff(ctx, plan.Package); err != nil {`,
			`observation, observeErr := maatAppUpdateDependencies.observe(ctx)`,
			`if _, err := store.RecordAppUpdateInstalled(attempt, observation); err != nil {`,
			`func reconcileMaatAppUpdateObserved(ctx context.Context, store maatAppUpdateStore, attempt maat.AppUpdateAttempt)`,
		},
		Hint: "Restore the typed whole-app owner: retain complete preflight and durable intent before the Installer handoff, and resolve only exact installed app/helper readback; unknown handoff debt requires data-only recheck, never Installer replay.",
	},
	{
		ID: "static-contract-verifier", Path: "scripts/verify-commercial-release-contract.sh",
		Needles: []string{"commercial release contract: pass", "pantheon-release-artifact-recipe-v1.json"},
		Hint:    "Restore the release contract verifier and its Stack Lab recipe binding, then re-run this Ma'at preflight.",
	},
}

// PreflightReleaseContract observes the local source files that define the
// release boundary. It does not invoke make, a shell script, a compiler, an
// external process, a package tool, signing, notarization, or a network API.
// A failed observation returns a block verdict with an evidence-linked repair
// hint rather than leaving an operator with an unexplained status.
func PreflightReleaseContract(root string) (ReleaseContractPreflight, error) {
	return preflightReleaseContract(root, observeReleaseSource)
}

func preflightReleaseContract(root string, observe func(string, string) observedReleaseSource) (ReleaseContractPreflight, error) {
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return ReleaseContractPreflight{}, fmt.Errorf("maat release preflight: resolve root: %w", err)
	}
	resolvedRoot, err = filepath.Abs(resolvedRoot)
	if err != nil {
		return ReleaseContractPreflight{}, fmt.Errorf("maat release preflight: absolute root: %w", err)
	}
	info, err := os.Stat(resolvedRoot)
	if err != nil {
		return ReleaseContractPreflight{}, fmt.Errorf("maat release preflight: inspect root: %w", err)
	}
	if !info.IsDir() {
		return ReleaseContractPreflight{}, fmt.Errorf("maat release preflight: root is not a directory")
	}

	observed := make(map[string]ObservedSourceFile, len(releaseContractRequirements))
	snapshots := make(map[string]observedReleaseSource, len(releaseContractRequirements))
	checks := make([]FloorCheck, 0, len(releaseContractRequirements))
	findings := make([]ScreenFinding, 0)
	for _, requirement := range releaseContractRequirements {
		snapshot, ok := snapshots[requirement.Path]
		if !ok {
			snapshot = observe(resolvedRoot, requirement.Path)
			snapshots[requirement.Path] = snapshot
		}
		file := snapshot.File
		observed[requirement.Path] = file
		if file.Error != "" {
			checks = append(checks, FloorCheck{Name: requirement.ID, Passed: false, Detail: file.Error})
			findings = append(findings, releaseContractFinding(requirement, file.Error, file.SHA256))
			continue
		}

		missing := missingReleaseNeedles(string(snapshot.Raw), requirement.Needles)
		if len(missing) > 0 {
			detail := "missing required source contract: " + strings.Join(missing, ", ")
			checks = append(checks, FloorCheck{Name: requirement.ID, Passed: false, Detail: detail})
			findings = append(findings, releaseContractFinding(requirement, detail, file.SHA256))
			continue
		}
		forbidden := presentReleaseForbidden(string(snapshot.Raw), requirement.Forbidden)
		if len(forbidden) > 0 {
			detail := "forbidden source contract present: " + strings.Join(forbidden, ", ")
			checks = append(checks, FloorCheck{Name: requirement.ID, Passed: false, Detail: detail})
			findings = append(findings, releaseContractFinding(requirement, detail, file.SHA256))
			continue
		}
		checks = append(checks, FloorCheck{Name: requirement.ID, Passed: true, Detail: requirement.Path + ":sha256=" + file.SHA256})
	}

	files := make([]ObservedSourceFile, 0, len(observed))
	for _, file := range observed {
		files = append(files, file)
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	fingerprint := releaseContractFingerprint(files)
	floorPassed := len(findings) == 0
	weight := 100
	if !floorPassed {
		weight = 35
	}
	verdict, err := Screen(SystemOneScreen{
		Subject: VerdictSubject{
			Kind: "commit", Repo: filepath.Base(resolvedRoot), Ref: "release-artifact-contract",
			HeadSHA: "release-contract:sha256=" + fingerprint, Boundary: "delivery",
		},
		FeatherWeight: weight,
		Confidence:    1,
		Findings:      findings,
		Floor:         FloorResult{Passed: floorPassed, Checks: checks},
		Model:         ModelStamp{Provider: "local:maat-release-contract", Version: "v1", Local: true, LatencyMS: 0},
	})
	if err != nil {
		return ReleaseContractPreflight{}, fmt.Errorf("maat release preflight: construct verdict: %w", err)
	}
	result := ReleaseContractPreflight{
		SchemaVersion: SystemOneSchemaVersion,
		Root:          resolvedRoot,
		Fingerprint:   "sha256=" + fingerprint,
		Files:         files,
		Verdict:       verdict,
	}
	result.ReviewDigest, err = releaseReviewDigest(result)
	if err != nil {
		return ReleaseContractPreflight{}, fmt.Errorf("maat release preflight: review digest: %w", err)
	}
	return result, nil
}

// releaseReviewDigest binds the resolved root, observed files and exact verdict
// to a versioned review identity. It is not an atomic filesystem snapshot.
func releaseReviewDigest(p ReleaseContractPreflight) (string, error) {
	raw, err := json.Marshal(struct {
		Domain      string      `json:"domain"`
		Root        string      `json:"root"`
		Fingerprint string      `json:"fingerprint"`
		Verdict     MaatVerdict `json:"verdict"`
	}{"sirsi.maat.release-review.v1", p.Root, p.Fingerprint, p.Verdict})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return "sha256=" + hex.EncodeToString(sum[:]), nil
}

type observedReleaseSource struct {
	File ObservedSourceFile
	Raw  []byte
}

func observeReleaseSource(root, relative string) observedReleaseSource {
	file := ObservedSourceFile{Path: relative}
	path := filepath.Join(root, filepath.FromSlash(relative))
	info, err := os.Lstat(path)
	if err != nil {
		file.Error = "inspect source: " + err.Error()
		return observedReleaseSource{File: file}
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		file.Error = "source must be a regular non-symlink file"
		return observedReleaseSource{File: file}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		file.Error = "read source: " + err.Error()
		return observedReleaseSource{File: file}
	}
	post, err := os.Lstat(path)
	if err != nil || post.Mode()&os.ModeSymlink != 0 || !post.Mode().IsRegular() || !os.SameFile(info, post) || post.Size() != info.Size() {
		file.Error = "source identity changed during observation"
		return observedReleaseSource{File: file}
	}
	sum := sha256.Sum256(raw)
	file.SHA256 = hex.EncodeToString(sum[:])
	file.Size = info.Size()
	return observedReleaseSource{File: file, Raw: raw}
}

func missingReleaseNeedles(raw string, needles []string) []string {
	missing := make([]string, 0)
	for _, needle := range needles {
		if !strings.Contains(raw, needle) {
			missing = append(missing, needle)
		}
	}
	return missing
}

func presentReleaseForbidden(raw string, forbidden []string) []string {
	present := make([]string, 0)
	for _, needle := range forbidden {
		if strings.Contains(raw, needle) {
			present = append(present, needle)
		}
	}
	return present
}

func releaseContractFinding(requirement releaseContractRequirement, claim, observedHash string) ScreenFinding {
	evidence := requirement.Path
	if observedHash != "" {
		evidence += ":sha256=" + observedHash
	}
	return ScreenFinding{
		ID: requirement.ID, Severity: "block", Category: "release-contract", File: requirement.Path,
		Claim: claim, Evidence: evidence, Confidence: 1, FixHint: requirement.Hint,
	}
}

func releaseContractFingerprint(files []ObservedSourceFile) string {
	hash := sha256.New()
	for _, file := range files {
		fmt.Fprintf(hash, "%s\x00%d\x00%s\x00%s\n", file.Path, file.Size, file.SHA256, file.Error)
	}
	return hex.EncodeToString(hash.Sum(nil))
}
