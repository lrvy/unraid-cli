#!/bin/bash
# array.new_config acceptance: rebuild the config with the current array preserved.
set -uo pipefail
S=/boot/config/plugins/unraid-cli/local-test/state
C=/boot/config/plugins/unraid-cli/local-test/cert.pem
A=/usr/local/sbin/unraid-agent
CLI=/usr/local/sbin/unraid-cli
export SSL_CERT_FILE=$C
W=$(mktemp -d)
mdstate() { grep -o 'mdState="[^"]*"' /var/local/emhttp/var.ini; }
$A --state-dir "$S" policy set --only-write-domain storage >/dev/null
REC=$($A --state-dir "$S" token issue --actions storage.array.new_config,storage.array.start,storage.array.stop,storage.array.status.get,storage.disk.list.get --out "$W/t")
cli() { $CLI --json --server https://127.0.0.1:9443 --token-file "$W/t" "$@"; }
if [ "$(mdstate)" = 'mdState="STARTED"' ]; then
  cli call storage.array.stop --input '{"target":"host"}' --apply >/dev/null 2>&1
  # new_config requires fsState=Stopped, which lags mdState during the stop.
  for i in $(seq 1 40); do
    [ "$(mdstate)" = 'mdState="STOPPED"' ] && grep -q 'fsState="Stopped"' /var/local/emhttp/var.ini && break
    sleep 2
  done
fi
echo "before: $(mdstate) disk1=$(grep -c 'diskId.0="VMware' /boot/config/disk.cfg) super=$(sha256sum /boot/config/super.dat | cut -c1-12)"
# members must equal every array member the action will preserve: parity/data
# slots plus pools, excluding the dedicated internal-boot slot.
MEMBERS=$(php -r '$d=parse_ini_file("/var/local/emhttp/disks.ini",true,INI_SCANNER_RAW); $o=[]; foreach($d as $r){ $t=$r["type"]??""; $bp=$r["bootPool"]??""; if(empty($r["id"])) continue; if($t==="Parity"||$t==="Data"||($t==="Cache"&&$bp!=="dedicated")) $o[]=$r["id"]; } echo json_encode($o);')
echo "members: $MEMBERS"
echo "== new_config (preserve array) =="
INPUT=$(printf '{"target":"host","preserve_array":true,"preserve_pools":true,"confirm":true,"members":%s}' "$MEMBERS")
out=$(cli call storage.array.new_config --input "$INPUT" --apply 2>&1)
case "$out" in
  *'"status":"succeeded"'*) echo "PASS init applied";;
  *'already NEW_ARRAY'*) echo "PASS already initialised (refused as designed)";;
  *) echo "FAIL new_config: $(printf %s "$out" | head -c 200)";;
esac
sleep 5
echo "after new_config: $(mdstate) super=$(sha256sum /boot/config/super.dat | cut -c1-12) disk1=$(grep -c 'diskId.0="VMware' /boot/config/disk.cfg)"
echo "== start again =="
cli call storage.array.start --input '{"target":"host"}' --apply 2>&1 | jq -c '{status, results:[.results[]?.status]}' 2>/dev/null
for i in $(seq 1 30); do [ "$(mdstate)" = 'mdState="STARTED"' ] && break; sleep 2; done
echo "state: $(mdstate)"; lsblk -o NAME,FSTYPE,MOUNTPOINT | grep md1 || true
$A --state-dir "$S" token revoke "$REC" >/dev/null
$A --state-dir "$S" policy set --global read_only >/dev/null
