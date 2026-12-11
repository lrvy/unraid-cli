#!/bin/bash
# Installed-guest test. Only the fresh 2 GiB CLIDATA2 fixture is writable.
set -Eeuo pipefail
trap 'echo "Storage acceptance stopped at ${BASH_SOURCE[0]##*/}:$LINENO" >&2' ERR
umask 077
export LC_ALL=C
[[ ${UNRAID_STORAGE_WIPE_E2E:-} == 1 && $EUID == 0 ]]
: "${TEST_AGENT:?set the absolute guest Agent path}"
: "${TEST_CLI:?set the absolute guest CLI path}"
: "${TEST_WIPE_PAGE:?set the absolute guest wipe-page helper path}"
grep -qx 'version="7.4.1"' /etc/unraid-version
[[ $(uname -r) == *-Unraid ]]
for binary in "$TEST_AGENT" "$TEST_CLI" "$TEST_WIPE_PAGE"; do [[ $binary == /* && -x $binary ]]; done
suite=$(cd -- "$(dirname -- "$0")" && pwd -P)
source "$suite/storage-wipe-inventory.sh"
scratch=$(mktemp -d /var/tmp/storage-wipe.XXXXXXXX)
cd "$scratch"
pid=
trap 'if [[ -n $pid ]]; then kill "$pid" 2>/dev/null || true; wait "$pid" 2>/dev/null || true; fi; rm -rf -- "$scratch"' EXIT
capture_devices
# emhttp maps a stable physical ID to the existing newly assigned data slot.
# Refuse all existing array members, cache/flash/parity slots and unassigned
# devices. The test has no authority to change the array configuration.
assigned_target() {
    php -r '
    $rows=parse_ini_file("/var/local/emhttp/disks.ini",true,INI_SCANNER_RAW);
    $found=[]; foreach ($rows as $r) {
        if (($r["device"]??"")!==$argv[1]) continue;
        if (!preg_match("/^disk[1-9][0-9]*$/D",$r["name"]) || $r["type"]!=="Data" || ($argv[2]==="strict" && $r["status"]!=="DISK_NEW") ||
            $r["idSb"]!=="" || $r["fsStatus"]==="Mounted" || !str_ends_with($r["id"],"CLIDATA2") ||
            !preg_match("/^[A-Za-z0-9_.-]+$/D",$r["id"])) exit(2);
        $found[]=[$r["name"],$r["idx"],$r["id"]];
    }
    if (count($found)!==1) exit(3); echo implode(" ",$found[0]);' -- "$node" "${1:-strict}"
}
target=$(assigned_target) || { echo 'requires CLIDATA2 already assigned to one new offline data slot' >&2; exit 1; }
read -r slot index disk_id <<<"$target"
[[ $index =~ ^[1-9][0-9]*$ ]]
udev=$(udevadm info -q property -n "$device")
grep -Fxq "ID_SERIAL=$disk_id" <<<"$udev" || tr ' ' '\n' <<<"$udev" | grep -Eq "/disk/by-id/(ata-|scsi-|virtio-|nvme-)?${disk_id}$"
attest() {
    attest_physical && [[ $(assigned_target "${1:-strict}") == "$target" ]]
}
attest
neighbor_state >neighbors
signatures() { wipefs --no-act --json --output DEVICE,OFFSET,TYPE "$1"; }
signatures "$device" | jq -e '.signatures==[]' >/dev/null
# Require the entire fixture to be pristine, including sectors outside the
# single page that will be written. This check can take time on slower I/O.
cmp -s -n 2147483648 "$device" /dev/zero
exec 9<>"$device"
# Every fixture write uses this already-open device description, explicit
# seek, fstat and a fresh path/serial/generation check.
expected_seq=$(awk '$1=="CLIDATA2" {print $3}' diskseq)
page_io() { "$TEST_WIPE_PAGE" "$1" "$device" "$expected_seq" "$2"; }
page_io read original.page
cmp -s -n 4096 original.page /dev/zero
truncate -s 2M seed.img
mkswap -L CLIWIPEONLY seed.img >/dev/null 2>mkswap.log
swap_offset=$(signatures seed.img | jq -er '.signatures|select(length==1)|.[0]|select(.device=="seed.img" and .type=="swap")|.offset')
[[ $swap_offset == 0xff6 ]]
dd if=seed.img of=staged.page bs=4096 count=1 status=none
# The selected native wipe may leave other non-magic bytes in the header.
# Make that observable and restore the original page even on a failed run.
restore=0
recovery_path=
dispatched=0
settled=0
completed=0
request_id=$(cat /proc/sys/kernel/random/uuid)
verified_receipt() {
    jq -e --arg id "disk:$disk_id" --arg req "$request_id" '
    .action=="storage.disk.wipe" and .status=="succeeded" and .targets==[$id] and .request_id==$req and
    (.results|length)==1 and .results[0].target==$id and .results[0].status=="succeeded" and
    .results[0].evidence.values.signatures=="0" and (.results[0].evidence.ref|length)>0' "$1" >/dev/null
}
preserve_recovery() {
    local recovery run
    recovery=$(mktemp -d /var/tmp/storage-wipe-recovery.XXXXXXXX) || return 1
    cp -- original.page disks.json diskseq "$recovery/" || return 1
    printf '%s %s %s %s %s\n' "$device" "$devno" "$expected_seq" "$target" "$request_id" >"$recovery/identity" || return 1
    # This is a temporary Agent. Retain a receipt projection before removing
    # its private state so an interrupted run can still be inspected.
    for run in late.json receipt.json state/runs/*.json; do
        [[ -s $run ]] || continue
        if jq -e --arg req "$request_id" --arg target "disk:$disk_id" '
            select(.action=="storage.disk.wipe" and .request_id==$req and .targets==[$target]) |
            {action,request_id,targets,status,results:[.results[]? | {target,status,signatures:.evidence.values.signatures}]}
        ' "$run" >"$recovery/receipt.json"; then break; fi
    done
    if [[ ! -s $recovery/receipt.json ]]; then
        jq -n --arg req "$request_id" '{request_id:$req,observation:"no matching receipt available"}' >"$recovery/receipt.json" || return 1
    fi
    recovery_path=$recovery
    echo "CLIDATA2 requires inspection. First-page backup and request identity are in $recovery" >&2
}
finish() {
    local status=$?
    trap - EXIT
    trap '' HUP INT TERM
    if [[ $completed != 1 ]]; then status=1; fi
    if [[ $dispatched == 1 && $settled == 0 ]]; then
        # The client may have disconnected after dispatch. Look up the
        # original request, never submit another wipe or race a native job.
        for i in {1..10}; do
            if timeout 3 "$TEST_CLI" --json --server "https://127.0.0.1:$port" --token-file "$scratch/token" run lookup "$request_id" >late.json 2>/dev/null 9>&- &&
                verified_receipt late.json && signatures "$device" | jq -e '.signatures==[]' >/dev/null; then
                settled=1; break
            fi
            sleep 1
        done
    fi
    if [[ -n $pid ]]; then kill "$pid" 2>/dev/null || true; wait "$pid" 2>/dev/null || true; fi
    if [[ $restore == 1 ]]; then
        if [[ $dispatched == 0 || $settled == 1 ]] && attest restore &&
            page_io write original.page && cmp -s -n 2147483648 "$device" /dev/zero; then
            restore=0
            echo 'Restored and verified all 2 GiB of the pinned scratch disk'
        else
            preserve_recovery || { echo "Recovery copy could not be relocated; retaining $scratch/original.page" >&2; }
            status=1
        fi
    fi
    if [[ $restore == 0 && ( $dispatched == 0 || $settled == 1 ) ]]; then echo 'CLIDATA2_WIPE_SETTLED'; fi
    exec 9>&-
    neighbor_state >neighbors.after || status=1
    cmp -s neighbors neighbors.after || { echo 'neighbor or native assignment changed' >&2; status=1; }
    if [[ $restore == 1 && -z $recovery_path ]]; then
        # Preserve the original recovery copy even on a full temporary volume.
        rm -rf -- "$scratch/state" "$scratch/token" "$scratch/key" "$scratch/agent.log"
    else
        rm -rf -- "$scratch"
    fi
    if [[ $status == 0 && $restore == 0 && $completed == 1 ]]; then echo 'STORAGE_WIPE_ACCEPTANCE_PASS'; fi
    exit "$status"
}
trap finish EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM
port=19451
[[ -z $(ss -H -lnt "sport = :$port") ]]
export SSL_CERT_FILE=$scratch/cert
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj /CN=storage-wipe-fixture -addext subjectAltName=IP:127.0.0.1 -keyout key -out cert >/dev/null 2>&1
"$TEST_AGENT" --state-dir "$scratch/state" policy set --only-write-domain storage >/dev/null
"$TEST_AGENT" --state-dir "$scratch/state" token issue --actions storage.disk.wipe --targets "disk:$disk_id" --out token >/dev/null
"$TEST_AGENT" --state-dir "$scratch/state" --adapters native --listen "127.0.0.1:$port" --tls-cert "$SSL_CERT_FILE" --tls-key "$scratch/key" >agent.log 2>&1 9>&- &
pid=$!
for i in {1..60}; do ss -Hlnpt "sport = :$port" | grep -qF "pid=$pid," && break; kill -0 "$pid"; sleep .2; done
ss -Hlnpt "sport = :$port" | grep -qF "pid=$pid,"
cli() { "$TEST_CLI" --json --server "https://127.0.0.1:$port" --token-file "$scratch/token" "$@" 9>&-; }
other_id=$(php -r '$seen=[]; foreach (["disks.ini","devs.ini"] as $file) foreach (parse_ini_file("/var/local/emhttp/".$file,true,INI_SCANNER_RAW) as $r) if (($r["device"]??"")==="sda") $seen[]=$r["id"]; if(count($seen)!==1 || !str_ends_with($seen[0],"DEVDATA1")) exit(1); echo $seen[0];')
other_input=$(jq -cn --arg id "$other_id" '{target:$id,members:[$id],confirm:true}')
if cli plan storage.disk.wipe --input "$other_input" >denied 2>&1; then exit 1; fi
grep -Fxq 'agent returned HTTP 403' denied
input=$(jq -cn --arg id "$disk_id" '{target:$id,members:[$id],confirm:true}')
if cli plan storage.disk.wipe --input "$input" >rejected 2>&1; then exit 1; fi
grep -Fxq 'agent returned HTTP 502' rejected
# Serial identity, existing new-slot status, lack of mounts and full disk
# contents have all been attested before the first raw write.
attest
restore=1
page_io write staged.page
page_io read observed.page
cmp -s staged.page observed.page
signatures "$device" | jq -e --arg node "$node" --arg off "$swap_offset" \
    '(.signatures|length)==1 and .signatures[0]=={device:$node,offset:$off,type:"swap"}' >/dev/null
[[ $(blkid -p -s LABEL -o value "$device") == CLIWIPEONLY ]]
plan=$(cli plan storage.disk.wipe --input "$input" | jq -er '.id|select(length>0)')
attest
echo 'CLIDATA2_WIPE_DISPATCHING'
dispatched=1
cli call storage.disk.wipe --input "$input" --plan "$plan" --apply --request-id "$request_id" >receipt.json 2>request
[[ $(cat request) == "$request_id" ]]
verified_receipt receipt.json
jq -c '{action,status,id,request_id,targets}' receipt.json
signatures "$device" | jq -e '.signatures==[]' >/dev/null
settled=1
if blkid -p "$device" >blkid.out 2>blkid.err; then exit 1; else [[ $? == 2 && ! -s blkid.out ]]; fi
cli run lookup "$request_id" | jq -e --slurpfile r receipt.json '.==$r[0]' >/dev/null
completed=1
# The EXIT handler restores through the pinned descriptor, verifies all 2 GiB
# and neighboring devices, and only then prints the success marker.
