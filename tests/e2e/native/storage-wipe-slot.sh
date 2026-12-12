#!/bin/bash
# Select a fresh CLIDATA2 array data slot, run the one-page wipe, then
# restore the original slot and native configuration on the six-disk guest.
set -Eeuo pipefail
trap 'echo "Storage acceptance stopped at ${BASH_SOURCE[0]##*/}:$LINENO" >&2' ERR
umask 077
export LC_ALL=C
[[ ${UNRAID_STORAGE_WIPE_E2E:-} == 1 && $EUID == 0 ]]
grep -qx 'version="7.4.1"' /etc/unraid-version
[[ $(uname -r) == *-Unraid ]]
for binary in "${TEST_AGENT:?}" "${TEST_CLI:?}" "${TEST_WIPE_PAGE:?}"; do [[ $binary == /* && -x $binary ]]; done
suite=$(cd -- "$(dirname -- "$0")" && pwd -P)
source "$suite/storage-wipe-inventory.sh"
scratch=$(mktemp -d /var/tmp/storage-wipe-slot.XXXXXXXX)
cd "$scratch"
pid=
trap 'rm -rf -- "$scratch"' EXIT
capture_devices
attest_physical slot
# Only this boot disk may already be assigned anywhere in the fixture.
slots() {
    php -r '
      $d=parse_ini_file("/var/local/emhttp/disks.ini",true,INI_SCANNER_RAW); $out=[];
      if (!$d) exit(1);
      foreach($d as $row) {
        $a=[]; foreach(["name","idx","type","id","device","idSb"] as $key) {
            if(!isset($row[$key]) && $key!=="idSb") exit(2); $a[$key]=$row[$key]??"";
        }
        if(isset($out[$a["name"]])) exit(3);
        $out[$a["name"]]=$a;
      }
      ksort($out); echo json_encode($out,JSON_THROW_ON_ERROR),"\n";'
}
slots >baseline.slots
jq -e '
   (.boot.id|endswith("DEVBOOT1")) and .boot.device=="nvme0n1" and
   .boot.id==.flash.id and .flash.device=="nvme0n1" and
   all(.[]|select(.name!="boot" and .name!="flash"); .id=="" and .idSb=="" and .device=="")
' baseline.slots >/dev/null
neighbor_state >baseline.neighbors
cmp -s -n 2147483648 "$device" /dev/zero
disk_id=$(php -r '
  $a=[]; foreach(parse_ini_file("/var/local/emhttp/devs.ini",true,INI_SCANNER_RAW) as $r)
  if(($r["device"]??"")===$argv[1]) $a[]=$r;
  if(count($a)!==1 || !preg_match("/^[A-Za-z0-9_.-]*CLIDATA2$/D",$a[0]["id"]) ||
     ($a[0]["type"]??"")==="Boot" || !in_array($a[0]["bootPool"]??"",["","no"],true)) exit(1);
  echo $a[0]["id"];' -- "$node")
udev=$(udevadm info -q property -n "$device")
grep -Fxq "ID_SERIAL=$disk_id" <<<"$udev" || tr ' ' '\n' <<<"$udev" | grep -Fq "/disk/by-id/ata-$disk_id"
port=19451
export SSL_CERT_FILE=$scratch/cert
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj /CN=storage-slot-fixture -addext subjectAltName=IP:127.0.0.1 -keyout key -out cert >/dev/null 2>&1
admin() { "$TEST_AGENT" --state-dir "$scratch/state" "$@"; }
admin policy set --only-write-domain storage >/dev/null
start_agent() {
    [[ -z $(ss -H -lnt "sport = :$port") ]] || return 1
    "$TEST_AGENT" --state-dir "$scratch/state" --adapters native --listen "127.0.0.1:$port" --tls-cert "$SSL_CERT_FILE" --tls-key "$scratch/key" >agent.log 2>&1 &
    pid=$!
    for i in {1..60}; do
        if ss -Hlnpt "sport = :$port" | grep -qF "pid=$pid,"; then return 0; fi
        kill -0 "$pid" || return 1; sleep .2
    done
    return 1
}
stop_agent() {
    if [[ -n $pid ]]; then kill "$pid" 2>/dev/null || true; wait "$pid" 2>/dev/null || true; pid=; fi
}
cli() { "$TEST_CLI" --json --server "https://127.0.0.1:$port" --token-file "$scratch/token" "$@"; }
slot_receipt() {
    local verb=$1 key=$2 want=$3 path=$4
    jq -e --arg act "storage.disk.slot.$verb" --arg req "$key" --arg scope "disk:$disk_id" --arg slot "$slot" --arg id "$want" '
       .action==$act and .request_id==$req and .status=="succeeded" and (.id|length)>0 and
       (.targets|sort)==([$scope,("slot:"+$slot)]|sort) and ([.results[].target]|sort)==(.targets|sort) and
       all(.results[]; .status=="succeeded" and (.evidence.ref|length)>0 and
          .evidence.values.slot==$slot and .evidence.values.assigned_id==$id)
    ' "$path" >/dev/null
}
apply_slot() {
    local verb=$1 want=$2 plan req
    attest_physical slot || return 1
    plan=$(cli plan "storage.disk.slot.$verb" --input "$input" | jq -er '.id|select(length>0)') || return 1
    req=$(cat /proc/sys/kernel/random/uuid) || return 1
    printf '%s\n' "$req" >"$verb.request"
    if ! cli call "storage.disk.slot.$verb" --input "$input" --apply --plan "$plan" --request-id "$req" >"$verb.json" 2>"$verb.err"; then
        cli run lookup "$req" >"$verb.json" 2>/dev/null || return 1
    fi
    slot_receipt "$verb" "$req" "$want" "$verb.json" || return 1
    cli run lookup "$req" | jq -e --slurpfile saved "$verb.json" '.==$saved[0]' >/dev/null || return 1
    jq -c '{action,status,id,request_id,targets}' "$verb.json"
}
assigned_exactly() {
    slots | jq -e --slurpfile old offered.slots --arg slot "$slot" --arg disk "$disk_id" --arg dev "$node" '
       .==($old[0] | .[$slot].id=$disk | .[$slot].device=$dev)
    ' >/dev/null
}
read_counts() {
    php -r '
      $v=parse_ini_file("/var/local/emhttp/var.ini",false,INI_SCANNER_RAW);
      $values=[]; foreach(["SYS_ARRAY_SLOTS","mdNumDisks","sbNumDisks","MAX_ARRAYSZ"] as $key) {
        if (!isset($v[$key]) || !preg_match("/^[0-9]+$/D",$v[$key])) exit(2);
        $values[]=(int)$v[$key];
      } echo implode(" ",$values);'
}
unassigned() {
    php -r '
      $rows=parse_ini_file("/var/local/emhttp/devs.ini",true,INI_SCANNER_RAW);
      if ($rows===false) exit(1); $v=[];
      foreach($rows as $r) {
        if(empty($r["device"]) || empty($r["id"]) || isset($v[$r["id"]])) exit(2);
        $v[$r["id"]]=$r["device"];
      } ksort($v); echo json_encode((object)$v,JSON_THROW_ON_ERROR),"\n";'
}
baseline_counts=$(read_counts)
read -r original_count original_md original_sb maximum <<<"$baseline_counts"
unassigned >baseline.unassigned
# These files can contain unrelated system settings. Keep original bytes
# only in the private guest run directory, never write their contents to logs.
cp -- /boot/config/ident.cfg initial.ident
cp -- /boot/config/disk.cfg initial.disk
chmod 600 initial.ident initial.disk
jq -e --arg id "$disk_id" --arg node "$node" '.[$id]==$node' baseline.unassigned >/dev/null
metadata_absent() {
    local f
    for f in /boot/config/super.dat /boot/config/super.old; do
        [[ ! -e $f && ! -L $f ]] || return 1
    done
}
persistent_count() {
    php -r '$v=parse_ini_file("/boot/config/ident.cfg",false,INI_SCANNER_RAW); exit(isset($v["SYS_ARRAY_SLOTS"]) && $v["SYS_ARRAY_SLOTS"]===$argv[1]?0:1);' -- "$1"
}
offer_changed=0
offer_slots() {
    if [[ $original_count == 0 ]]; then
        # Stock device_list does not offer 1 or 2 slots. An empty guest
        # can select 3 now and return to 0 once its test disk is unassigned.
        [[ $original_md == 0 && $original_sb -le 3 && $maximum -ge 3 ]]
        # The stock zero-slots operation can rename super.dat to super.old.
        # Only the fresh fixture with neither native metadata file is eligible.
        metadata_absent
        persistent_count 0
        attest_physical slot
        offer_changed=1
        emcmd 'changeSlots=apply&SYS_ARRAY_SLOTS=3' >/dev/null
        for i in {1..50}; do [[ $(read_counts) == "3 $original_md $original_sb $maximum" ]] && break; sleep .1; done
        [[ $(read_counts) == "3 $original_md $original_sb $maximum" ]]
        persistent_count 3
        echo 'Stock array Slots selector exposed 3 slots while the array remained stopped'
    else
        [[ $original_count -ge 3 && $original_count -le $maximum ]]
    fi
    slots >offered.slots
    # Every original identity and the two aliases for the dedicated boot
    # device must survive. Any extra row must be an empty array slot.
    jq -e --slurpfile old baseline.slots '
      . as $now | all($old[0][]; . as $v | $now[$v.name]==$v) and
      all(.[]|select($old[0][.name]==null); (.type=="Data" or .type=="Parity") and .id=="" and .idSb=="" and .device=="")
    ' offered.slots >/dev/null
    if [[ $offer_changed == 1 ]]; then
        # 7.4.1 preserves parity index 0, parity2 index 29 and the pools.
        jq -e --slurpfile old baseline.slots '
            (keys-($old[0]|keys))==["disk1"] and .disk1.idx=="1" and .disk1.type=="Data"
        ' offered.slots >/dev/null
    fi
}
finish_slots() {
    [[ $offer_changed == 1 ]] || return 0
    local counts
    attest_physical slot || return 1
    counts=$(read_counts) || return 1
    if [[ $counts != "$baseline_counts" ]]; then
        [[ $counts == "3 0 $original_sb $maximum" ]] || return 1
        slots | jq -e 'all(.[]|select(.name!="boot" and .name!="flash"); .id=="" and .idSb=="" and .device=="")' >/dev/null || return 1
        metadata_absent || return 1
        persistent_count 3 || return 1
        emcmd 'changeSlots=apply&SYS_ARRAY_SLOTS=0' >/dev/null || return 1
        for i in {1..50}; do [[ $(read_counts) == "$baseline_counts" ]] && break; sleep .1; done
    fi
    [[ $(read_counts) == "$baseline_counts" ]] && persistent_count 0 && metadata_absent
}
slot=
assign_started=0
wipe_started=0
complete=0
finish() {
    local rc=$? recovery=0
    trap - EXIT
    trap '' HUP INT TERM
    if [[ $complete != 1 ]]; then rc=1; fi
    if [[ $assign_started == 1 && -f assign.request && ! -f assign.verified ]]; then
        # Wait for the original durable receipt. An unconfirmed dispatch
        # must not race a second native slot change.
        for i in {1..10}; do
            if timeout 3 "$TEST_CLI" --json --server "https://127.0.0.1:$port" --token-file "$scratch/token" run lookup "$(cat assign.request)" >latest.json 2>/dev/null &&
                slot_receipt assign "$(cat assign.request)" "$disk_id" latest.json; then
                : >assign.verified; break
            fi
            sleep 1
        done
        [[ -f assign.verified ]] || recovery=1
    fi
    if [[ $assign_started == 1 && $recovery == 0 ]]; then
        if ! attest_physical slot || { [[ $wipe_started == 1 ]] && grep -Fxq CLIDATA2_WIPE_DISPATCHING wipe.log && ! grep -Fxq CLIDATA2_WIPE_SETTLED wipe.log; }; then
            recovery=1
        elif ! cmp -s -n 2147483648 "$device" /dev/zero; then
            recovery=1
        elif assigned_exactly; then
            if [[ -z $pid ]]; then start_agent || recovery=1; fi
            if [[ $recovery == 0 ]]; then apply_slot unassign '' || recovery=1; fi
        fi
        slots | cmp -s - offered.slots || recovery=1
    fi
    stop_agent
    if [[ $recovery == 0 ]]; then finish_slots || recovery=1; fi
    if [[ $recovery == 0 ]]; then
        slots | cmp -s - baseline.slots || recovery=1
        neighbor_state | cmp -s - baseline.neighbors || recovery=1
        unassigned | cmp -s - baseline.unassigned || recovery=1
        cmp -s initial.ident /boot/config/ident.cfg && cmp -s initial.disk /boot/config/disk.cfg || recovery=1
    fi
    if [[ $recovery != 0 ]]; then
        rc=1
        rm -rf -- "$scratch/state" "$scratch/key" "$scratch/token" "$scratch/agent.log"
        echo "Inspect CLIDATA2 and the saved slot evidence at $scratch before further operations" >&2
    else
        rm -rf -- "$scratch"
    fi
    if [[ $rc == 0 ]]; then echo 'STORAGE_WIPE_SLOT_ACCEPTANCE_PASS'; fi
    exit "$rc"
}
trap finish EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM
offer_slots
slot=$(jq -er '[.[]|select(.type=="Data" and (.name|test("^disk[1-9][0-9]*$")) and .id=="" and .idSb=="" and .device=="")]|sort_by(.idx|tonumber)|.[0].name|select(type=="string")' offered.slots)
index=$(jq -er --arg slot "$slot" '.[$slot].idx' offered.slots)
[[ $index =~ ^[1-9][0-9]*$ ]]
admin token issue --actions storage.disk.slot.assign,storage.disk.slot.unassign --targets "disk:$disk_id,slot:$slot" --out token >/dev/null
input=$(jq -cn --arg disk "$disk_id" --arg slot "$slot" '{target:$disk,members:[$disk],slot:$slot,confirm:true}')
start_agent
assign_started=1
apply_slot assign "$disk_id"
: >assign.verified
assigned_exactly
unassigned | jq -e --slurpfile original baseline.unassigned --arg id "$disk_id" '.==($original[0]|del(.[$id]))' >/dev/null
php -r '$v=parse_ini_file("/boot/config/disk.cfg",false,INI_SCANNER_RAW); exit(($v["diskIdSlot.".$argv[1]]??null)===$argv[2]?0:1);' -- "$index" "$disk_id"
cmp -s -n 2147483648 "$device" /dev/zero
stop_agent
wipe_started=1
# Write directly so cleanup can detect dispatch even if the SSH client or
# an output consumer disappears after the child submitted its request.
if /bin/bash "$suite/storage-wipe.sh" >wipe.log; then
    cat wipe.log
else
    cat wipe.log >&2; exit 1
fi
grep -Fxq STORAGE_WIPE_ACCEPTANCE_PASS wipe.log
complete=1
