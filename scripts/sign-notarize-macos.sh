#!/usr/bin/env sh
# Sign a compiled macOS Mach-O binary with Hardened Runtime + Widevine
# library-validation entitlement, then submit it to Apple's notary service.
#
# Invoked by GoReleaser's vibez-darwin post-build hook. When MACOS_SIGN_IDENTITY
# is unset (e.g. local snapshot builds), exits 0 unless MACOS_SIGN_REQUIRED=1.
#
# Standalone Mach-O CLI binaries shipped in .tar.gz cannot be stapled with
# `xcrun stapler`; macOS Gatekeeper verifies their notarized CDHash online.
set -eu

if [ "$#" -ne 1 ] || [ -z "$1" ]; then
    echo "usage: $0 <path-to-darwin-binary>" >&2
    exit 2
fi

BIN="$1"
if [ ! -f "$BIN" ]; then
    echo "sign-notarize-macos: binary not found: $BIN" >&2
    exit 1
fi

if [ -z "${MACOS_SIGN_IDENTITY:-}" ]; then
    if [ "${MACOS_SIGN_REQUIRED:-0}" = "1" ]; then
        echo "sign-notarize-macos: MACOS_SIGN_IDENTITY is required but not set" >&2
        exit 1
    fi
    echo "sign-notarize-macos: MACOS_SIGN_IDENTITY not set; skipping signing/notarization for $BIN"
    exit 0
fi

SCRIPT_DIR="$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)"
ENTITLEMENTS="${MACOS_ENTITLEMENTS:-$SCRIPT_DIR/macos-entitlements.plist}"
if [ ! -f "$ENTITLEMENTS" ]; then
    echo "sign-notarize-macos: entitlements file not found: $ENTITLEMENTS" >&2
    exit 1
fi

for cmd in codesign xcrun ditto; do
    if ! command -v "$cmd" >/dev/null 2>&1; then
        echo "sign-notarize-macos: required tool not found in PATH: $cmd" >&2
        exit 1
    fi
done

if [ -z "${APPLE_NOTARY_KEY_PATH:-}" ] || [ ! -f "${APPLE_NOTARY_KEY_PATH:-}" ]; then
    echo "sign-notarize-macos: APPLE_NOTARY_KEY_PATH is missing or unreadable" >&2
    exit 1
fi
if [ -z "${APPLE_NOTARY_KEY_ID:-}" ]; then
    echo "sign-notarize-macos: APPLE_NOTARY_KEY_ID is not set" >&2
    exit 1
fi
if [ -z "${APPLE_NOTARY_ISSUER_ID:-}" ]; then
    echo "sign-notarize-macos: APPLE_NOTARY_ISSUER_ID is not set" >&2
    exit 1
fi

echo "sign-notarize-macos: signing $BIN"
if [ -n "${MACOS_KEYCHAIN:-}" ]; then
    codesign --force --timestamp --options runtime \
        --entitlements "$ENTITLEMENTS" \
        --keychain "$MACOS_KEYCHAIN" \
        --sign "$MACOS_SIGN_IDENTITY" \
        "$BIN"
else
    codesign --force --timestamp --options runtime \
        --entitlements "$ENTITLEMENTS" \
        --sign "$MACOS_SIGN_IDENTITY" \
        "$BIN"
fi

codesign --verify --strict --verbose=2 "$BIN"

TMP_DIR="$(mktemp -d "${TMPDIR:-/tmp}/vibez-notary.XXXXXX")"
cleanup() {
    rm -rf "$TMP_DIR"
}
trap cleanup EXIT INT TERM

TMP_ZIP="$TMP_DIR/vibez.zip"
TMP_RESULT="$TMP_DIR/notary-result.json"

ditto -c -k --keepParent "$BIN" "$TMP_ZIP"

echo "sign-notarize-macos: submitting $BIN for Apple notarization"
set +e
xcrun notarytool submit "$TMP_ZIP" \
    --key "$APPLE_NOTARY_KEY_PATH" \
    --key-id "$APPLE_NOTARY_KEY_ID" \
    --issuer "$APPLE_NOTARY_ISSUER_ID" \
    --wait \
    --timeout 15m \
    --output-format json >"$TMP_RESULT"
SUBMIT_RC=$?
set -e

STATUS=""
SUBMISSION_ID=""
if [ -s "$TMP_RESULT" ]; then
    if command -v python3 >/dev/null 2>&1; then
        STATUS="$(python3 -c 'import json,sys; d=json.load(open(sys.argv[1])); print(d.get("status",""))' "$TMP_RESULT" 2>/dev/null || true)"
        SUBMISSION_ID="$(python3 -c 'import json,sys; d=json.load(open(sys.argv[1])); print(d.get("id",""))' "$TMP_RESULT" 2>/dev/null || true)"
    elif command -v jq >/dev/null 2>&1; then
        STATUS="$(jq -r '.status // ""' "$TMP_RESULT" 2>/dev/null || true)"
        SUBMISSION_ID="$(jq -r '.id // ""' "$TMP_RESULT" 2>/dev/null || true)"
    fi
fi

if [ "$SUBMIT_RC" -ne 0 ] || [ "$STATUS" != "Accepted" ]; then
    echo "sign-notarize-macos: notarization failed for $BIN (rc=$SUBMIT_RC status=${STATUS:-unknown} id=${SUBMISSION_ID:-unknown})" >&2
    if [ -s "$TMP_RESULT" ]; then
        cat "$TMP_RESULT" >&2
    fi
    if [ -n "$SUBMISSION_ID" ]; then
        echo "sign-notarize-macos: fetching notarytool log for $SUBMISSION_ID" >&2
        xcrun notarytool log "$SUBMISSION_ID" \
            --key "$APPLE_NOTARY_KEY_PATH" \
            --key-id "$APPLE_NOTARY_KEY_ID" \
            --issuer "$APPLE_NOTARY_ISSUER_ID" >&2 || true
    fi
    exit 1
fi

echo "sign-notarize-macos: OK — $BIN signed and notarized (submission $SUBMISSION_ID)"
