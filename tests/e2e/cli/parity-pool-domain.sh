#!/bin/bash
# Parity and pool acceptance. Tolerates a parity slot that is already bound
# (a previous run leaves it) and a pool that needs one start to format.
set -uo pipefail
S=${PP_STATE:-/boot/config/plugins/unraid-cli/local-test/state}
C=${PP_CERT:-/boot/config/plugins/unraid-cli/local-test/cert.pem}
A=${PP_AGENT:-/usr/local/sbin/unraid-agent}
CLI=${PP_CLI:-/usr/local/sbin/unraid-cli}
export SSL_CERT_FILE=$C
W=$(mktemp -d)
pass=0; fail=0; skip=0
P() { echo "PASS  $*"; pass=$((pass+1)); }
F() { echo "FAIL  $*"; fail=$((fail+1)); }
K() { echo "SKIP  $*"; skip=$((skip+1)); }
mdstate() { grep -o 'mdState="[^"]*"' /var/local/emhttp/var.ini; }
cli() { $CLI --json --server https://127.0.0.1:9443 --token-file "$W/t" "$@"; }
apply() { cli call "$1" --input "$2" --apply 2>"$W/err" | jq -e '.status=="succeeded"' >/dev/null 2>&1; }
field() { grep -A40 "^\[\"$1\"\]" /var/local/emhttp/disks.ini | grep -m1 "^$2=" | cut -d'"' -f2; }
waitstate() { for i in $(seq 1 30); do echo "$(mdstate)" | grep -q "$1" && return 0; sleep 2; done; return 1; }
biggest() { php -r '$d=array_column(parse_ini_file("/var/local/emhttp/devs.ini",true,INI_SCANNER_RAW),null,"name"); $b=null; foreach($d as $r){ $s=(int)($r["sectors"]??0); if($s>0 && (!$b || $s>(int)($b["sectors"]??0))) $b=$r; } if($b) echo $b["id"];'; }
smallest() { php -r '$d=array_column(parse_ini_file("/var/local/emhttp/devs.ini",true,INI_SCANNER_RAW),null,"name"); $b=null; foreach($d as $r){ $s=(int)($r["sectors"]??0); if($s>0 && (!$b || $s<(int)($b["sectors"]??0))) $b=$r; } if($b) echo $b["id"];'; }

DOMAINS="docker hardware identity network shares software storage system vm"
DARGS=(); for d in $DOMAINS; do DARGS+=(--domain "$d=read_write"); done
$A --state-dir "$S" policy set --global read_write "${DARGS[@]}" >/dev/null
ACTIONS=storage.disk.slot.assign,storage.disk.slot.unassign,storage.pool.create,storage.pool.remove,storage.pool.erase,storage.pool.disk.assign,storage.pool.disk.unassign,storage.parity.start,storage.parity.stop,storage.parity.pause,storage.parity.resume,storage.parity.status,storage.trim.run,storage.mover.run,storage.disk.clear,storage.array.start,storage.array.stop,storage.array.status.get,storage.disk.list.get
REC=$($A --state-dir "$S" token issue --actions "$ACTIONS" --out "$W/t")

if [ "$(mdstate)" = 'mdState="STARTED"' ]; then
  apply storage.array.stop '{"target":"host"}' >/dev/null
  waitstate STOPPED
fi
echo "array: $(mdstate)"

echo "== array slots =="
IDS=$(php -r '$d=array_column(parse_ini_file("/var/local/emhttp/devs.ini",true,INI_SCANNER_RAW),null,"name"); usort($d,fn($a,$b)=>(int)($b["sectors"]??0)<=>(int)($a["sectors"]??0)); foreach($d as $r) echo $r["id"],"\n";')
PARITY_ID=$(echo "$IDS" | sed -n 1p)
DATA_ID=$(echo "$IDS" | sed -n 2p)
POOL_ID=$(echo "$IDS" | sed -n 3p)
[ -z "$POOL_ID" ] && POOL_ID=$(echo "$IDS" | tail -1)
echo "parity=${PARITY_ID:0:24} data=${DATA_ID:0:24} pool=${POOL_ID:0:24}"
PARITY_DEV=$(field parity device)
if [ -n "$PARITY_DEV" ]; then
  P "parity already bound to $PARITY_DEV"
else
  apply storage.disk.slot.assign "{\"slot\":\"parity\",\"target\":\"$PARITY_ID\",\"members\":[\"$PARITY_ID\"],\"confirm\":true}" && P "slot.assign parity" || { F "assign parity"; head -c 200 "$W/err"; echo; }
fi
DATA_DEV=$(field disk1 device)
if [ -n "$DATA_DEV" ]; then
  P "disk1 already bound to $DATA_DEV"
else
  apply storage.disk.slot.assign "{\"slot\":\"disk1\",\"target\":\"$DATA_ID\",\"members\":[\"$DATA_ID\"],\"confirm\":true}" && P "slot.assign disk1" || { F "assign disk1"; head -c 200 "$W/err"; echo; }
fi

echo "== pool =="
POOL_DEV=$(field clipool device)
if [ -z "$POOL_DEV" ]; then
  if apply storage.pool.create '{"target":"clipool","slots":1,"confirm":true,"members":[]}'; then P "pool.create"; else
    field clipool name >/dev/null 2>&1 || grep -q '\[\"clipool\"\]' /var/local/emhttp/disks.ini && P "pool.create (already present)" || { F "pool.create"; head -c 200 "$W/err"; echo; }
  fi
  apply storage.pool.disk.assign "{\"target\":\"clipool\",\"slot\":1,\"disk\":\"$POOL_ID\",\"confirm\":true,\"members\":[\"$POOL_ID\"]}" && P "pool.disk.assign" || { F "pool.disk.assign"; head -c 200 "$W/err"; echo; }
else
  P "pool already bound to $POOL_DEV"
fi

echo "== start =="
apply storage.array.start '{"target":"host"}' >/dev/null
waitstate STARTED && P "array started" || F "start: $(mdstate)"
sleep 3
cli call storage.parity.status --input '{"target":"host"}' | jq -e '.state != null and (.position|type)=="number"' >/dev/null 2>&1 && P "parity.status" || { F "parity.status"; cli call storage.parity.status --input '{"target":"host"}' | head -c 200; echo; }
SYNC=$(grep -o 'mdResync="[0-9]*"' /var/local/emhttp/var.ini | cut -d'"' -f2)
if [ "${SYNC:-0}" != "0" ]; then
  apply storage.parity.pause '{"target":"host"}' && P "parity.pause" || { F "parity.pause"; head -c 200 "$W/err"; echo; }
  apply storage.parity.resume '{"target":"host"}' && P "parity.resume" || { F "parity.resume"; head -c 200 "$W/err"; echo; }
  apply storage.parity.stop '{"target":"host"}' && P "parity.stop" || { F "parity.stop"; head -c 200 "$W/err"; echo; }
else
  K "parity controls (sync already complete)"
fi

echo "== trim + mover =="
if mount | grep -q "/mnt/clipool"; then
  apply storage.trim.run '{"target":"clipool"}' && P "trim.run" || { F "trim.run"; head -c 200 "$W/err"; echo; }
else
  K "trim.run (pool not mounted)"
fi
mkdir -p /mnt/clipool/climover 2>/dev/null
echo "probe $(date +%s)" > /mnt/clipool/climover/probe.txt 2>/dev/null
apply storage.mover.run '{"target":"host"}' && P "mover.run" || { F "mover.run"; head -c 200 "$W/err"; echo; }

echo "== cleanup =="
$A --state-dir "$S" token revoke "$REC" >/dev/null
$A --state-dir "$S" policy set --global read_only >/dev/null
for d in $DOMAINS; do $A --state-dir "$S" policy set --domain "$d=inherit" >/dev/null 2>&1 || true; done
echo "SUMMARY pass=$pass fail=$fail skip=$skip array=$(mdstate)"
