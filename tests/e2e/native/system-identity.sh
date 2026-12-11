#!/bin/bash
# Run on the installed development guest with UNRAID_NATIVE_SYSTEM_E2E=1 and
# absolute TEST_AGENT / TEST_CLI paths. Use a dedicated window for identity edits.
set -Eeuo pipefail
trap 'echo "system identity check failed at line $LINENO" >&2' ERR
umask 077
fail() { echo "system identity: $*" >&2; exit 1; }
[[ ${UNRAID_NATIVE_SYSTEM_E2E:-} == 1 && $EUID == 0 ]] || fail 'requires an opted-in root guest session'
[[ ${TEST_AGENT:-} == /* && -x $TEST_AGENT && ${TEST_CLI:-} == /* && -x $TEST_CLI ]] || fail 'explicit Agent and CLI paths required'
grep -qx 'version="7.4.1"' /etc/unraid-version && grep -q -- '-Unraid$' /proc/sys/kernel/osrelease || fail 'unexpected installed version'

cfg=/boot/config/ident.cfg
live=/var/local/emhttp/var.ini
guest_disks() {
    local leaves backing devices
    [[ $(findmnt -n -o SOURCE,FSTYPE -T /boot | xargs) == 'flash/boot zfs' ]] || return 1
    leaves=$(zpool status -LP flash | awk '$1 ~ /^\/dev\// {print $1}') || return 1
    [[ -b $leaves ]] || return 1
    backing=$(lsblk -snro TYPE,SERIAL,TRAN "$leaves" | awk '$1=="disk" {print $2,$3}') || return 1
    devices=$(lsblk -dnro KNAME,TYPE,SERIAL | awk '$2=="disk" && $1 !~ /^zram[0-9]+$/ {print ":"$3}' | LC_ALL=C sort) || return 1
    [[ $backing == 'DEVBOOT1 nvme' ]] || return 1
    case $devices in
        $':DEVBOOT1\n:DEVDATA1'|$':CLIDATA2\n:CLIPARITY1\n:CLIPOOL1\n:CLIPOOL2\n:DEVBOOT1\n:DEVDATA1') return 0 ;;
        *) return 1 ;;
    esac
}
stopped() { grep -Fxq 'fsState="Stopped"' "$live" && grep -Fxq 'mdState="STOPPED"' "$live"; }
guest_disks && stopped || fail 'requires the stopped development guest and its expected fixture disks'
[[ -f $cfg && ! -L $cfg && -f $live && ! -L $live ]] || fail 'installed identity files unavailable'
for ns in mnt pid uts; do
    [[ $(readlink "/proc/self/ns/$ns") == "$(readlink "/proc/1/ns/$ns")" ]] || fail 'guest namespaces required'
done
if [[ $# == 0 ]]; then
    [[ $(readlink /proc/self/ns/net) == "$(readlink /proc/1/ns/net)" ]] || fail 'start in the guest network namespace'
    exec /usr/bin/unshare --net -- /bin/bash "$0" --private-loopback
fi
[[ $# == 1 && $1 == --private-loopback && $(readlink /proc/self/ns/net) != "$(readlink /proc/1/ns/net)" ]] || fail 'private loopback unavailable'
# Loading the kernel IPIP module adds a dormant tunl0 to fresh namespaces.
ip -j -d link show | jq -e 'all(.[]; (.ifname=="lo" and .link_type=="loopback") or
    (.ifname=="tunl0" and .link_type=="ipip" and .operstate=="DOWN" and (.flags|index("UP"))==null))' >/dev/null ||
    fail 'unexpected interfaces in private network'
[[ -z $(ip -4 route show table all) && -z $(ip -6 route show table all) ]] || fail 'unexpected routes in private network'
ip link set lo up
# Serialize concurrent invocations without creating a lock on the boot volume.
exec 9</boot/config
flock -n 9 || fail 'another guest identity test holds the lock'
[[ ! -e /boot/config/plugins/unraid-cli/recovery/management/active && ! -L /boot/config/plugins/unraid-cli/recovery/management/active ]] || fail 'management recovery pending'
# Native Agent startup sweeps pre-existing share search jobs. Hold its own
# nonblocking directory lock when a spool already exists for another test.
spool=/var/tmp/.unraid-cli-search
if [[ -e $spool || -L $spool ]]; then
    [[ -d $spool && ! -L $spool ]] || fail 'unexpected search spool'
    exec 8<"$spool"
    flock -n 8 || fail 'guest search recovery is active'
fi
em_pid=$(pgrep -x emhttpd)
[[ $em_pid =~ ^[1-9][0-9]*$ ]] || fail 'expected one original emhttpd'
birth() { awk '{print $22}' "/proc/$em_pid/stat"; }
em_birth=$(birth)
boot=$(cat /proc/sys/kernel/random/boot_id)
healthy() {
    [[ $(cat /proc/sys/kernel/random/boot_id) == "$boot" &&
       $(cat "/proc/$em_pid/comm" 2>/dev/null) == emhttpd &&
       $(birth 2>/dev/null) == "$em_birth" ]] && stopped
}
healthy || fail 'original emhttpd or stopped array unavailable'
work=$(mktemp -d /tmp/unraid-system-identity.XXXXXXXX)
cd "$work"
action=system.identification.update
agent_pid= watcher= dirty=0
cleanup() {
    local rc=$?
    trap - EXIT ERR
    trap '' HUP INT TERM
    set +e
    if ((dirty)); then
        recover && dirty=0 || echo 'system identity: automatic restoration could not be verified' >&2
        rc=1
    fi
    if [[ -n $watcher ]]; then kill "$watcher" 2>/dev/null; wait "$watcher" 2>/dev/null; fi
    if [[ -n $agent_pid ]]; then kill "$agent_pid" 2>/dev/null; wait "$agent_pid" 2>/dev/null; fi
    [[ ! -e guard-failed ]] && healthy || rc=1
    if ((dirty)); then
        rm -rf -- state operator key.pem agent.log
        echo "system identity: protected recovery baseline retained at $work" >&2
    else
        cd /; rm -rf -- "$work"
    fi
    exit "$rc"
}
trap cleanup EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

# Compare native values independently from the Agent and preserve the complete
# original file, including its spelling, omitted defaults and line endings.
cp -p -- "$cfg" original.cfg
cat >observe.php <<'PHP'
<?php
const CFG='/boot/config/ident.cfg', LIVE='/var/local/emhttp/var.ini';
function iniValues($f) {
    if (!is_file($f) || is_link($f) || ($v=@parse_ini_file($f,false,INI_SCANNER_RAW))===false) exit(1);
    return $v;
}
function saveJSON($f,$x) {
    $s=json_encode($x,JSON_THROW_ON_ERROR);
    if(file_put_contents($f,$s)!==strlen($s)) exit(1);
}
$current=iniValues(CFG);
$original=iniValues('original.cfg');
$diskOnly=$argv[1]==='disk-owned';
$keys=['NAME','SYS_MODEL','COMMENT'];
$fields=$diskOnly ? [] : array_intersect_key(iniValues(LIVE),array_flip($keys));
$hostname=$diskOnly ? '' : trim(file_get_contents('/proc/sys/kernel/hostname'));
if($argv[1]==='snapshot') {
    if(empty($fields['NAME']) || $hostname!==$fields['NAME'] || $original!==$current) exit(1);
    foreach($keys as $k) if(isset($original[$k]) && $original[$k]!==($fields[$k]??'')) exit(1);
    $marker='Unraid CLI identity '.bin2hex(random_bytes(8));
    saveJSON('baseline.json',['fields'=>$fields,'hostname'=>$hostname,'marker'=>$marker]);
    saveJSON('change.json',['COMMENT'=>$marker]);
    saveJSON('restore.json',['COMMENT'=>$fields['COMMENT']??'']);
    exit;
}
$b=json_decode(file_get_contents('baseline.json'),true,flags:JSON_THROW_ON_ERROR);
foreach(['NAME','SYS_MODEL'] as $k) {
    if((!$diskOnly && ($fields[$k]??'')!==($b['fields'][$k]??'')) ||
       ($current[$k]??($b['fields'][$k]??''))!==($original[$k]??($b['fields'][$k]??'')) ||
       (isset($original[$k]) && !isset($current[$k]))) exit(1);
}
if(!$diskOnly && $hostname!==$b['hostname']) exit(1);
$other=array_flip($keys);
$a=array_diff_key($original,$other); $c=array_diff_key($current,$other);
ksort($a); ksort($c);
if($a!==$c) exit(1);
$old=$b['fields']['COMMENT']??'';
$now=$fields['COMMENT']??'';
$disk=$current['COMMENT']??null;
switch($argv[1]) {
case 'changed':
    exit($now===$b['marker'] && $disk===$b['marker'] ? 0:1);
case 'restored':
    exit($now===$old && ($disk===$old || ($disk===null && !isset($original['COMMENT']))) ? 0:1);
case 'owned':
case 'disk-owned':
    exit(($diskOnly || in_array($now,[$old,$b['marker']],true)) &&
        (in_array($disk,[$old,$b['marker']],true) || ($disk===null && !isset($original['COMMENT']))) ? 0:1);
case 'form':
    echo http_build_query(['server_https'=>'','server_name'=>'localhost','server_addr'=>'127.0.0.1',
        'changeNames'=>'Apply','NAME'=>$b['fields']['NAME'],'SYS_MODEL'=>$b['fields']['SYS_MODEL']??'','COMMENT'=>$old]);
    break;
default: exit(1);
}
PHP
php -n observe.php snapshot
observe() { php -n observe.php "$1"; }
await_state() {
    local mode=$1
    for _ in {1..50}; do
        healthy || return 1
        observe "$mode" && return 0
        sleep .1
    done
    return 1
}
restore_bytes() {
    local tmp mode=${1:-restored}
    observe "$mode" || return 1
    cmp -s original.cfg "$cfg" && return 0
    # Native forms may serialize an omitted default. Restore original bytes
    # only after every unrelated field and both live and saved identities match.
    tmp=$(mktemp /boot/config/.unraid-identity.XXXXXXXX) || return 1
    if cp -p -- original.cfg "$tmp" && observe "$mode" && mv -fT -- "$tmp" "$cfg"; then
        sync -f "$cfg" && cmp -s original.cfg "$cfg"
    else
        rm -f -- "$tmp"; return 1
    fi
}
recover() {
    guest_disks && [[ $(cat /proc/sys/kernel/random/boot_id) == "$boot" ]] || return 1
    if ! healthy; then
        # emhttpd can fail during a submitted update. Recover only this test's
        # persisted edit, keep the baseline and report the missing live witness.
        if stopped && observe disk-owned; then restore_bytes disk-owned; fi
        return 1
    fi
    observe owned || return 1
    if ! observe restored; then
        local form
        form=$(php -n observe.php form) || return 1
        /usr/bin/timeout 10 /usr/local/sbin/emcmd "$form" >/dev/null 2>&1 || :
    fi
    await_state restored && restore_bytes && healthy && observe restored
}

"$TEST_AGENT" --state-dir "$work/state" policy set --only-write-domain system >/dev/null
"$TEST_AGENT" --state-dir "$work/state" token issue --out "$work/operator" --actions "$action" --targets host >/dev/null
openssl req -x509 -nodes -newkey rsa:2048 -days 1 -keyout key.pem -out cert.pem -subj /CN=localhost -addext subjectAltName=IP:127.0.0.1 >/dev/null 2>&1
[[ $(stat -c %a operator) == 600 && $(stat -c %a key.pem) == 600 ]]
listen() { ss -Hlnpt sport = :19446; }
[[ -z $(listen) ]] || fail 'sidecar port in use'
"$TEST_AGENT" --adapters native --state-dir "$work/state" --tls-cert "$work/cert.pem" --tls-key "$work/key.pem" --listen 127.0.0.1:19446 >agent.log 2>&1 &
agent_pid=$!
ready() { listen | awk -v pid="$agent_pid" '$4=="127.0.0.1:19446" && index($0,"pid="pid","){n++} END{exit !(NR==1 && n==1)}'; }
for _ in {1..100}; do ready && break; kill -0 "$agent_pid"; sleep .1; done
ready || fail 'private Agent listener unavailable'
export SSL_CERT_FILE="$work/cert.pem" NO_PROXY=127.0.0.1 no_proxy=127.0.0.1
cli=("$TEST_CLI" --json --server https://127.0.0.1:19446 --token-file "$work/operator")
# Validate the original value against the catalog before attempting any change.
for phase in restore change; do
    "${cli[@]}" plan "$action" --input-file "$phase.json" >"$phase.plan"
    jq -e '.id|type=="string" and length>0' "$phase.plan" >/dev/null
done
apply() {
    local phase=$1
    healthy && [[ ! -e guard-failed ]] && ready || return 1
    "${cli[@]}" call "$action" --input-file "$phase.json" --apply >"$phase.receipt" 2>"$phase.request" || return 1
    local id
    id=$(cat "$phase.request") || return 1
    [[ $id =~ ^[a-f0-9-]{36}$ ]] || return 1
    "${cli[@]}" run lookup "$id" >"$phase.lookup" || return 1
    jq -es --arg action "$action" --arg id "$id" '
        length==2 and .[0]==.[1] and (.[0] |
            .action==$action and .request_id==$id and (.id|length)>0 and
            .status=="succeeded" and .targets==["host"] and (.results|length)==1 and
            .results[0].status=="succeeded" and (.results[0].evidence.ref|type=="string" and length>0))' \
        "$phase.receipt" "$phase.lookup" >/dev/null
}
(while healthy; do sleep .2; done; touch guard-failed) &
watcher=$!
healthy && observe restored && cmp -s original.cfg "$cfg" || fail 'baseline changed'
dirty=1
apply change && await_state changed || fail 'changed identity or receipt unverified'
apply restore && await_state restored && restore_bytes || fail 'original identity or receipt unverified'
healthy && observe restored && [[ ! -e guard-failed ]] && cmp -s original.cfg "$cfg" || fail 'final guest state differs'
dirty=0
for phase in change restore; do
    jq -r --arg phase "$phase" '[$phase,.status,.request_id,.id]|@tsv' "$phase.receipt"
done
printf 'Restored ident.cfg SHA-256 '
sha256sum original.cfg | cut -d' ' -f1
echo 'PASS COMMENT round trip and both authenticated run lookups, original ident.cfg bytes, NAME, SYS_MODEL and Linux hostname, stopped fs/md and original emhttpd'
