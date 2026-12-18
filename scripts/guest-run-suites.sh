#!/bin/bash
# Run all four installed-plugin acceptance suites on the lab guest, in order,
# with the env the 2026-12-18 lab VM actually needs. Bash only (no python3).
#
# Prerequisites (see docs/TESTING.md):
#   - suites copied to /tmp: service-events.sh scoped-openapi.sh
#     package-lifecycle.sh guest-auth.sh
#   - package staging dirs copied to the guest:
#       TEST_OLD_PACKAGE_DIR (v0.0.0 fixture)  TEST_PACKAGE_DIR (candidate)
#   - TEST_BOOT_SERIAL exported (preflight checks it)
# Optional vars: TEST_CLI TEST_AGENT TEST_STATE_DIR TEST_ENDPOINT
#                SSL_CERT_FILE TEST_OPENAPI_OUT EXPECTED_VERSION TEST_MANIFEST
#
# Exit status: 0 when every suite passed; 1 when any failed; 2 when the
# preflight refused (env not ready — nothing was run).
set -uo pipefail

HERE=$(cd "$(dirname "$0")" && pwd)
SUITE_DIR=${TEST_SUITE_DIR:-/tmp}
PREFLIGHT=${TEST_PREFLIGHT:-$HERE/guest-preflight.sh}
# suites default to the repo checkout when run in place, else /tmp (copied to the guest)
if [[ ! -f $SUITE_DIR/service-events.sh && -f $HERE/../tests/e2e/plugin/service-events.sh ]]; then
    SUITE_DIR=$HERE/../tests/e2e/plugin
fi

BOOT_DISK=${TEST_BOOT_DISK:-/dev/sda}
CLI=${TEST_CLI:-/usr/local/sbin/unraid-cli}
STATE_DIR=${TEST_STATE_DIR:-/boot/config/plugins/unraid-cli/state}
ENDPOINT=${TEST_ENDPOINT:-}
CERT=${SSL_CERT_FILE:-/etc/ssl/certs/ca-certificates.crt}
OPENAPI_OUT=${TEST_OPENAPI_OUT:-/tmp/openapi-out}

# 0. preflight: refuse to start a suite on an unprepared guest
if [[ -f $PREFLIGHT ]]; then
    if ! bash "$PREFLIGHT"; then
        echo "preflight refused: nothing was run" >&2
        exit 2
    fi
fi

pass=0 fail=0
declare -a results
run_suite() {
    local name=$1; shift
    echo "===================== $name ====================="
    env "$@" bash "$SUITE_DIR/$name.sh" 2>&1 | tail -6
    local rc=${PIPESTATUS[0]}
    if [[ $rc == 0 ]]; then
        echo "$name: PASS"
        results+=("$name PASS 0")
        pass=$((pass + 1))
    else
        echo "$name: FAIL rc=$rc"
        results+=("$name FAIL $rc")
        fail=$((fail + 1))
    fi
}

mkdir -p "$OPENAPI_OUT"
run_suite service-events TEST_BOOT_DISK="$BOOT_DISK" TEST_BOOT_SERIAL="${TEST_BOOT_SERIAL:-}"
run_suite scoped-openapi  TEST_BOOT_DISK="$BOOT_DISK" TEST_BOOT_SERIAL="${TEST_BOOT_SERIAL:-}" \
                          TEST_CLI="$CLI" TEST_OPENAPI_OUT="$OPENAPI_OUT"
run_suite package-lifecycle TEST_BOOT_DISK="$BOOT_DISK" TEST_BOOT_SERIAL="${TEST_BOOT_SERIAL:-}" \
                          TEST_CLI="$CLI" EXPECTED_VERSION="${EXPECTED_VERSION:-}" \
                          TEST_OLD_PACKAGE_DIR="${TEST_OLD_PACKAGE_DIR:-}" \
                          TEST_PACKAGE_DIR="${TEST_PACKAGE_DIR:-}" \
                          TEST_MANIFEST="${TEST_MANIFEST:-}"
run_suite guest-auth      TEST_BOOT_DISK="$BOOT_DISK" TEST_BOOT_SERIAL="${TEST_BOOT_SERIAL:-}" \
                          TEST_CLI="$CLI" TEST_STATE_DIR="$STATE_DIR" \
                          SSL_CERT_FILE="$CERT" TEST_ENDPOINT="$ENDPOINT" \
                          EXPECTED_VERSION="${EXPECTED_VERSION:-}"

echo "===================== summary ====================="
printf '%s\n' "${results[@]}"
echo "pass=$pass fail=$fail"
[[ $fail == 0 ]]
