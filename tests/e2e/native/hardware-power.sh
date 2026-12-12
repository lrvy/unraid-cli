#!/bin/bash
# Installed Unraid 7.4.1. The stock net driver talks to a synthetic, online-only
# UPS peer inside the guest. The system's power-event hook is never executed.
set -eEuo pipefail
umask 077
stage=identity
trap 'echo "hardware-power failed at $stage (line $LINENO)" >&2' ERR
[[ ${UNRAID_HARDWARE_POWER_E2E:-} == 1 && $(id -u) == 0 ]]
grep -qx 'version="7.4.1"' /etc/unraid-version
[[ $(lsblk -dnro SERIAL /dev/nvme0n1) == DEVBOOT1 && $(lsblk -dnro SERIAL /dev/sda) == DEVDATA1 ]]
if [[ ${1:-} != inside ]]; then
    scratch=$(mktemp -d /tmp/unraid-hardware-power.XXXXXXXX)
    trap 'rm -rf -- "$scratch"' EXIT
    export scratch
    cp "${UNRAID_NATIVE_AGENT:-/usr/local/sbin/unraid-agent}" "$scratch/agent"
    cp "${UNRAID_NATIVE_CLI:-/var/tmp/unraid-cli-build/test-cli}" "$scratch/cli"
    chmod 700 "$scratch/agent" "$scratch/cli"
    export outer_mnt=$(readlink /proc/self/ns/mnt) outer_net=$(readlink /proc/self/ns/net)
    export outer_pid=$(readlink /proc/self/ns/pid)
    fingerprint() {
        local file
        for file in /etc/apcupsd/apcupsd.conf /etc/apcupsd/apccontrol /etc/rc.d/rc.6 /etc/nologin /etc/apcupsd/powerfail \
                    /boot/config/plugins/dynamix.apcupsd/dynamix.apcupsd.cfg /boot/config/plugins/dynamix/dynamix.cfg \
                    /run/apcupsd.pid /var/lock/apcupsd; do
            if [[ -f $file ]]; then sha256sum "$file"; else echo "absent $file"; fi
        done
        pgrep -x apcupsd || :
    }
    fingerprint >"$scratch/before"
    result=0
    timeout -k 5 150 unshare --mount --net --pid --fork --mount-proc --kill-child=KILL --propagation private \
        /bin/bash "$0" inside || result=$?
    fingerprint | cmp -s - "$scratch/before"
    echo 'PASS outer guest UPS daemon, shutdown hook and power configuration preserved'
    exit "$result"
fi
stage=isolation
[[ $$ == 1 && $(readlink /proc/self/ns/mnt) != "$outer_mnt" && $(readlink /proc/self/ns/net) != "$outer_net" && $(readlink /proc/self/ns/pid) != "$outer_pid" ]]
cd "$scratch"
mkdir etc-upper etc-work
mount -t overlay overlay -o "lowerdir=/etc,upperdir=$scratch/etc-upper,workdir=$scratch/etc-work" /etc
mount --bind /boot /boot
mount -o remount,bind,ro /boot
for dir in /boot/config/plugins /var /run /dev; do mount -t tmpfs -o mode=0755 tmpfs "$dir"; done
mkdir -p /var/log /var/lock /var/tmp /var/local/emhttp /run /boot/config/plugins/dynamix
ln -s /run /var/run
for dev in null:3 zero:5 random:8 urandom:9; do mknod -m 0666 "/dev/${dev%:*}" c 1 "${dev#*:}"; done
ln -s /proc/self/fd /dev/fd
mount -t sysfs -o ro,nosuid,nodev,noexec sysfs /sys
ip link set lo up
[[ $(ip -o link show up | awk -F': ' '{print $2}') == lo && -z $(ip -4 route show default) && -z $(ip -6 route show default) ]]
# Isolate every side effect an unsolicited device notification could trigger.
# Report unexpected event types and forbid shutdown, even on a failed test.
printf '#!/bin/sh\nprintf "%%s\\n" "$1" >> "%s/events"\nexit 0\n' "$scratch" > /etc/apcupsd/apccontrol
chmod 755 /etc/apcupsd/apccontrol
unset HTTP_PROXY HTTPS_PROXY ALL_PROXY http_proxy https_proxy all_proxy
export NO_PROXY=127.0.0.1 no_proxy=127.0.0.1
cfg=/boot/config/plugins/dynamix/dynamix.cfg
ups=/boot/config/plugins/dynamix.apcupsd/dynamix.apcupsd.cfg
printf '[powermode]\npowerbutton="shutdown"\n[sibling]\nuntouched="yes"\n' >"$cfg"
cp "$cfg" button-original
cat >peer.php <<'PHP'
<?php
function exact($socket, $count) {
    $data = '';
    while (strlen($data) < $count) {
        $part = fread($socket, $count - strlen($data));
        if ($part === false || $part === '') return null;
        $data .= $part;
    }
    return $data;
}
function frame($socket, $value) {
    $bytes = pack('n', strlen($value)).$value;
    while ($bytes !== '') {
        $count = fwrite($socket, $bytes);
        if (!$count) return false;
        $bytes = substr($bytes, $count);
    }
    return true;
}
$server = stream_socket_server('tcp://127.0.0.1:13551', $errno, $desc);
if (!$server) exit(1);
file_put_contents('peer-ready', "ready\n");
$fields = [
    'APC' => '001,012,0000', 'UPSNAME' => 'acceptance-device',
    'MODEL' => 'Synthetic NIS UPS', 'STATUS' => 'ONLINE', 'STATFLAG' => '0x00000008',
    'BCHARGE' => '97.0 Percent', 'TIMELEFT' => '41.0 Minutes',
    'LOADPCT' => '12.0 Percent', 'LINEV' => '230.0 Volts', 'NUMXFERS' => '0'
];
while ($client = stream_socket_accept($server, -1)) {
    stream_set_timeout($client, 4);
    while (($header = exact($client, 2)) !== null) {
        $size = unpack('nsize', $header)['size'];
        if ($size === 0 || $size > 100) break;
        $request = exact($client, $size);
        if ($request !== 'status') break;
        file_put_contents('peer-queries', "status\n", FILE_APPEND);
        foreach ($fields as $key => $value) frame($client, sprintf("%-9s: %s\n", $key, $value));
        frame($client, '');
    }
    fclose($client);
}
PHP
php -n -d display_errors=1 peer.php >peer.log 2>&1 &
peer=$!
for i in {1..50}; do [[ -f peer-ready ]] && break; sleep .1; done
if [[ ! -f peer-ready ]]; then
    printf 'NIS fixture startup failed. PHP diagnostics: ' >&2
    grep -Eo 'Could not open input file|error while loading shared libraries: [a-zA-Z0-9_.-]+|Call to undefined function [a-zA-Z0-9_]+|Address already in use|Permission denied|No such file or directory|Unable to find the socket transport' peer.log >&2 || :
    exit 1
fi
stage=agent
export SSL_CERT_FILE="$scratch/cert.pem"
openssl req -x509 -newkey rsa:2048 -days 1 -nodes -subj '/CN=hardware-power-fixture' \
    -addext 'subjectAltName=IP:127.0.0.1' -keyout key.pem -out "$SSL_CERT_FILE" >/dev/null 2>&1
actions=hardware.ups.config.update,hardware.ups.get,hardware.power.button.update
admin() { ./agent --state-dir "$scratch/state" "$@"; }
admin policy set --only-write-domain hardware >/dev/null
admin token issue --actions "$actions" --targets host --out "$scratch/operator" >/dev/null
setpriv --bounding-set=-sys_boot ./agent --adapters native --state-dir "$scratch/state" --listen 127.0.0.1:19455 \
    --tls-cert "$SSL_CERT_FILE" --tls-key "$scratch/key.pem" >agent.log 2>&1 &
agent=$!
for i in {1..60}; do ss -Hlnpt sport = :19455 | grep -qF "pid=$agent," && break; sleep .1; done
ss -Hlnpt sport = :19455 | grep '127.0.0.1:19455' | grep -qF "pid=$agent,"
cli() { ./cli --json --server https://127.0.0.1:19455 --token-file "$scratch/operator" "$@"; }
apply() {
    local action=$1 input=$2 request
    cli call "$action" --input "$input" --apply >receipt 2>request || {
        jq -c '{status,results:[.results[]?|{status}]}' receipt; return 1; }
    jq -e --arg action "$action" '.action==$action and .status=="succeeded" and .targets==["host"] and
        .results[0].status=="succeeded" and (.results[0].evidence|type=="object" and length>0)' receipt >/dev/null || {
        jq -c '{status,results:[.results[]?|{status,fields:(.evidence//{}|keys)}]}' receipt >&2
        if [[ $stage == enable ]]; then
            for i in 0 1 2 3; do
                sleep 1
                printf 'APC observation pidfile=%s peer_reads=%s ' "$(test -e /run/apcupsd.pid && echo yes || echo no)" "$(wc -l <peer-queries 2>/dev/null || echo 0)" >&2
                timeout 2 /sbin/apcaccess status 2>/dev/null | grep -E '^(STATUS|MODEL|BCHARGE|TIMELEFT) *:' >&2 || :
            done
        fi
        return 1
    }
    request=$(jq -er .request_id receipt)
    cli run lookup "$request" >lookup
    jq -e --slurpfile source receipt '.id==$source[0].id and .results==$source[0].results' lookup >/dev/null
}
stage=disabled_configuration
apply hardware.ups.config.update '{"target":"host","service":"disable","cable":"ether","type":"net","device":"127.0.0.1:13551","battery_level":"7","minutes":"11","timeout":"60","kill_ups":"no"}'
jq -e ' .results[0].evidence | .service=="disable" and .running==false' receipt >/dev/null
grep -qx 'UPSTYPE="net"' "$ups"
grep -qx 'DEVICE="127.0.0.1:13551"' "$ups"
grep -qx 'UPSTYPE net' /etc/apcupsd/apcupsd.conf
grep -qx 'DEVICE 127.0.0.1:13551' /etc/apcupsd/apcupsd.conf
for field in UPSCABLE:ether BATTERYLEVEL:7 MINUTES:11 TIMEOUT:60; do
    grep -qx "${field%:*}=\"${field#*:}\"" "$ups"
    grep -qx "${field%:*} ${field#*:}" /etc/apcupsd/apcupsd.conf
done
grep -qx 'KILLUPS="no"' "$ups"
[[ ! -f /var/run/apcupsd.pid ]]
cli call hardware.ups.get --input '{"target":"host"}' | jq -e '.available==false' >/dev/null
echo 'PASS disabled service, saved fields and applied APC settings'
stage=button
apply hardware.power.button.update '{"target":"host","behavior":"ignore"}'
jq -e '.results[0].evidence.saved=="ignore"' receipt >/dev/null
grep -qx 'powerbutton="ignore"' "$cfg"
apply hardware.power.button.update '{"target":"host","behavior":"shutdown"}'
cmp -s "$cfg" button-original
echo 'PASS power button configuration changed and restored'
stage=enable
apply hardware.ups.config.update '{"target":"host","service":"enable"}'
daemon=$(cat /run/apcupsd.pid)
[[ $daemon -gt 1 && $(readlink "/proc/$daemon/exe") == /sbin/apcupsd ]]
jq -e '.results[0].evidence | .service=="enable" and .running and (.ups_status|contains("ONLINE"))' receipt >/dev/null
grep -qx 'SERVICE="enable"' "$ups"
stage=readback
/sbin/apcaccess status >native
cli call hardware.ups.get --input '{"target":"host"}' >observed
for key in MODEL STATUS BCHARGE TIMELEFT; do
    native=$(awk -F': ' -v key="$key" '$1 ~ ("^" key " *$") {sub(/[[:space:]]+$/, "", $2); print $2}' native)
    [[ -n $native ]]
    jq -e --arg key "$key" --arg v "$native" '.available and .values[$key]==$v' observed >/dev/null
done
jq -e '.values | .MODEL=="Synthetic NIS UPS" and (.STATUS|contains("ONLINE")) and (.BCHARGE|startswith("97.")) and (.TIMELEFT|startswith("41."))' observed >/dev/null
[[ -s peer-queries ]]
echo 'PASS stock apcupsd net driver queried the loopback test UPS; CLI and apcaccess agree on four live fields'
stage=enabled_replay
apply hardware.ups.config.update '{"target":"host","service":"enable"}'
[[ $(cat /run/apcupsd.pid) == "$daemon" ]]
stage=stop
apply hardware.ups.config.update '{"target":"host","service":"disable"}'
jq -e ' .results[0].evidence | .service=="disable" and .running==false' receipt >/dev/null
[[ ! -f /run/apcupsd.pid && ! -e /proc/$daemon/exe ]]
grep -qx 'SERVICE="disable"' "$ups"
cli call hardware.ups.get --input '{"target":"host"}' | jq -e '.available==false' >/dev/null
if [[ -e events ]] && grep -Eq '^(doshutdown|killpower|emergency|onbattery|powerout)$' events; then
    echo 'unexpected test device power event' >&2
    exit 1
fi
kill "$agent" "$peer"
wait "$agent" || :
wait "$peer" || :
echo 'PASS stopped UPS daemon, disabled telemetry and durable receipts'
