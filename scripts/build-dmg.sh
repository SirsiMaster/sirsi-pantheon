#!/bin/bash
# build-dmg.sh — Build a signed, notarized macOS DMG for Sirsi Pantheon.
# Usage: scripts/build-dmg.sh (--development | --release) [--version VERSION] [--arch ARCH]
# Requires macOS (hdiutil/codesign/notarytool are macOS-specific).
#
# Signing & notarization (the clean-install / no-FDA-churn contract):
#   - --release requires Developer ID Application signing, a notarization
#     credential set, stapling, and validation. It is the only mode allowed to
#     create a commercial-release filename.
#   - --development deliberately creates a -dev artifact and signs ad-hoc. It
#     is useful for local package work, but must never be presented as a release.
#
# Required environment / CI secrets for a real release:
#   DEVELOPER_ID_APPLICATION  e.g. "Developer ID Application: Sirsi … (TEAMID)"
#   APPLE_ID                  the Apple ID email used for notarization
#   APPLE_TEAM_ID             the 10-char Apple Developer Team ID
#   APPLE_APP_PASSWORD        an app-specific password for that Apple ID
# Or, on an enrolled signing Mac, APPLE_NOTARY_PROFILE names the existing
# notarytool keychain profile. That path keeps notarization credentials out of
# the environment and never exports them into CI logs or a build receipt.
#                             (appleid.apple.com → Sign-In & Security → App-Specific Passwords)
# The cert itself is imported into the build keychain by the CI workflow before
# this script runs (MACOS_CERTIFICATE / MACOS_CERTIFICATE_PWD).

set -euo pipefail

# Build artifacts must not depend on a caller's shell search path. In
# particular, a project-local PATH can shadow or hide the compiler, package,
# and macOS signing tools. These are the standard macOS/Homebrew locations;
# no current-directory or caller-provided directory is inherited.
export PATH="/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"

# --- Defaults ---
PROJECT_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
VERSION="$(tr -d '\n' < "${PROJECT_ROOT}/VERSION")"
ARCH="arm64"
MODE=""
BUILD_DIR="${PROJECT_ROOT}/bin"
APP_NAME="Pantheon.app"
BUNDLE_DIR="${PROJECT_ROOT}/${APP_NAME}"
DMG_VOLUME="Sirsi Pantheon"
GO_LDFLAGS="-s -w -X github.com/SirsiMaster/sirsi-pantheon/internal/version.Version=v${VERSION}"

# --- Parse flags ---
while [[ $# -gt 0 ]]; do
    case "$1" in
        --development)
            [[ -z "$MODE" ]] || { echo "ERROR: choose exactly one of --development or --release" >&2; exit 2; }
            MODE="development"; shift ;;
        --release)
            [[ -z "$MODE" ]] || { echo "ERROR: choose exactly one of --development or --release" >&2; exit 2; }
            MODE="release"; shift ;;
        --version) VERSION="$2"; GO_LDFLAGS="-s -w -X github.com/SirsiMaster/sirsi-pantheon/internal/version.Version=v${VERSION}"; shift 2 ;;
        --arch)    ARCH="$2"; shift 2 ;;
        *) echo "Unknown flag: $1"; echo "Usage: $0 (--development | --release) [--version VERSION] [--arch ARCH]"; exit 2 ;;
    esac
done

[[ -n "$MODE" ]] || { echo "ERROR: choose --development or --release explicitly" >&2; exit 2; }
if [[ "$MODE" == "release" ]]; then
    [[ "${PANTHEON_APOLLO_CAPABILITY:-}" == "enabled" || "${PANTHEON_APOLLO_CAPABILITY:-}" == "disabled" ]] || {
        echo "ERROR: release requires PANTHEON_APOLLO_CAPABILITY=enabled|disabled" >&2
        exit 2
    }
    APOLLO_CAPABILITY="$PANTHEON_APOLLO_CAPABILITY"
else
    # Local builds remain profile-optional; the resulting signed Info.plist
    # still records which capability the developer bundle actually contains.
    if [[ -n "${PANTHEON_APOLLO_CAPABILITY:-}" ]]; then
        APOLLO_CAPABILITY="$PANTHEON_APOLLO_CAPABILITY"
    elif [[ -n "${PANTHEON_APOLLO_PROFILE:-}" ]]; then
        APOLLO_CAPABILITY="enabled"
    else
        APOLLO_CAPABILITY="disabled"
    fi
    [[ "$APOLLO_CAPABILITY" == "enabled" || "$APOLLO_CAPABILITY" == "disabled" ]] || {
        echo "ERROR: development Apollo capability must be enabled or disabled" >&2
        exit 2
    }
fi
if [[ "$APOLLO_CAPABILITY" == "enabled" ]]; then
    [[ -n "${PANTHEON_APOLLO_PROFILE:-}" && "$PANTHEON_APOLLO_PROFILE" = /* && -f "$PANTHEON_APOLLO_PROFILE" && ! -L "$PANTHEON_APOLLO_PROFILE" ]] || {
        echo "ERROR: enabled Apollo capability requires an absolute regular non-symlink profile" >&2
        exit 1
    }
else
    [[ -z "${PANTHEON_APOLLO_PROFILE:-}" ]] || {
        echo "ERROR: disabled Apollo capability forbids PANTHEON_APOLLO_PROFILE" >&2
        exit 1
    }
fi
REMOTE_SIGNING=false
if [[ "$MODE" == "release" && "${PANTHEON_SIGNING_EXECUTION:-}" == "remote-service" ]]; then
    [[ -x "${PANTHEON_SIGN_CLIENT:-}" ]] || {
        echo "ERROR: remote signing service client is unavailable" >&2
        exit 1
    }
    REMOTE_SIGNING=true
fi
if [[ "$MODE" == "release" ]]; then
    # The enrolled signing service is the canonical secretless route. Only a
    # direct local signing run requires Apple credential variables here.
    if [[ "$REMOTE_SIGNING" != true ]]; then
        for required in DEVELOPER_ID_APPLICATION; do
            [[ -n "${!required:-}" ]] || { echo "ERROR: direct --release requires ${required}" >&2; exit 2; }
        done
        if [[ -z "${APPLE_NOTARY_PROFILE:-}" ]]; then
            for required in APPLE_ID APPLE_TEAM_ID APPLE_APP_PASSWORD; do
                [[ -n "${!required:-}" ]] || { echo "ERROR: direct --release requires ${required} or APPLE_NOTARY_PROFILE" >&2; exit 2; }
            done
        fi
    fi
    DMG_NAME="SirsiPantheon-${VERSION}-${ARCH}.dmg"
    ARTIFACT_LABEL="Commercial release"
else
    DMG_NAME="SirsiPantheon-${VERSION}-dev-${ARCH}.dmg"
    ARTIFACT_LABEL="Development"
fi
DMG_PATH="${BUILD_DIR}/${DMG_NAME}"
STAGING_DIR="${BUILD_DIR}/dmg-staging"

echo "Building Sirsi Pantheon ${MODE} DMG  (version ${VERSION}, arch ${ARCH})"

if [[ "$(uname -s)" != "Darwin" ]]; then
    echo "ERROR: DMG creation requires macOS."; exit 1
fi
mkdir -p "${BUILD_DIR}"

# --- Build the one canonical menu bar app ---
# The package must carry the native SwiftUI surface.  Falling back to the
# retired Go/systray implementation would create a different product with
# different workflows, so an absent Swift source is a build error.
[[ -f "${PROJECT_ROOT}/macapp/Package.swift" ]] || {
    echo "ERROR: canonical Swift menubar source is missing" >&2
    exit 1
}
echo "Compiling native menu bar app (macapp/, SwiftUI)..."
PANTHEON_BUILD_JOBS="${PANTHEON_BUILD_JOBS:-1}"
[[ "${PANTHEON_BUILD_JOBS}" =~ ^([1-9]|[1-5][0-9]|6[0-4])$ ]] || {
    echo "ERROR: PANTHEON_BUILD_JOBS must be an integer from 1 to 64" >&2
    exit 64
}
( cd "${PROJECT_ROOT}/macapp" && swift build -c release --jobs "${PANTHEON_BUILD_JOBS}" )
cp "${PROJECT_ROOT}/macapp/.build/release/SirsiMenubar" "${BUILD_DIR}/sirsi-menubar"

echo "Compiling sirsi CLI..."
# The macOS CLI links the native vitals surface; disabling CGO here produces a
# binary that cannot compile the same product that `make build` validates.
(
    MACOS_CLI_CACHE=$(/usr/bin/mktemp -d /private/tmp/pantheon-go-macos13.XXXXXXXX)
    trap '/bin/rm -r "${MACOS_CLI_CACHE:?}"' EXIT
    GOCACHE="$MACOS_CLI_CACHE" MACOSX_DEPLOYMENT_TARGET=13.0 \
    CGO_ENABLED=1 GOARCH="${ARCH}" go build -ldflags="${GO_LDFLAGS}" -o "${BUILD_DIR}/sirsi" ./cmd/sirsi/
)

# --- Assemble the .app bundle ---
echo "Assembling ${APP_NAME}..."
rm -rf "${BUNDLE_DIR}"
mkdir -p "${BUNDLE_DIR}/Contents/MacOS" "${BUNDLE_DIR}/Contents/Resources"
cp "${BUILD_DIR}/sirsi-menubar" "${BUNDLE_DIR}/Contents/MacOS/sirsi-menubar"
cp "${BUILD_DIR}/sirsi"         "${BUNDLE_DIR}/Contents/MacOS/sirsi"
python3 -B "${PROJECT_ROOT}/scripts/verify-macos-executables.py" "${ARCH}" "${BUNDLE_DIR}/Contents/MacOS/sirsi" "${BUNDLE_DIR}/Contents/MacOS/sirsi-menubar"
cp "${PROJECT_ROOT}/cmd/sirsi-menubar/bundle/Info.plist" "${BUNDLE_DIR}/Contents/Info.plist"
cp "${PROJECT_ROOT}/cmd/sirsi-menubar/bundle/PkgInfo"    "${BUNDLE_DIR}/Contents/PkgInfo"
cp "${PROJECT_ROOT}/cmd/sirsi-menubar/bundle/ai.sirsi.pantheon.plist" "${BUNDLE_DIR}/Contents/Resources/ai.sirsi.pantheon.plist"
cp "${PROJECT_ROOT}/docs/assets/sirsi-logo-white.png" "${BUNDLE_DIR}/Contents/Resources/sirsi-logo-white.png"
cp "${PROJECT_ROOT}/internal/seba/vendor/mermaid/THIRD-PARTY-NOTICES.txt" "${BUNDLE_DIR}/Contents/Resources/THIRD-PARTY-NOTICES.txt"
# Stack Lab is a shipped, inspectable recipe surface rather than build-only
# documentation.  Keep its contracts alongside the app they describe.
cp -R "${PROJECT_ROOT}/contracts/stacklab" "${BUNDLE_DIR}/Contents/Resources/StackLab"
# Private fleet profiles are deliberate build inputs, never source-tree
# discoveries or post-signature edits. Bind their exact bytes before signing.
# BEGIN tested Apollo inventory argument construction
# Keep this array nonempty under macOS Bash 3.2 with nounset; the profile pair
# is appended only when supplied.
APOLLO_INVENTORY_ARGS=(--apollo-capability "$APOLLO_CAPABILITY")
if [[ -n "${PANTHEON_APOLLO_PROFILE:-}" ]]; then
    mkdir -p "${BUNDLE_DIR}/Contents/Resources/Apollo"
    cp "$PANTHEON_APOLLO_PROFILE" "${BUNDLE_DIR}/Contents/Resources/Apollo/native-profile.json"
    # Standard installed app resources must remain readable after Installer
    # assigns root ownership. The input remains private; this profile contains
    # paths and public identities, never credentials or private keys.
    chmod 0644 "${BUNDLE_DIR}/Contents/Resources/Apollo/native-profile.json"
    APOLLO_INVENTORY_ARGS+=(--apollo-profile "$PANTHEON_APOLLO_PROFILE")
fi
# END tested Apollo inventory argument construction
# The supported caller selects a fresh path shared with the paired PKG build.
# The writer is create-only; stale paths remain untouched for reconciliation.
FROZEN_APOLLO_DIGESTS="${PANTHEON_APOLLO_DIGEST_RECEIPT:-}"
[[ -n "$FROZEN_APOLLO_DIGESTS" && "$FROZEN_APOLLO_DIGESTS" = /* ]] || {
    echo "ERROR: caller must select an absolute fresh PANTHEON_APOLLO_DIGEST_RECEIPT path" >&2
    exit 1
}
# Never ship the historical template version from the source plist.  The
# package and both executables are built from the requested release version.
/usr/libexec/PlistBuddy -c "Set :CFBundleShortVersionString ${VERSION}" "${BUNDLE_DIR}/Contents/Info.plist"
/usr/libexec/PlistBuddy -c "Set :CFBundleVersion ${VERSION}" "${BUNDLE_DIR}/Contents/Info.plist"
/usr/libexec/PlistBuddy -c "Set :SirsiApolloNativeCapability ${APOLLO_CAPABILITY}" "${BUNDLE_DIR}/Contents/Info.plist"
# AppleDouble sidecars are transport metadata, never product resources.  They
# can appear when a source tree crosses volumes; remove them before signing so
# a DMG and PKG cannot silently ship hidden duplicate payload entries.
/usr/bin/find "${BUNDLE_DIR}" -type f -name '._*' -delete
if /usr/bin/find "${BUNDLE_DIR}" -type f -name '._*' -print -quit | /usr/bin/grep -q .; then
    echo "ERROR: AppleDouble metadata remains in application bundle." >&2
    exit 1
fi

# Package installation assigns root ownership. Normalize only this generated
# bundle before signing: every directory traversable, resources world-readable,
# and only the two exact MacOS entry points executable. Refuse links/types first.
python3 -B "${PROJECT_ROOT}/scripts/artifact_modes.py" --bundle "${BUNDLE_DIR}"
# Verify the independently selected capability and exact profile before either
# local codesign or the remote signing client can receive the app.
# BEGIN tested pre-sign package-inventory command
"${BUILD_DIR}/sirsi" package-inventory \
    --app "${BUNDLE_DIR}" \
    --version "${VERSION}" \
    --build "${VERSION}" \
    --info-plist "${BUNDLE_DIR}/Contents/Info.plist" \
    --pkg-info "${PROJECT_ROOT}/cmd/sirsi-menubar/bundle/PkgInfo" \
    --launch-agent "${PROJECT_ROOT}/cmd/sirsi-menubar/bundle/ai.sirsi.pantheon.plist" \
    --brand-logo "${PROJECT_ROOT}/docs/assets/sirsi-logo-white.png" \
    "${APOLLO_INVENTORY_ARGS[@]}" \
    --write-frozen-digests "$FROZEN_APOLLO_DIGESTS"
# END tested pre-sign package-inventory command
# BEGIN tested frozen Apollo digest receipt read
if ! FROZEN_APOLLO_DIGEST_VALUES="$(python3 - "$FROZEN_APOLLO_DIGESTS" <<'PY'
import re, sys
values = {}
try:
    with open(sys.argv[1], encoding="ascii") as receipt:
        for line in receipt:
            key, sep, value = line.rstrip("\n").partition("=")
            if not sep or key in values:
                raise SystemExit("invalid frozen Apollo digest receipt")
            values[key] = value
except (OSError, UnicodeError):
    raise SystemExit("invalid frozen Apollo digest receipt")
if set(values) != {"info_sha256", "apollo_profile_sha256"}:
    raise SystemExit("incomplete frozen Apollo digest receipt")
if not re.fullmatch(r"[0-9a-f]{64}", values["info_sha256"]):
    raise SystemExit("invalid frozen Info.plist digest")
if values["apollo_profile_sha256"] != "absent" and not re.fullmatch(r"[0-9a-f]{64}", values["apollo_profile_sha256"]):
    raise SystemExit("invalid frozen Apollo profile digest")
print(values["info_sha256"], values["apollo_profile_sha256"])
PY
)"; then
    echo "ERROR: could not read the complete frozen Apollo digest receipt" >&2
    exit 1
fi
FROZEN_INFO_SHA256="${FROZEN_APOLLO_DIGEST_VALUES%% *}"
FROZEN_PROFILE_SHA256="${FROZEN_APOLLO_DIGEST_VALUES#* }"
[[ "$FROZEN_APOLLO_DIGEST_VALUES" == "$FROZEN_INFO_SHA256 $FROZEN_PROFILE_SHA256" && "$FROZEN_INFO_SHA256" =~ ^[0-9a-f]{64}$ && ( "$FROZEN_PROFILE_SHA256" == "absent" || "$FROZEN_PROFILE_SHA256" =~ ^[0-9a-f]{64}$ ) ]] || {
    echo "ERROR: invalid frozen Apollo digest receipt fields" >&2
    exit 1
}
# END tested frozen Apollo digest receipt read
FROZEN_APOLLO_ARGS=(--expected-info-sha256 "$FROZEN_INFO_SHA256" --expected-apollo-profile-sha256 "$FROZEN_PROFILE_SHA256")
if [[ "$MODE" == "release" ]]; then
    FROZEN_APOLLO_ARGS+=(--require-frozen-digests)
fi
# Signature metadata created from here must not inherit a private builder umask.
umask 022

# --- Code signing ---
if [[ "$MODE" == "release" ]]; then
    if [[ "$REMOTE_SIGNING" == true ]]; then
        echo "Signing through the enrolled Sirsi signing service."
        "${PANTHEON_SIGN_CLIENT}" "${BUNDLE_DIR}" app
        SIGNED_APP="$(dirname "${BUNDLE_DIR}")/signed-$(basename "${BUNDLE_DIR}")"
        [[ -d "$SIGNED_APP" ]] || { echo "ERROR: signing service returned no signed app" >&2; exit 1; }
        rm -rf "${BUNDLE_DIR}"
        mv "${SIGNED_APP}" "${BUNDLE_DIR}"
    else
        echo "Signing with Developer ID: ${DEVELOPER_ID_APPLICATION}"
        # Sign inner executables first (inside-out), then the bundle.
        for inner in "${BUNDLE_DIR}/Contents/MacOS/sirsi" "${BUNDLE_DIR}/Contents/MacOS/sirsi-menubar"; do
            codesign --force --options runtime --timestamp --sign "${DEVELOPER_ID_APPLICATION}" "${inner}"
        done
        codesign --force --options runtime --timestamp --sign "${DEVELOPER_ID_APPLICATION}" "${BUNDLE_DIR}"
        codesign --verify --deep --strict --verbose=2 "${BUNDLE_DIR}"
        # Apple accepts an app bundle for notarization inside a zip. Submit
        # the signed app before either outer container is assembled, then
        # staple the ticket to the app itself for offline verification.
        (
            archive_dir=$(/usr/bin/mktemp -d /private/tmp/pantheon-app-notary.XXXXXXXX)
            trap '/bin/rm -f "$archive_dir/Pantheon.zip"; /bin/rmdir "$archive_dir"' EXIT
            /usr/bin/ditto -c -k --keepParent "$BUNDLE_DIR" "$archive_dir/Pantheon.zip"
            "${PROJECT_ROOT}/scripts/notarize-release-artifact.sh" "$archive_dir/Pantheon.zip"
            /usr/bin/xcrun stapler staple "$BUNDLE_DIR"
        )
    fi
    # The remote service must return a stapled app too; a signed and notarized
    # outer image alone does not prove the embedded app carries its ticket.
    /usr/bin/xcrun stapler validate "$BUNDLE_DIR"
else
    echo "Signing ad-hoc development bundle (not distributable)."
    codesign --force --deep --sign - "${BUNDLE_DIR}"
fi

# Read-only mode check after signing; never repair an installed/signed bundle.
python3 -B "${PROJECT_ROOT}/scripts/verify-macos-executables.py" "${ARCH}" "${BUNDLE_DIR}/Contents/MacOS/sirsi" "${BUNDLE_DIR}/Contents/MacOS/sirsi-menubar"
python3 -B "${PROJECT_ROOT}/scripts/artifact_modes.py" --bundle "${BUNDLE_DIR}" --check

# Verify the final assembled payload through the canonical Go engine before it
# can cross a DMG boundary. This is non-executing inventory only: it retains
# descriptor-relative bundle reads, rejects unexpected entries, and binds the
# canonical PkgInfo and LaunchAgent source bytes.
echo "Verifying assembled Pantheon.app payload..."
"${BUILD_DIR}/sirsi" package-inventory \
    --app "${BUNDLE_DIR}" \
    --version "${VERSION}" \
    --build "${VERSION}" \
    --info-plist "${BUNDLE_DIR}/Contents/Info.plist" \
    --pkg-info "${PROJECT_ROOT}/cmd/sirsi-menubar/bundle/PkgInfo" \
    --launch-agent "${PROJECT_ROOT}/cmd/sirsi-menubar/bundle/ai.sirsi.pantheon.plist" \
    --brand-logo "${PROJECT_ROOT}/docs/assets/sirsi-logo-white.png" \
    --require-code-signature \
    "${APOLLO_INVENTORY_ARGS[@]}" \
    "${FROZEN_APOLLO_ARGS[@]}"

# --- Stage + create the DMG ---
echo "Creating DMG..."
rm -rf "${STAGING_DIR}"; mkdir -p "${STAGING_DIR}"
cp -R "${BUNDLE_DIR}" "${STAGING_DIR}/"
ln -s /Applications "${STAGING_DIR}/Applications"
if [[ "$MODE" == "release" ]]; then
    BUILD_CLASS="Commercial release: Developer ID signed, notarized, and stapled."
else
    BUILD_CLASS="Development build: ad-hoc signed and not for distribution."
fi
cat > "${STAGING_DIR}/README.txt" <<READMEEOF
Sirsi Pantheon — Unified DevOps Intelligence Platform

${BUILD_CLASS}

INSTALL
  1. Drag Pantheon.app into Applications.
  2. Launch it; grant Full Disk Access when prompted (one time).

The bundle includes the menu bar app and the sirsi CLI
(/Applications/Pantheon.app/Contents/MacOS/sirsi). To use the CLI in a terminal:
  alias sirsi="/Applications/Pantheon.app/Contents/MacOS/sirsi"
or: brew install sirsimaster/tools/sirsi-pantheon

More: https://sirsi.ai/pantheon
READMEEOF

rm -f "${DMG_PATH}"
hdiutil create -volname "${DMG_VOLUME}" -srcfolder "${STAGING_DIR}" -ov -format UDZO "${DMG_PATH}"
rm -rf "${STAGING_DIR}"

# --- Sign + notarize + staple the DMG (release builds only, AFTER it exists) ---
if [[ "$MODE" == "release" ]]; then
    if [[ "$REMOTE_SIGNING" == true ]]; then
        "${PANTHEON_SIGN_CLIENT}" "${DMG_PATH}" dmg
        SIGNED_DMG="$(dirname "${DMG_PATH}")/signed-$(basename "${DMG_PATH}")"
        [[ -f "$SIGNED_DMG" ]] || { echo "ERROR: signing service returned no signed DMG" >&2; exit 1; }
        rm -f "${DMG_PATH}"
        mv "${SIGNED_DMG}" "${DMG_PATH}"
    else
        codesign --force --timestamp --sign "${DEVELOPER_ID_APPLICATION}" "${DMG_PATH}"
        # The helper preserves the 20-minute notary bound and retries only a
        # documented transient multipart-upload deadline. It never converts a
        # failed notarization verdict into a distributable artifact.
        "${PROJECT_ROOT}/scripts/notarize-release-artifact.sh" "${DMG_PATH}"
        echo "Stapling notarization ticket..."
        xcrun stapler staple "${DMG_PATH}"
        xcrun stapler validate "${DMG_PATH}"
    fi
fi

# Bind the final image returned by the signer to the checked app payload.
(
    mountpoint=$(/usr/bin/mktemp -d /private/tmp/pantheon-final-dmg.XXXXXXXX)
    attached=0
    cleanup_mount() {
        if [[ "$attached" == 1 ]]; then
            /usr/bin/hdiutil detach "$mountpoint" >/dev/null || return 1
        fi
        # hdiutil can remove the mountpoint itself. Only remove an empty directory.
        if [[ -d "$mountpoint" ]]; then /bin/rmdir "$mountpoint"; fi
    }
    trap cleanup_mount EXIT
    /usr/bin/hdiutil attach -readonly -nobrowse -mountpoint "$mountpoint" "$DMG_PATH" >/dev/null
    attached=1
    final_app="$mountpoint/Pantheon.app"
    if [[ "$MODE" == "release" ]]; then /usr/bin/xcrun stapler validate "$final_app"; fi
    python3 -B "${PROJECT_ROOT}/scripts/verify-macos-executables.py" "$ARCH" "$final_app/Contents/MacOS/sirsi" "$final_app/Contents/MacOS/sirsi-menubar"
    /usr/bin/cmp -s "$final_app/Contents/MacOS/sirsi" "$BUNDLE_DIR/Contents/MacOS/sirsi" || { echo "ERROR: final DMG CLI differs from signed input" >&2; exit 1; }
    /usr/bin/cmp -s "$final_app/Contents/MacOS/sirsi-menubar" "$BUNDLE_DIR/Contents/MacOS/sirsi-menubar" || { echo "ERROR: final DMG menubar differs from signed input" >&2; exit 1; }
)

echo ""
echo "${ARTIFACT_LABEL} DMG created: ${DMG_PATH}"
ls -lh "${DMG_PATH}"
