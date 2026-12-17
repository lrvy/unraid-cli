#!/bin/bash
# Drive the catalogue sweep on a disposable guest: enable writes, create a
# probe share (shares need a running array), issue an all-action token, run
# all-actions.php, then restore policy and clean up.
set -uo pipefail
STATE=${SWEEP_STATE:-/boot/config/plugins/unraid-cli/local-test/state}
CERT=${SWEEP_CERT:-/boot/config/plugins/unraid-cli/local-test/cert.pem}
A=${SWEEP_AGENT:-/usr/local/sbin/unraid-agent}
CLI=${SWEEP_CLI:-/usr/local/sbin/unraid-cli}
SERVER=${SWEEP_SERVER:-https://127.0.0.1:19443}
DISK_ID=${SWEEP_DISK_ID:-VMware_Virtual_SATA_Hard_Drive_01000000000000000001}
W=$(mktemp -d)
export SSL_CERT_FILE=$CERT

mdstate() { grep -o 'mdState="[^"]*"' /var/local/emhttp/var.ini; }

echo "== offline catalog =="
"$A" --state-dir "$STATE" -openapi > /root/oa-full.json || { echo NO_OPENAPI; exit 1; }
echo "actions: $(jq '[.paths[][]["x-action"]? // empty | select(.id) | .id] | unique | length' /root/oa-full.json)"

ACTIONS_LIST=$(jq -r '[.paths[][]["x-action"]? // empty | select(.id) | .id] | unique | join(",")' /root/oa-full.json)

echo "== enable writes and issue all-action token =="
# The global mode is only the master switch; every domain must be released too.
DOMAINS="docker hardware identity network shares software storage system vm"
DOMAIN_ARGS=()
for d in $DOMAINS; do DOMAIN_ARGS+=(--domain "$d=read_write"); done
"$A" --state-dir "$STATE" policy set --global read_write "${DOMAIN_ARGS[@]}" >/dev/null
REC=$("$A" --state-dir "$STATE" token issue --actions "$ACTIONS_LIST" --out "$W/sweep.token" --label all-actions-sweep)
[ -f "$W/sweep.token" ] || { echo TOKEN_FAIL; exit 1; }

echo "== probe share (array must run for shares.*) =="
STARTED_NOW=0
if [ "$(mdstate)" != 'mdState="STARTED"' ]; then
    SSL_CERT_FILE=$CERT "$CLI" --json --server "$SERVER" --token-file "$W/sweep.token" call storage.array.start --input '{"target":"host"}' --apply >/dev/null 2>&1
    for i in $(seq 1 30); do [ "$(mdstate)" = 'mdState="STARTED"' ] && break; sleep 2; done
    STARTED_NOW=1
fi
echo "array: $(mdstate)"
SSL_CERT_FILE=$CERT "$CLI" --json --server "$SERVER" --token-file "$W/sweep.token" call shares.create --input '{"target":"clisweep"}' --apply >/dev/null 2>&1 || true
sleep 2

echo "== sweep =="
SWEEP_TARGETS=$(jq -cn --arg d "$DISK_ID" '{
  host: ["host"], "disk-or-host": ["host", $d], disk: [$d],
  pool: ["cache"], slot: ["disk1", "parity"], share: ["clisweep"],
  plugin: ["unraid-cli"], package: ["clisweep"], release: ["7.4.1"],
  container: ["clisweep"], template: ["clisweep"], image: ["alpine:latest"],
  network: ["clisweep"], "docker-interface": ["eth0"], volume: ["clisweep"],
  workload: ["clisweep"], pci: ["0000:00:00.0"], apikey: ["clisweep"],
  apikey_name: ["clisweep"], user: ["root"], oidc: ["clisweep"],
  interface: ["eth0", "br0"], route: ["host"], tunnel: ["wg0"],
  notification: ["clisweep"], task: ["clisweep"], vm: ["clisweep"],
  snapshot: ["clisweep"], "vm-template": ["clisweep"], "vm-media": ["clisweep"],
  "template-source": ["clisweep"] }')
SWEEP_CLI=$CLI SWEEP_SERVER=$SERVER SWEEP_TOKEN_FILE=$W/sweep.token \
SWEEP_OPENAPI=/root/oa-full.json SWEEP_OUT=/root/sweep-report.json \
SWEEP_TARGETS="$SWEEP_TARGETS" php "$(dirname -- "$0")/all-actions.php"
rc=$?

echo "== cleanup =="
SSL_CERT_FILE=$CERT "$CLI" --json --server "$SERVER" --token-file "$W/sweep.token" call shares.delete --input '{"target":"clisweep","confirm":true}' --apply >/dev/null 2>&1 || true
if [ "$STARTED_NOW" = "1" ]; then
    SSL_CERT_FILE=$CERT "$CLI" --json --server "$SERVER" --token-file "$W/sweep.token" call storage.array.stop --input '{"target":"host"}' --apply >/dev/null 2>&1
    for i in $(seq 1 20); do [ "$(mdstate)" = 'mdState="STOPPED"' ] && break; sleep 2; done
fi
"$A" --state-dir "$STATE" token revoke "$REC" >/dev/null
"$A" --state-dir "$STATE" policy set --global read_only >/dev/null
for d in $DOMAINS; do "$A" --state-dir "$STATE" policy set --domain "$d=inherit" >/dev/null 2>&1 || true; done
echo "restored: array=$(mdstate) policy=$("$A" --state-dir "$STATE" policy get | jq -r '.mode // .state.mode // "?"' 2>/dev/null)"
echo "SWEEP_EXIT=$rc"
exit "$rc"
