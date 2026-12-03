#!/usr/bin/env sh
# Verify a compiled linux/amd64 ELF binary does not require a microarchitecture
# level above baseline x86-64 (i.e. no x86-64-v2/v3/v4 in .note.gnu.property).
#
# GitHub's ubuntu-26.04 runners enable Ubuntu's amd64v3 APT variant, whose
# system CRT/libgcc objects inject GNU_PROPERTY_X86_ISA_1_NEEDED=x86-64-v3 into
# CGO binaries and prevent vibez from launching on pre-Haswell x86_64 CPUs
# ("CPU ISA level is lower than required").
set -eu

if [ "$#" -ne 1 ] || [ -z "$1" ]; then
    echo "usage: $0 <path-to-linux-amd64-binary>" >&2
    exit 2
fi

BIN="$1"
if [ ! -f "$BIN" ]; then
    echo "check-linux-isa: binary not found: $BIN" >&2
    exit 1
fi

if ! command -v readelf >/dev/null 2>&1; then
    echo "check-linux-isa: readelf not found in PATH" >&2
    exit 1
fi

NOTES="$(readelf -n "$BIN")"
ISA_LINES="$(printf '%s\n' "$NOTES" | grep -E 'x86 ISA needed:' || true)"

if printf '%s\n' "$ISA_LINES" | grep -Eq 'x86-64-v[2-9]'; then
    echo "check-linux-isa: FAIL — $BIN requires an x86-64 ISA level above baseline:" >&2
    printf '%s\n' "$ISA_LINES" >&2
    echo "Ensure the build runs on an x86-64 baseline toolchain (e.g. ubuntu-24.04, not amd64v3)." >&2
    exit 1
fi

if [ -n "$ISA_LINES" ]; then
    echo "check-linux-isa: OK — $BIN ($ISA_LINES)"
else
    echo "check-linux-isa: OK — $BIN (no elevated x86 ISA property)"
fi
