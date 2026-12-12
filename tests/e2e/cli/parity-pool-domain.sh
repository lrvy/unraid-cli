#!/bin/bash
# Parity and pool acceptance on the trial guest (two extra 1 GB vmdks).
# Discovers the spare devices, assigns parity, creates a single-slot pool,
# exercises parity control, trim and mover, then returns a clean state.
set -uo pipefail
S=${PP_STATE:-/boot/config/plugins/unraid-cli/local-test/state}
C=${PP_CERT:-/boot/config/plugins/unraid-cli/local-test/cert.pem}
A=${PP_AGENT:-/usr/local/sbin/unraid-agent}
CLI=${PP_CLI:-/usr/local/sbin/unraid-cli}
export SSL_CERT_FILE=$C
W=$(mktemp -d)
pass=0; fail=0
P() { echo "PASS  $*"; pass=$((pass+1)); }
F() { echo "FAIL  $*"; fail=$((fail+1)); }
mdstate() { grep -o 'mdState="[^"]*"' /var/local/emhttp/var.ini; }
cli() { $CLI --json --server https://127.0.0.1:9443 --token-file "$W/t" "$@"; }
apply() { cli call "$1" --input "$2" --apply 2>"$W/err" | jq -e '.status=="succeeded"' >/dev/null 2>&1; }

DOMAINS="docker hardware identity network shares software storage system vm"
DARGS=(); for d in $DOMAINS; do DARGS+=(--domain "$d=read_write"); done
$A --state-dir "$S" policy set --global read_write "${DARGS[@]}" >/dev/null
ACTIONS=storage.disk.slot.assign,storage.pool.create,storage.pool.remove,storage.pool.erase,storage.pool.disk.assign,storage.pool.disk.unassign,storage.parity.start,storage.parity.stop,storage.parity.pause,storage.parity.resume,storage.parity.status,storage.trim.run,storage.mover.run,storage.disk.clear,storage.array.start,storage.array.stop,storage.array.status.get,storage.disk.list.get
REC=$($A --state-dir "$S" token issue --actions "$ACTIONS" --out "$W/t")

if [ "$(mdstate)" = 'mdState="STARTED"' ]; then
  apply storage.array.stop '{"target":"host"}' >/dev/null
  for i in $(seq 1 20); do [ "$(mdstate)" = 'mdState="STOPPED"' ] && break; sleep 2; done
fi
echo "array: $(mdstate)"

echo "== spare disks =="
PARITY_ID=$(php -r '$d=array_column(parse_ini_file("/var/local/emhttp/devs.ini",true,INI_SCANNER_RAW),null,"name"); foreach($d as $r) if(($r["device"]??"")==="sdc") echo $r["id"];')
POOL_ID=$(php -r '$d=array_column(parse_ini_file("/var/local/emhttp/devs.ini",true,INI_SCANNER_RAW),null,"name"); foreach($d as $r) if(($r["device"]??"")==="sdd") echo $r["id"];')
echo "parity(sdc)=$PARITY_ID pool(sdd)=$POOL_ID"
[ -n "$PARITY_ID" ] && P "spare parity disk present" || F "no spare sdc"
[ -n "$POOL_ID" ] && P "spare pool disk present" || F "no spare sdd"

echo "== assign parity =="
apply storage.disk.slot.assign "{\"slot\":\"parity\",\"target\":\"$PARITY_ID\",\"members\":[\"$PARITY_ID\"],\"confirm\":true}" && P "slot.assign parity" || { F "assign parity"; head -c 200 "$W/err"; echo; }

echo "== create pool =="
apply storage.pool.create '{"target":"clipool","slots":1,"confirm":true,"members":[]}' && P "pool.create" || { F "pool.create"; head -c 200 "$W/err"; echo; }
apply storage.pool.disk.assign "{\"target\":\"clipool\",\"slot\":1,\"disk\":\"$POOL_ID\",\"confirm\":true,\"members\":[\"$POOL_ID\"]}" && P "pool.disk.assign" || { F "pool.disk.assign"; head -c 200 "$W/err"; echo; }

echo "== start (parity sync begins) =="
apply storage.array.start '{"target":"host"}' >/dev/null
for i in $(seq 1 30); do [ "$(mdstate)" = 'mdState="STARTED"' ] && break; sleep 2; done
[ "$(mdstate)" = 'mdState="STARTED"' ] && P "array started with parity" || F "start: $(mdstate)"
sleep 3
cli call storage.parity.status --input '{"target":"host"}' | jq -e '.resync_active == true or .state != null' >/dev/null 2>&1 && P "parity.status" || { F "parity.status"; cli call storage.parity.status --input '{"target":"host"}' | head -c 200; echo; }
apply storage.parity.pause '{"target":"host"}' && P "parity.pause" || { F "parity.pause"; head -c 200 "$W/err"; echo; }
apply storage.parity.resume '{"target":"host"}' && P "parity.resume" || { F "parity.resume"; head -c 200 "$W/err"; echo; }
apply storage.parity.stop '{"target":"host"}' && P "parity.stop" || { F "parity.stop"; head -c 200 "$W/err"; echo; }

echo "== trim + mover =="
apply storage.trim.run '{"target":"clipool"}' && P "trim.run" || { F "trim.run"; head -c 200 "$W/err"; echo; }
mkdir -p /mnt/clipool/climover 2>/dev/null; echo "mover probe $(date +%s)" > /mnt/clipool/climover/probe.txt 2>/dev/null || true
apply storage.mover.run '{"target":"host"}' && P "mover.run" || { F "mover.run"; head -c 200 "$W/err"; echo; }

echo "== clear the pool disk (disposable) =="
apply storage.array.stop '{"target":"host"}' >/dev/null
for i in $(seq 1 20); do [ "$(mdstate)" = 'mdState="STOPPED"' ] && break; sleep 2; done
apply storage.pool.disk.unassign "{\"target\":\"clipool\",\"slot\":1,\"disk\":\"$POOL_ID\",\"confirm\":true,\"members\":[\"$POOL_ID\"]}" >/dev/null 2>&1
apply storage.pool.remove '{"target":"clipool","confirm":true,"members":[]}' >/dev/null 2>&1

echo "== cleanup =="
$A --state-dir "$S" token revoke "$REC" >/dev/null
$A --state-dir "$S" policy set --global read_only >/dev/null
for d in $DOMAINS; do $A --state-dir "$S" policy set --domain "$d=inherit" >/dev/null 2>&1 || true; done
echo "SUMMARY pass=$pass fail=$fail array=$(mdstate)"
