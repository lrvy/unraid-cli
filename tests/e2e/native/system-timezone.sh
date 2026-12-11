#!/bin/bash
# Exercise the installed DateTime settings through a scoped loopback Agent.
# Run in an exclusive emcmd window on the development guest with NTP enabled.
set -Eeuo pipefail
umask 077
: "${UNRAID_NATIVE_CLI:?}" "${UNRAID_NATIVE_TOKEN_FILE:?}" "${SSL_CERT_FILE:?}"
[[ ${UNRAID_NATIVE_SYSTEM_E2E:-} == 1 && $EUID == 0 && ${UNRAID_NATIVE_URL:-} == https://127.0.0.1:19445 ]]
[[ $(cat /etc/unraid-version) == 'version="7.4.1"' && $(findmnt -no SOURCE -T /boot) == flash/boot ]]
[[ $(lsblk -ndo SERIAL /dev/nvme0n1 | xargs) == DEVBOOT1 && $(lsblk -ndo SERIAL /dev/sda | xargs) == DEVDATA1 ]]
cfg=/boot/config/ident.cfg
live=/var/local/emhttp/var.ini
grep -Fxq 'fsState="Stopped"' "$live"
grep -Fxq 'mdState="STOPPED"' "$live"
[[ -f $cfg && ! -L $cfg && -L /etc/localtime ]]
work=$(mktemp -d /var/tmp/unraid-timezone.XXXXXXXX)
trap 'rm -rf -- "$work"' EXIT
cd "$work"
action=system.time.settings.update
cli=("$UNRAID_NATIVE_CLI" --json --server "$UNRAID_NATIVE_URL" --token-file "$UNRAID_NATIVE_TOKEN_FILE")
native_key() { php -r '$v=parse_ini_file($argv[1],false,INI_SCANNER_RAW); if(!is_string($v[$argv[2]]??null))exit(1);echo $v[$argv[2]];' -- "$1" "$2"; }
origin=$(native_key "$live" timeZone)
wanted=Asia/Tokyo
[[ $origin == "$wanted" ]] && wanted=America/Los_Angeles
[[ $origin =~ ^[[:alnum:]_+-]+(/[[:alnum:]_+-]+)*$ && -f /usr/share/zoneinfo/$origin ]]
[[ $(native_key "$cfg" timeZone) == "$origin" && $(native_key "$live" USE_NTP) == yes ]]
[[ $(readlink /etc/localtime) == /usr/share/zoneinfo/"$origin" ]]
[[ $(native_key "$cfg" USE_NTP) == yes ]] && pgrep -x ntpd >/dev/null
cp -p -- "$cfg" original.cfg
boot=$(</proc/sys/kernel/random/boot_id)
meta=$(stat -c '%a:%u:%g' "$cfg")
peer_hash() { awk -F= '$1 ~ /^(USE_NTP|NTP_SERVER[1-4])$/' "$live" | LC_ALL=C sort | sha256sum | cut -d' ' -f1; }
peers=$(peer_hash)
tick() { php -r 'printf("%.0f",microtime(true)*1000-hrtime(true)/1e6);'; }
start=$(tick)
verify() {
    local zone=$1 delta
    [[ $(</proc/sys/kernel/random/boot_id) == "$boot" && $(native_key "$cfg" timeZone) == "$zone" && $(native_key "$live" timeZone) == "$zone" ]] || return 1
    [[ $(readlink /etc/localtime) == "/usr/share/zoneinfo/$zone" && $(env -u TZ date -d @1704067200 +%z) == "$(TZ="$zone" date -d @1704067200 +%z)" ]] || return 1
    [[ $(peer_hash) == "$peers" && $(stat -c '%a:%u:%g' "$cfg") == "$meta" ]] && pgrep -x ntpd >/dev/null || return 1
    delta=$(( $(tick) - start ))
    ((delta >= -3000 && delta <= 3000))
}
apply() {
    local zone=$1 rec=$2 id
    id=$(</proc/sys/kernel/random/uuid)
    "${cli[@]}" call "$action" --input "$(jq -cn --arg z "$zone" '{timeZone:$z}')" --request-id "$id" --apply >"$rec" || return 1
    jq -e --arg act "$action" --arg id "$id" '.action==$act and .request_id==$id and .targets==["host"] and .status=="succeeded" and (.results|length)==1 and .results[0].status=="succeeded" and (.results[0].evidence.ref|length)>0' "$rec" >/dev/null || return 1
    "${cli[@]}" run lookup "$id" >lookup.json && cmp -s "$rec" lookup.json
}
dirty=0
cleanup() {
    local status=$?
    trap - EXIT HUP INT TERM ERR
    if ((dirty)); then
        if [[ $(</proc/sys/kernel/random/boot_id) == "$boot" ]] && apply "$origin" recovery.json && verify "$origin" && cmp -s "$cfg" original.cfg; then
            dirty=0
        fi
        status=1
    fi
    if ((dirty)); then echo "Timezone recovery baseline retained at $work" >&2
    else cd /; rm -rf -- "$work"; fi
    exit "$status"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM
verify "$origin"
dirty=1
apply "$wanted" changed.json
verify "$wanted"
echo "PASS saved and running time zone changed from $origin to $wanted with native NTP active"
apply "$origin" restored.json
verify "$origin"
cmp -s original.cfg "$cfg"
id=$(jq -er .request_id changed.json)
"${cli[@]}" call "$action" --input "$(jq -cn --arg z "$wanted" '{timeZone:$z}')" --request-id "$id" --apply >replayed.json
cmp -s changed.json replayed.json
verify "$origin"
cmp -s original.cfg "$cfg"
dirty=0
printf 'PASS original civil offset, zoneinfo link, configuration bytes, NTP peers and service restored; replay preserved original zone. Config SHA-256 '
sha256sum original.cfg | cut -d' ' -f1
