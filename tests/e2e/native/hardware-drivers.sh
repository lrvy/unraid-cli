#!/bin/bash
# Run on the installed disposable VM with the matching Linux CLI and agent.
set -eEuo pipefail
umask 077
trap 'printf "hardware-drivers assertion at line %d\n" "$LINENO" >&2' ERR
[[ ${UNRAID_DRIVER_E2E:-} == 1 && $EUID == 0 && $(cat /etc/unraid-version) == 'version="7.4.1"' ]]
[[ $(lsblk -dnro SERIAL /dev/nvme0n1) == DEVBOOT1 && $(lsblk -dnro SERIAL /dev/sda) == DEVDATA1 ]]
builder=/usr/local/emhttp/plugins/dynamix/include/SysDriversInit.php
[[ -x $builder && $(head -1 "$builder") == '#!/usr/bin/php' ]]
if [[ ${1:-} != inside ]]; then
    scratch=$(mktemp -d /run/unraid-driver-e2e.XXXXXXXX)
    export scratch
    trap 'rm -rf -- "$scratch"' EXIT
    cp -- "${TEST_AGENT:?set the matching native Agent}" "$scratch/agent"
    cp -- "${TEST_CLI:?set the matching Linux CLI}" "$scratch/cli"
    cp -- "$0" "$scratch/test"
    chmod 700 "$scratch"/{agent,cli}
    fingerprint() {
        for name in sysdrivers.json modulestoplg.json sysdrivers.init sysdrvbuild.running; do
            if [[ -e /tmp/$name ]]; then sha256sum "/tmp/$name"; else echo "$name absent"; fi
        done
    }
    fingerprint >"$scratch/before"
    export origin_mnt=$(readlink /proc/self/ns/mnt) origin_net=$(readlink /proc/self/ns/net)
    rc=0
    timeout -k 5 360 unshare --mount --net --propagation private /bin/bash "$scratch/test" inside || rc=$?
    fingerprint | cmp - "$scratch/before"
    echo 'PASS outer 7.4.1 driver cache, plugin map and lock unchanged'
    exit "$rc"
fi
[[ $(readlink /proc/self/ns/mnt) != "$origin_mnt" && $(readlink /proc/self/ns/net) != "$origin_net" ]]
ip link set lo up
mount -t tmpfs -o mode=1777 tmpfs /tmp
mount -t tmpfs -o mode=1777 tmpfs /var/tmp
mount --bind /boot /boot
mount -o remount,bind,ro /boot
if [[ -S /dev/log ]]; then : > /tmp/private-log; mount --bind /tmp/private-log /dev/log; fi
mkdir -m 700 /tmp/driver-test
cp -p "$scratch"/{agent,cli} /tmp/driver-test/
scratch=/tmp/driver-test
cd "$scratch"
admin() { ./agent --state-dir "$scratch/state" "$@"; }
action=hardware.drivers.rebuild
admin policy set --only-write-domain hardware >/dev/null
admin token issue --out operator --actions "$action" --targets host >/dev/null
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj /CN=private-drivers -addext 'subjectAltName=IP:127.0.0.1' -keyout key -out cert >/dev/null 2>&1
./agent --state-dir "$scratch/state" --adapters native --listen 127.0.0.1:19457 --tls-cert cert --tls-key key >agent.log 2>&1 &
pid=$!
trap 'kill "$pid" 2>/dev/null || true; wait "$pid" 2>/dev/null || true' EXIT
for i in {1..80}; do
    if ss -Hlnpt 'sport = :19457' | grep -qF "pid=$pid,"; then break; fi
    kill -0 "$pid"; sleep .1
done
ss -Hlnpt 'sport = :19457' | grep -qF "pid=$pid,"
cli() { SSL_CERT_FILE="$scratch/cert" ./cli --server https://127.0.0.1:19457 --token-file operator --json "$@"; }
test ! -e /tmp/sysdrivers.json
cli plan "$action" >plan
plan=$(jq -er --arg a "$action" 'select(.action==$a and .targets==["host"])|.id' plan)
cli call "$action" --apply --plan "$plan" >receipt 2>request
[[ ! -e /tmp/sysdrvbuild.running && $(cat /tmp/sysdrivers.init) == 1 ]]
jq -e 'type=="object" or type=="array"' /tmp/modulestoplg.json >/dev/null
digest=$(sha256sum /tmp/sysdrivers.json | cut -d' ' -f1)
count=$(jq -er 'to_entries | map(select(.key!="")) | select(length>0 and all(.[]; .key==.value.modname and (.value.state | type=="string" and length>0))) | length' /tmp/sysdrivers.json)
jq -e --arg key "$(cat request)" --arg d "$digest" --argjson n "$count" '
   .status=="succeeded" and .request_id==$key and .targets==["host"] and
   .results[0].status=="succeeded" and .results[0].evidence=={module_count:$n,index_digest:$d}' receipt >/dev/null
cli run lookup "$(cat request)" | jq -e --slurpfile rec receipt '.==$rec[0]' >/dev/null
jq -r 'keys[]|select(length>0)' /tmp/sysdrivers.json | sort -u >observed
kernel=$(uname -r)
{ awk '{sub(/^.*\//,"");sub(/\.ko([.][a-z0-9]+)?$/,"");gsub(/-/,"_");print}' "/lib/modules/$kernel/modules.order" "/lib/modules/$kernel/modules.builtin"
  awk '{print $1}' /proc/modules
} | sort -u >kernel-names
# All reported driver names must exist in the independent kernel inventory.
[[ -z $(comm -23 observed kernel-names) && $(modinfo -F name igb) == igb ]]
jq -e '.igb.modname=="igb"' /tmp/sysdrivers.json >/dev/null
printf 'PASS stock 7.4.1 driver index rebuilt in private tmpfs, %d native module records, SHA-256 receipt and lookup matched\n' "$count"
