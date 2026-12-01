#!/bin/bash
# build-pkg.sh — Package the already-built Pantheon.app as a macOS installer.
#
# The DMG builder is the single bundle producer.  This script deliberately
# consumes that bundle, so the drag-and-drop and installer artifacts cannot
# silently contain different engines, Stack Lab contracts, or version bytes.
set -euo pipefail

# See build-dmg.sh: a package must not depend on ambient project PATH entries
# for compiler or macOS packaging tool resolution.
export PATH="/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"

VERSION=""
ARCH="arm64"
MODE=""
PROJECT_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
APP_PATH="${PROJECT_ROOT}/Pantheon.app"
BUILD_DIR="${PROJECT_ROOT}/bin"

while [[ $# -gt 0 ]]; do
    case "$1" in
        --development)
            [[ -z "$MODE" ]] || { echo "ERROR: choose exactly one of --development or --release" >&2; exit 2; }
            MODE="development"; shift ;;
        --release)
            [[ -z "$MODE" ]] || { echo "ERROR: choose exactly one of --development or --release" >&2; exit 2; }
            MODE="release"; shift ;;
        --version) VERSION="$2"; shift 2 ;;
        --arch) ARCH="$2"; shift 2 ;;
        --app) APP_PATH="$2"; shift 2 ;;
        *) echo "Usage: $0 (--development | --release) --version VERSION [--arch ARCH] [--app PATH]" >&2; exit 2 ;;
    esac
done

[[ -n "$VERSION" ]] || { echo "ERROR: --version is required" >&2; exit 2; }
[[ -n "$MODE" ]] || { echo "ERROR: choose --development or --release explicitly" >&2; exit 2; }
[[ "$(uname -s)" == "Darwin" ]] || { echo "ERROR: PKG creation requires macOS" >&2; exit 1; }
if [[ "$MODE" == "release" ]]; then
    [[ "${PANTHEON_APOLLO_CAPABILITY:-}" == "enabled" || "${PANTHEON_APOLLO_CAPABILITY:-}" == "disabled" ]] || {
        echo "ERROR: release requires PANTHEON_APOLLO_CAPABILITY=enabled|disabled" >&2
        exit 2
    }
    APOLLO_CAPABILITY="$PANTHEON_APOLLO_CAPABILITY"
else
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
[[ -d "$APP_PATH" && ! -L "$APP_PATH" ]] || { echo "ERROR: expected a real Pantheon.app at $APP_PATH" >&2; exit 1; }
[[ -x "$APP_PATH/Contents/MacOS/sirsi" ]] || { echo "ERROR: Pantheon.app is missing sirsi" >&2; exit 1; }
[[ -x "$APP_PATH/Contents/MacOS/sirsi-menubar" ]] || { echo "ERROR: Pantheon.app is missing sirsi-menubar" >&2; exit 1; }
[[ -d "$APP_PATH/Contents/Resources/StackLab" ]] || { echo "ERROR: Pantheon.app is missing Stack Lab contracts" >&2; exit 1; }
# Reject a private signed input before any staging/copy/normalization. Repairing
# only its PKG copy would hide a bad DMG/source app. This check never chmods it.
python3 -B "${PROJECT_ROOT}/scripts/artifact_modes.py" --bundle "$APP_PATH" --check

REMOTE_SIGNING=false
if [[ "$MODE" == "release" && "${PANTHEON_SIGNING_EXECUTION:-}" == "remote-service" ]]; then
    [[ -x "${PANTHEON_SIGN_CLIENT:-}" ]] || {
        echo "ERROR: remote signing service client is unavailable" >&2
        exit 1
    }
    REMOTE_SIGNING=true
fi
if [[ "$MODE" == "release" ]]; then
    # The signer keeps notarization credentials on the enrolled signing Mac;
    # direct local signing remains explicitly credential-gated.
    if [[ "$REMOTE_SIGNING" != true ]]; then
        for required in DEVELOPER_ID_INSTALLER; do
            [[ -n "${!required:-}" ]] || { echo "ERROR: direct --release requires ${required}" >&2; exit 2; }
        done
        if [[ -z "${APPLE_NOTARY_PROFILE:-}" ]]; then
            for required in APPLE_ID APPLE_TEAM_ID APPLE_APP_PASSWORD; do
                [[ -n "${!required:-}" ]] || { echo "ERROR: direct --release requires ${required} or APPLE_NOTARY_PROFILE" >&2; exit 2; }
            done
        fi
    fi
    PKG_NAME="SirsiPantheon-${VERSION}-${ARCH}.pkg"
    ARTIFACT_LABEL="Commercial release"
else
    PKG_NAME="SirsiPantheon-${VERSION}-dev-${ARCH}.pkg"
    ARTIFACT_LABEL="Development"
fi

mkdir -p "$BUILD_DIR"
[[ -x "${BUILD_DIR}/sirsi" ]] || { echo "ERROR: source-built package inventory CLI is unavailable" >&2; exit 1; }
# BEGIN tested Apollo inventory argument construction
# Keep this array nonempty under macOS Bash 3.2 with nounset; the profile pair
# is appended only when supplied.
APOLLO_INVENTORY_ARGS=(--apollo-capability "$APOLLO_CAPABILITY")
if [[ -n "${PANTHEON_APOLLO_PROFILE:-}" ]]; then
    APOLLO_INVENTORY_ARGS+=(--apollo-profile "$PANTHEON_APOLLO_PROFILE")
fi
# END tested Apollo inventory argument construction
# Consume only the exact pre-sign receipt selected by the paired producer.
# Never recapture an already-built (and potentially signed) candidate here.
FROZEN_APOLLO_DIGESTS="${PANTHEON_APOLLO_DIGEST_RECEIPT:-}"
[[ -n "$FROZEN_APOLLO_DIGESTS" && "$FROZEN_APOLLO_DIGESTS" = /* ]] || {
    echo "ERROR: PKG requires the caller-selected pre-sign digest receipt" >&2
    exit 1
}
[[ -f "$FROZEN_APOLLO_DIGESTS" && ! -L "$FROZEN_APOLLO_DIGESTS" ]] || {
    echo "ERROR: PKG requires an existing regular pre-sign digest receipt from build-dmg.sh" >&2
    exit 1
}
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
# Reject capability/profile drift before pkgbuild or the package signer sees
# this candidate. The expected capability is a separate CLI argument, not
# inferred from the copied Info.plist.
python3 -B "${PROJECT_ROOT}/scripts/verify-macos-executables.py" "$ARCH" "$APP_PATH/Contents/MacOS/sirsi" "$APP_PATH/Contents/MacOS/sirsi-menubar"
# BEGIN tested pre-sign package-inventory command
"${BUILD_DIR}/sirsi" package-inventory \
    --app "$APP_PATH" \
    --version "$VERSION" \
    --build "$VERSION" \
    --info-plist "$APP_PATH/Contents/Info.plist" \
    --pkg-info "${PROJECT_ROOT}/cmd/sirsi-menubar/bundle/PkgInfo" \
    --launch-agent "${PROJECT_ROOT}/cmd/sirsi-menubar/bundle/ai.sirsi.pantheon.plist" \
    --brand-logo "${PROJECT_ROOT}/docs/assets/sirsi-logo-white.png" \
    --require-code-signature \
    "${APOLLO_INVENTORY_ARGS[@]}" \
    "${FROZEN_APOLLO_ARGS[@]}"
# END tested pre-sign package-inventory command
PAYLOAD_ROOT="$(mktemp -d /private/tmp/pantheon-pkg-payload.XXXXXX)"
PAYLOAD_ROOT_ID="$(/usr/bin/stat -f '%d:%i' "$PAYLOAD_ROOT")"

# The staging tree is this invocation's only mutable namespace. Retain its
# device/inode so an unrelated path substituted at the predictable temp name
# can never be removed by the EXIT handler. The cleanup deliberately uses
# find's no-follow default; symlinks are unlinked rather than traversed.
cleanup_payload_root() {
    local current_id=""
    if [[ -n "${PAYLOAD_ROOT:-}" && -n "${PAYLOAD_ROOT_ID:-}" && -d "$PAYLOAD_ROOT" ]]; then
        current_id="$(/usr/bin/stat -f '%d:%i' "$PAYLOAD_ROOT" 2>/dev/null || true)"
        if [[ "$current_id" == "$PAYLOAD_ROOT_ID" ]]; then
            /usr/bin/find "$PAYLOAD_ROOT" -depth -delete || \
                echo "WARNING: retained package staging cleanup debt at $PAYLOAD_ROOT" >&2
        else
            echo "WARNING: refusing to remove substituted package staging path $PAYLOAD_ROOT" >&2
        fi
    fi
}
trap cleanup_payload_root EXIT

PAYLOAD_APP_DIR="$PAYLOAD_ROOT/Applications"
PKG_PATH="$BUILD_DIR/$PKG_NAME"
mkdir -p "$PAYLOAD_APP_DIR"
# The payload staging tree is generated for this package only.  `ditto` with
# COPYFILE_DISABLE prevents Finder/resource-fork metadata from crossing the
# package boundary. Do not broadly clear xattrs here: macOS may attach
# protected provenance metadata that is unrelated to the payload and cannot
# safely be mutated by a package build. The pre- and post-pkgbuild AppleDouble
# scans below are the fail-closed proof that no transport metadata entered the
# installer payload.
COPYFILE_DISABLE=1 /usr/bin/ditto "$APP_PATH" "$PAYLOAD_APP_DIR/Pantheon.app"
# Update the pre-existing system dispatcher with the SAME signed CLI as the
# app. Package assembly never creates a service or activates/restarts it.
SYSTEM_CLI_DIR="$PAYLOAD_ROOT/usr/local/libexec/sirsi-pantheon"
mkdir -p "$SYSTEM_CLI_DIR"
/bin/cp -p "$APP_PATH/Contents/MacOS/sirsi" "$SYSTEM_CLI_DIR/sirsi"
/usr/bin/cmp -s "$APP_PATH/Contents/MacOS/sirsi" "$SYSTEM_CLI_DIR/sirsi" || { echo "ERROR: system and app CLI payload bytes differ" >&2; exit 1; }
# Staging metadata is Installer metadata: owner readability is insufficient once
# pkgbuild assigns root ownership. Do not mutate the signed source app; normalize
# only our owned copy, including all /usr ancestors and the exact system CLI.
python3 -B "${PROJECT_ROOT}/scripts/artifact_modes.py" --payload "$PAYLOAD_ROOT"
if /usr/bin/find "$PAYLOAD_ROOT" -type f -name '._*' -print -quit | /usr/bin/grep -q .; then
    echo "ERROR: refusing PKG payload containing AppleDouble metadata." >&2
    exit 1
fi

PKGBUILD_ARGS=(
    --root "$PAYLOAD_ROOT"
    --component-plist "${PROJECT_ROOT}/scripts/pantheon-pkg-components.plist"
    --install-location /
    --identifier ai.sirsi.pantheon
    --version "$VERSION"
)
if [[ "$MODE" == "release" ]]; then
    if [[ "$REMOTE_SIGNING" != true ]]; then
        PKGBUILD_ARGS+=(--sign "$DEVELOPER_ID_INSTALLER")
    fi
else
    echo "Creating unsigned development PKG (not distributable)." >&2
fi
PKGBUILD_ARGS+=("$PKG_PATH")
COPYFILE_DISABLE=1 /usr/bin/pkgbuild "${PKGBUILD_ARGS[@]}"

# `pkgutil --payload-files` includes metadata records that look like
# AppleDouble paths.  Inspect the expanded archive instead: this proves what
# Installer will actually unpack and verifies the Stack Lab release contract
# survived the package boundary.
EXPANDED_ROOT="$PAYLOAD_ROOT/expanded-payload"
/usr/sbin/pkgutil --expand-full "$PKG_PATH" "$EXPANDED_ROOT"
if [[ "$MODE" == "release" ]]; then
    /usr/bin/xcrun stapler validate "$EXPANDED_ROOT/Payload/Applications/Pantheon.app"
fi
python3 -B "${PROJECT_ROOT}/scripts/package_info_contract.py" "$EXPANDED_ROOT/PackageInfo" "$VERSION" "$VERSION"
python3 -B "${PROJECT_ROOT}/scripts/artifact_modes.py" --payload "$EXPANDED_ROOT/Payload" --check
/usr/bin/cmp -s "$EXPANDED_ROOT/Payload/Applications/Pantheon.app/Contents/MacOS/sirsi" "$EXPANDED_ROOT/Payload/usr/local/libexec/sirsi-pantheon/sirsi" || { echo "ERROR: expanded installer system and app CLI bytes differ" >&2; exit 1; }
python3 -B "${PROJECT_ROOT}/scripts/verify-macos-executables.py" "$ARCH" "$EXPANDED_ROOT/Payload/Applications/Pantheon.app/Contents/MacOS/sirsi" "$EXPANDED_ROOT/Payload/Applications/Pantheon.app/Contents/MacOS/sirsi-menubar" "$EXPANDED_ROOT/Payload/usr/local/libexec/sirsi-pantheon/sirsi"
if /usr/bin/find "$EXPANDED_ROOT" -type f -name '._*' -print -quit | /usr/bin/grep -q .; then
    echo "ERROR: refusing PKG with AppleDouble files in its expanded payload." >&2
    exit 1
fi
if [[ ! -f "$EXPANDED_ROOT/Payload/Applications/Pantheon.app/Contents/Resources/StackLab/ra-horus-fabric-wing-v1.json" ]]; then
    echo "ERROR: expanded PKG payload is missing the Ra Stack Lab contract." >&2
    exit 1
fi
# Inspect the exact archive payload with the canonical Go verifier. The
# verifier is invoked from the source-built CLI, never from the candidate
# payload, and opens the expanded app descriptor-relatively without executing
# an entry inside it.
"${PROJECT_ROOT}/bin/sirsi" package-inventory \
    --app "$EXPANDED_ROOT/Payload/Applications/Pantheon.app" \
    --version "$VERSION" \
    --build "$VERSION" \
    --info-plist "$EXPANDED_ROOT/Payload/Applications/Pantheon.app/Contents/Info.plist" \
    --pkg-info "${PROJECT_ROOT}/cmd/sirsi-menubar/bundle/PkgInfo" \
    --launch-agent "${PROJECT_ROOT}/cmd/sirsi-menubar/bundle/ai.sirsi.pantheon.plist" \
    --brand-logo "${PROJECT_ROOT}/docs/assets/sirsi-logo-white.png" \
    --require-code-signature \
    "${APOLLO_INVENTORY_ARGS[@]}" \
    "${FROZEN_APOLLO_ARGS[@]}"

# pkgutil intentionally exits nonzero for an unsigned package. That is useful
# local-development evidence. In commercial release mode signature,
# notarization, and stapling are all mandatory and any failure is fatal.
if [[ "$MODE" == "release" ]]; then
    if [[ "$REMOTE_SIGNING" == true ]]; then
        "${PANTHEON_SIGN_CLIENT}" "${PKG_PATH}" pkg
        SIGNED_PKG="$(dirname "${PKG_PATH}")/signed-$(basename "${PKG_PATH}")"
        [[ -f "$SIGNED_PKG" ]] || { echo "ERROR: signing service returned no signed PKG" >&2; exit 1; }
        rm -f "${PKG_PATH}"
        mv "${SIGNED_PKG}" "${PKG_PATH}"
    else
        /usr/sbin/pkgutil --check-signature "$PKG_PATH"
        "${PROJECT_ROOT}/scripts/notarize-release-artifact.sh" "$PKG_PATH"
        xcrun stapler staple "$PKG_PATH"
        xcrun stapler validate "$PKG_PATH"
    fi
else
    set +e
    SIGNATURE_REPORT="$(/usr/sbin/pkgutil --check-signature "$PKG_PATH" 2>&1)"
    SIGNATURE_STATUS=$?
    set -e
    printf '%s\n' "$SIGNATURE_REPORT"
    if [[ "$SIGNATURE_REPORT" != *"Status: no signature"* ]]; then
        echo "ERROR: unsigned PKG did not report the expected unsigned state (pkgutil=$SIGNATURE_STATUS)." >&2
        exit 1
    fi
    echo "Development PKG is unsigned and must not be distributed as a commercial installer." >&2
fi
if [[ "$MODE" == "release" ]]; then
    FINAL_EXPANDED_ROOT="$PAYLOAD_ROOT/final-signed-payload"
    /usr/sbin/pkgutil --expand-full "$PKG_PATH" "$FINAL_EXPANDED_ROOT"
    /usr/bin/xcrun stapler validate "$FINAL_EXPANDED_ROOT/Payload/Applications/Pantheon.app"
    FINAL_APP="$FINAL_EXPANDED_ROOT/Payload/Applications/Pantheon.app"
    FINAL_SYSTEM_CLI="$FINAL_EXPANDED_ROOT/Payload/usr/local/libexec/sirsi-pantheon/sirsi"
    python3 -B "${PROJECT_ROOT}/scripts/verify-macos-executables.py" "$ARCH" "$FINAL_APP/Contents/MacOS/sirsi" "$FINAL_APP/Contents/MacOS/sirsi-menubar" "$FINAL_SYSTEM_CLI"
    /usr/bin/cmp -s "$FINAL_APP/Contents/MacOS/sirsi" "$APP_PATH/Contents/MacOS/sirsi" || { echo "ERROR: signed PKG app CLI differs from signed input" >&2; exit 1; }
    /usr/bin/cmp -s "$FINAL_APP/Contents/MacOS/sirsi-menubar" "$APP_PATH/Contents/MacOS/sirsi-menubar" || { echo "ERROR: signed PKG menubar differs from signed input" >&2; exit 1; }
    /usr/bin/cmp -s "$FINAL_SYSTEM_CLI" "$APP_PATH/Contents/MacOS/sirsi" || { echo "ERROR: signed PKG system CLI differs from signed input" >&2; exit 1; }
fi
echo "${ARTIFACT_LABEL} PKG created: $PKG_PATH"
