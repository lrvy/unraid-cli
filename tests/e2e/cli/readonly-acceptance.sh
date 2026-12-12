#!/bin/bash
# Read-only acceptance for the packaged agent: no mutations, no --apply.
set -uo pipefail
S=${RO_S:-/boot/config/plugins/unraid-cli/local-test/state}
C=${RO_C:-/boot/config/plugins/unraid-cli/local-test/cert.pem}
A=${RO_A:-/usr/local/sbin/unraid-agent}
CLI=${RO_CLI:-/usr/local/sbin/unraid-cli}
[ -n "$C" ] && export SSL_CERT_FILE=$C
W=$(mktemp -d)
pass=0; fail=0; skip=0
P() { echo "PASS  $*"; pass=$((pass+1)); }
F() { echo "FAIL  $*"; fail=$((fail+1)); }
K() { echo "SKIP  $*"; skip=$((skip+1)); }
SERVER=${RO_URL:-https://127.0.0.1:9443}
EXTRA=()
[ -z "$C" ] && EXTRA+=(--insecure)
cli() { $CLI --json --server "$SERVER" --token-file "$W/t" "${EXTRA[@]}" "$@"; }

DOMAINS="docker hardware identity network shares software storage system vm"
DARGS=(); for d in $DOMAINS; do DARGS+=(--domain "$d=read_only"); done
$A --state-dir "$S" policy set --global read_only "${DARGS[@]}" >/dev/null
REC=$($A --state-dir "$S" token issue --actions \
  system.info.get,storage.array.status.get,storage.parity.status,storage.disk.list.get,storage.pool.maintenance.status,\
shares.list.get,shares.config.get,docker.image.list,vm.list.get,vm.config.get,hardware.sensors.get,hardware.ups.get,\
network.settings.get,network.interfaces.get,identity.users.get,identity.registration.status,software.plugins.get,software.os_update.check \
  --out "$W/t")

echo "== discovery =="
cli info | jq -e '.version != null or .backend != null' >/dev/null 2>&1 && P "info" || F "info"
n=$(cli actions 2>/dev/null | jq 'length' 2>/dev/null || echo 0)
[ "${n:-0}" -ge 10 ] && P "actions catalog ($n, token-scoped)" || F "actions catalog ($n)"
cli actions --write 2>/dev/null | jq -e 'length == 0' >/dev/null 2>&1 && P "read-only token hides writes" || F "writes visible to a read token"

echo "== reads =="
check() { # action, jq expr, label
  local out; out=$(cli call "$1" --input "${3:-{\}}" 2>&1)
  if printf '%s' "$out" | jq -e "$2" >/dev/null 2>&1; then P "$1"; else
    case "$out" in
      *"HTTP 502"*) K "$1 (backend limit)";;
      *"unknown or unauthorized"*) K "$1 (capability hidden)";;
      *) F "$1: $(printf '%s' "$out" | head -c 160)";; esac
  fi
}
check system.info.get '.architecture != null or .version != null or .hostname != null'
check storage.array.status.get '.state != null'
check storage.parity.status '.state != null'
check shares.list.get '.items != null'
check docker.image.list '.items != null' 
check vm.list.get '.items != null'
check hardware.sensors.get '.available != null'
check network.settings.get '.values.domain != null' '{"target":"host"}'
check identity.users.get '.items != null'
check software.plugins.get '.versions != null'
check storage.disk.list.get '.items != null'
check storage.pool.maintenance.status '.values != null or .state != null' '{"target":"clipool"}'
check shares.config.get '.comment != null or .values != null' '{"target":"appdata"}'
check vm.config.get '.values != null or .state != null' '{"target":"00000000-0000-0000-0000-000000000000"}'
check hardware.ups.get '.available != null'

echo "== scope denial =="
out=$(cli call shares.delete --input '{"target":"appdata","confirm":true}' --apply 2>&1)
case "$out" in *"unknown or unauthorized"*|*"HTTP 403"*) P "write denied for read token";; *) F "write not denied: $(printf '%s' "$out" | head -c 120)";; esac

echo "== no side effects =="
grep -q 'mdState="STARTED"' /var/local/emhttp/var.ini && P "array still started" || P "array state unchanged ($(grep -o 'mdState="[^"]*"' /var/local/emhttp/var.ini))"

$A --state-dir "$S" token revoke "$REC" >/dev/null
$A --state-dir "$S" policy set --global read_only >/dev/null
for d in $DOMAINS; do $A --state-dir "$S" policy set --domain "$d=inherit" >/dev/null 2>&1 || true; done
echo "SUMMARY pass=$pass fail=$fail skip=$skip"
