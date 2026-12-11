#!/bin/bash
# Run on the installed development guest with its two base disks and optional four lab disks.
set -euo pipefail
umask 077
[[ ${UNRAID_STORAGE_STOPPED_E2E:-} == 1 && $EUID == 0 ]]
: "${TEST_AGENT:?set TEST_AGENT to the guest candidate binary}"
: "${TEST_CLI:?set TEST_CLI to the matching guest CLI binary}"
grep -qx 'version="7.4.1"' /etc/unraid-version
[[ $(uname -r) == *-Unraid ]]
[[ $(lsblk -dnro SERIAL /dev/nvme0n1) == DEVBOOT1 ]]
[[ $(lsblk -dnro SERIAL /dev/sda) == DEVDATA1 ]]
check_stopped() {
    grep -qx 'mdState="STOPPED"' /var/local/emhttp/var.ini
    grep -qx 'fsState="Stopped"' /var/local/emhttp/var.ini
    [[ $(mdcmd status | awk -F= '$1=="mdState"{print $2}') == STOPPED ]]
}
check_stopped
export LC_ALL=C
printf 'Unraid 7.4.1 kernel %s, agent SHA-256 %s, CLI SHA-256 %s\n' \
    "$(uname -r)" "$(sha256sum "$TEST_AGENT" | cut -d' ' -f1)" "$(sha256sum "$TEST_CLI" | cut -d' ' -f1)"
private=$(mktemp -d /var/tmp/storage-stopped.XXXXXXXX)
cd "$private"
pid=
cleanup() {
    if [[ -n $pid ]]; then kill "$pid" 2>/dev/null || true; wait "$pid" 2>/dev/null || true; fi
    rm -rf -- "$private"
}
trap cleanup EXIT
port=19451
[[ -z $(ss -H -lnt "sport = :$port") ]]
server=https://127.0.0.1:$port
export SSL_CERT_FILE=$private/cert
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj /CN=storage-test -addext 'subjectAltName=IP:127.0.0.1' -keyout key -out cert >/dev/null 2>&1
admin() { "$TEST_AGENT" --state-dir "$private/state" "$@"; }
admin policy set --only-write-domain storage >/dev/null
read_actions=storage.array.status.get,storage.parity.status,storage.parity.history.get,storage.disk.list.get
admin token issue --actions "$read_actions" --out reader >/dev/null
data_id=$(php -r '$d=parse_ini_file("/var/local/emhttp/devs.ini",true,INI_SCANNER_RAW); foreach($d as $row) if ($row["device"]==="sda") echo $row["id"];')
boot_id=$(php -r '$d=array_column(parse_ini_file("/var/local/emhttp/disks.ini",true,INI_SCANNER_RAW),null,"name"); if ($d["boot"]["device"] === "nvme0n1" && $d["boot"]["id"] === $d["flash"]["id"]) echo $d["boot"]["id"];')
[[ $data_id == *_DEVDATA1 && $boot_id == *_DEVBOOT1 ]]
admin token issue --actions storage.disk.list.get --targets "disk:$data_id" --out scoped >/dev/null
admin token issue --actions storage.disk.smart.test.start,storage.disk.smart.test.abort,storage.disk.smart.settings.update --targets "disk:$data_id" --out smart >/dev/null
pool=clicheck$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n')q
admin token issue --actions storage.pool.create,storage.pool.remove --targets "pool:$pool" --out pool >/dev/null
admin token issue --actions storage.pool.disk.assign,storage.pool.disk.unassign,storage.disk.settings.update --targets "pool:$pool,disk:$data_id" --out member >/dev/null
admin token issue --actions storage.disk.slot.assign,storage.disk.slot.unassign --targets "slot:parity,disk:$data_id" --out array_slot >/dev/null
plan_actions=storage.array.start,storage.array.stop,storage.array.maintenance_mode.start,storage.parity.start,storage.parity.stop,storage.parity.pause,storage.parity.resume
plan_actions+=,storage.disk.smart.test.abort,storage.disk.format,storage.disk.clear,storage.disk.rebuild.start,storage.disk.rebuild.cancel
plan_actions+=,storage.disk.settings.update,storage.disk.slot.unassign,storage.pool.disk.unassign,storage.pool.erase
admin token issue --actions "$plan_actions" --targets "host,disk:$data_id,slot:parity,pool:$pool" --out planner >/dev/null
admin token issue --actions storage.disk.settings.global.update --targets host --out writer >/dev/null
"$TEST_AGENT" --state-dir "$private/state" --adapters native --listen "127.0.0.1:$port" --tls-cert "$SSL_CERT_FILE" --tls-key "$private/key" >agent.log 2>&1 &
pid=$!
for i in {1..60}; do ss -Hlnpt "sport = :$port" | grep -qF "pid=$pid," && break; kill -0 "$pid"; sleep .2; done
ss -Hlnpt "sport = :$port" | grep -qF "pid=$pid,"
cli() {
    local role=$1; shift
    "$TEST_CLI" --json --server "$server" --token-file "$private/$role" "$@"
}
cli reader call storage.array.status.get --input '{}' >array.json
cli reader call storage.parity.status --input '{}' >parity.json
mdcmd status >md.txt
php -r '
$rows=parse_ini_file("/var/local/emhttp/var.ini",false,INI_SCANNER_RAW);
$md=parse_ini_file("md.txt",false,INI_SCANNER_RAW);
foreach (["array"=>[$rows,["mdState","fsState"]],"parity"=>[$md,["mdState","mdResync","mdResyncPos","mdResyncAction","mdResyncCorr","sbSyncErrs"]]] as $name=>[$native,$required]) {
    $v=json_decode(file_get_contents("$name.json"),true,64,JSON_THROW_ON_ERROR)["values"] ?? [];
    if (array_diff($required,array_keys($v)) || $v["mdState"]!=="STOPPED") exit(1);
    foreach ($v as $k=>$x) if (!array_key_exists($k,$native) || $native[$k]!==$x) exit(2);
}'
echo 'PASS array.status.get and parity.status matched independent emhttp and mdcmd state'
cli reader call storage.parity.history.get --input '{}' >history.json
php -r '
$keys=explode(" ","date duration speed status errors action size");
$path="/boot/config/parity-checks.log";
$lines=file_exists($path)?file($path,FILE_IGNORE_NEW_LINES|FILE_SKIP_EMPTY_LINES):[];
$rows=[]; foreach (array_reverse($lines) as $line) $rows[]=array_combine($keys,array_pad(explode("|",trim($line)),7,""));
exit(json_decode(file_get_contents("history.json"),true,128,JSON_THROW_ON_ERROR)["items"]===$rows?0:1);'
echo 'PASS parity.history.get matched native history file or first-run absence'

cli reader call storage.disk.list.get --input '{}' >inventory.json
cli scoped call storage.disk.list.get --input "$(jq -cn --arg id "$data_id" '{target:$id}')" >selected.json
if cli scoped call storage.disk.list.get --input "$(jq -cn --arg id "$boot_id" '{target:$id}')" >denied 2>&1; then echo 'unexpected foreign disk access' >&2; exit 1; fi
grep -Fxq 'agent returned HTTP 403' denied
# Check every actual fixture disk, including any attached storage test disks.
# A license USB or any other physical disk requires its own test configuration.
declare -A allowed=([nvme0n1]=DEVBOOT1 [sda]=DEVDATA1 [sdb]=CLIPARITY1 [sdc]=CLIDATA2 [sdd]=CLIPOOL1 [sde]=CLIPOOL2)
: >expected-devices
while read -r device serial; do
    if [[ $device =~ ^zram[0-9]+$ && $(readlink -f "/sys/class/block/$device") == "/sys/devices/virtual/block/$device" && -e /sys/class/block/$device/comp_algorithm ]]; then
        continue
    fi
    [[ -n $serial && ${allowed[$device]:-} == "$serial" ]]
    native=/dev/$device
    [[ $device != nvme0n1 ]] || native=/dev/nvme0
    smartctl -j -a "$native" >"${native##*/}.json"
    native_id=$(php -r '
    $ids=[];
    foreach (["disks","devs"] as $file) {
      $rows=parse_ini_file("/var/local/emhttp/$file.ini",true,INI_SCANNER_RAW);
      if (!is_array($rows)) exit(1);
      foreach ($rows as $r) if (($r["device"]??"")===$argv[1] && ($r["id"]??"")!=="") $ids[$r["id"]]=true;
    }
    if (count($ids)!==1) exit(1); echo array_key_first($ids);' -- "$device")
    jq -e --arg id "$native_id" --arg device "$device" --arg serial "$serial" --slurpfile native "${native##*/}.json" '
        [.items[] | select(.device==$device)] as $found
        | ($found|length)==1 and $found[0].id==$id and $native[0].serial_number==$serial
        and $found[0].smart.serial_number==$serial and $found[0].smart.smart_status==$native[0].smart_status
    ' inventory.json >/dev/null
    echo "$device" >>expected-devices
done < <(lsblk -dnro NAME,SERIAL,TYPE | awk '$NF=="disk"{print $1,$2}')
jq -r '.items[].device' inventory.json | sort >seen-devices
sort expected-devices | cmp -s - seen-devices
jq -e --arg data "$data_id" --arg boot "$boot_id" --slurpfile nvme nvme0.json --slurpfile ata sda.json --slurpfile scoped selected.json '
    ($scoped[0].items|length)==1 and ($scoped[0].items[0].id==$data)
    and all((.items[] | select(.id==$data or .id==$boot)),$scoped[0].items[]; if .id==$data then
        .device=="sda" and .smart.serial_number==$ata[0].serial_number and .smart.smart_status==$ata[0].smart_status and
        (.smart.ata_smart_attributes.table|map(.id))==($ata[0].ata_smart_attributes.table|map(.id)) and
        ([.smart.ata_smart_attributes.table[]|select(.id==5)|{id,name,value,worst,thresh,raw:.raw.value}])==
        ([$ata[0].ata_smart_attributes.table[]|select(.id==5)|{id,name,value,worst,thresh,raw:.raw.value}]) and
        any(.smart.ata_smart_attributes.table[];.id==5)
    else .device=="nvme0n1" and .smart.serial_number==$nvme[0].serial_number and .smart.smart_status==$nvme[0].smart_status and
        .smart.nvme_smart_health_information_log.media_errors==$nvme[0].nvme_smart_health_information_log.media_errors and
        .smart.nvme_smart_health_information_log.critical_warning==$nvme[0].nvme_smart_health_information_log.critical_warning
    end)
' inventory.json >/dev/null
echo 'PASS disk.list.get assigned internal boot aliases, unassigned ATA, health, attributes, counters and scoped read'
check_stopped

# Exercise one field that emhttp exposes both in RAM and on boot storage.
# Exit cleanup has a bounded independent recovery path even if the CLI fails
# after dispatch. Preserve every other user's settings.
disk_cfg=/boot/config/disk.cfg
setting() {
    php -r '$v=parse_ini_file($argv[1],false,INI_SCANNER_RAW); if (!isset($v["shutdownTimeout"])) exit(1); echo $v["shutdownTimeout"];' -- "$1"
}
original=$(setting "$disk_cfg")
[[ $original == "$(setting /var/local/emhttp/var.ini)" && $original =~ ^[1-9][0-9]{0,4}$ ]]
trial=$((original + 1))
cp -- "$disk_cfg" initial.cfg
cleanup_setting() {
    local current
    current=$(setting "$disk_cfg")
    if [[ $current == "$trial" || $(setting /var/local/emhttp/var.ini) == "$trial" ]]; then
        emcmd "changeDisk=apply&shutdownTimeout=$original" >/dev/null
        for i in {1..50}; do [[ $(setting "$disk_cfg") == "$original" && $(setting /var/local/emhttp/var.ini) == "$original" ]] && break; sleep .1; done
    fi
    [[ $(setting "$disk_cfg") == "$original" && $(setting /var/local/emhttp/var.ini) == "$original" ]] || { echo 'global setting recovery failed' >&2; return 1; }
}
trap 'rc=$?; cleanup_setting || rc=1; cleanup; exit "$rc"' EXIT
apply() {
    local role=$1 action=$2 target=$3 input=$4
    if ! cli "$role" call "$action" --input "$input" --apply >receipt.json 2>request; then echo "failed CLI $action" >&2; tail -n1 request >&2; return 1; fi
    jq -e --arg action "$action" --arg target "$target" --arg req "$(cat request)" '
        .action==$action and .status=="succeeded" and (.id|length)>0 and .request_id==$req and
        ((.targets|sort)==($target|split(",")|sort)) and
        (([.results[].target]|sort)==(.targets|sort)) and
        all(.results[]; .status=="succeeded" and (.evidence.ref|length)>0)' receipt.json >/dev/null
}
for value in "$trial" "$original"; do
    apply writer storage.disk.settings.global.update host "$(jq -cn --arg v "$value" '{shutdownTimeout:$v}')"
    [[ $(setting "$disk_cfg") == "$value" && $(setting /var/local/emhttp/var.ini) == "$value" ]]
    jq -e --arg v "$value" '.results[0].evidence.values.shutdownTimeout==$v' receipt.json >/dev/null
    php -r '$a=parse_ini_file("initial.cfg",false,INI_SCANNER_RAW); $b=parse_ini_file($argv[1],false,INI_SCANNER_RAW); unset($a["shutdownTimeout"],$b["shutdownTimeout"]); exit($a==$b?0:1);' -- "$disk_cfg"
    check_stopped
done
# New installations expose the driver's native default as the literal Auto.
# Re-submit its current value without changing block queue parameters.
grep -Eq '^nr_requests="Auto"' "$disk_cfg"
grep -qx 'nr_requests="Auto"' /var/local/emhttp/var.ini
apply writer storage.disk.settings.global.update host '{"nr_requests":"Auto"}'
jq -e '.results[0].evidence.values.nr_requests=="Auto"' receipt.json >/dev/null
cmp -s -- initial.cfg "$disk_cfg"
trap cleanup EXIT
echo 'PASS disk.settings.global.update changed and restored the live timeout, original disk.cfg bytes and stopped array'

# This fixture's QEMU ATA device completes its self-tests immediately. Use
# different types consecutively so a full ring of same-hour log records can
# still demonstrate the new record independently on every execution.
[[ $(lsblk -dnro SERIAL /dev/sda) == DEVDATA1 ]]
for kind in long short; do
    smartctl --json=o -i -c -l selftest /dev/sda >before-smart.json
    jq -e '.serial_number=="DEVDATA1" and .ata_smart_data.capabilities.self_tests_supported and .ata_smart_data.self_test.status.value<240' before-smart.json >/dev/null
    apply smart storage.disk.smart.test.start "disk:$data_id" "$(jq -cn --arg id "$data_id" --arg kind "$kind" '{target:$id,test:$kind}')"
    smartctl --json=o -i -c -l selftest /dev/sda >after-smart.json
    jq -e --arg kind "$kind" --slurpfile before before-smart.json --slurpfile receipt receipt.json '
        .serial_number=="DEVDATA1" and .ata_smart_self_test_log.standard != $before[0].ata_smart_self_test_log.standard
        and (.ata_smart_self_test_log.standard.table[0] | .type.value==(if $kind=="short" then 1 else 2 end) and .status.value==0)
        and $receipt[0].results[0].evidence.values.state=="completed"' after-smart.json >/dev/null
    echo "PASS disk.smart.test.start independently observed a newly completed ATA $kind self-test"
done

# This clean-guest fixture owns the originally absent per-disk settings file.
# Clean up only the exact bytes we produced.
smart_cfg=/boot/config/smart-one.cfg
[[ ! -e $smart_cfg && ! -L $smart_cfg ]]
printf '[%s]\nhotTemp="45"\n' "$data_id" >expected-smart
printf '[%s]\n' "$data_id" >cleared-smart
cleanup_smart() {
    [[ -e $smart_cfg || -L $smart_cfg ]] || return 0
    if [[ -f $smart_cfg && ! -L $smart_cfg ]] && { cmp -s expected-smart "$smart_cfg" || cmp -s cleared-smart "$smart_cfg"; }; then
        rm -- "$smart_cfg"
    else
        echo 'SMART settings changed outside the test; preserve and inspect' >&2
        return 1
    fi
}
trap 'rc=$?; cleanup_smart || rc=1; cleanup; exit "$rc"' EXIT
for value in 45 ''; do
    apply smart storage.disk.smart.settings.update "disk:$data_id" "$(jq -cn --arg id "$data_id" --arg v "$value" '{target:("disk:"+$id),hotTemp:$v}')"
    jq -e --arg v "$value" '.results[0].evidence.values.hotTemp==$v' receipt.json >/dev/null
    php -r '$d=parse_ini_file($argv[1],true,INI_SCANNER_RAW); if (count($d)!==1 || ($d[$argv[2]]["hotTemp"]??"")!==$argv[3]) exit(1);' -- "$smart_cfg" "$data_id" "$value"
done
cleanup_smart
trap cleanup EXIT
echo 'PASS disk.smart.settings.update applied and cleared an unassigned ATA warning threshold'

# Reserve a new empty pool name. The recovery command only touches this new
# pool if every member is still empty and the array remains stopped.
pool_slots() {
    php -r '
    $d=parse_ini_file("/var/local/emhttp/disks.ini",true,INI_SCANNER_RAW);
    if (!$d) exit(1); $n=0; foreach($d as $row) {
      if (!preg_match("/^".preg_quote($argv[1],"/")."([0-9]*)$/D",$row["name"])) continue;
      if ($row["type"]!=="Cache" || $row["device"]!=="" || $row["id"]!=="" || $row["idSb"]!=="") exit(2);
      $n++;
    } echo $n;' -- "$pool"
}
pool_file=/boot/config/pools/$pool.cfg
[[ ! -e $pool_file && $(pool_slots) == 0 ]]
neighbor_slots() {
    php -r '
    $rows=parse_ini_file("/var/local/emhttp/disks.ini",true,INI_SCANNER_RAW);
    $other=[]; foreach($rows as $r) {
        if (preg_match("/^".preg_quote($argv[1],"/")."([0-9]*)$/D",$r["name"])) continue;
        $other[$r["name"]]=[$r["type"],$r["id"],$r["device"],$r["idSb"]??""];
    } ksort($other); echo json_encode($other,JSON_THROW_ON_ERROR);' -- "$pool"
}
neighbor_slots >neighbors
cleanup_pool() {
    local slots
    check_stopped || return 1
    slots=$(pool_slots) || return 1
    if [[ $slots == 2 ]]; then
        emcmd "changeSlots=apply&poolName=$pool&poolSlots=0" >/dev/null
        for i in {1..50}; do [[ $(pool_slots) == 0 ]] && break; sleep .1; done
    fi
    [[ $(pool_slots) == 0 && ! -e $pool_file ]] && neighbor_slots | cmp -s - neighbors
}
trap 'rc=$?; cleanup_pool || rc=1; cleanup; exit "$rc"' EXIT
pool_input=$(jq -cn --arg p "$pool" '{target:$p,members:[],confirm:true}')
apply pool storage.pool.create "pool:$pool" "$(jq -c '.+{slots:2}' <<<"$pool_input")"
[[ $(pool_slots) == 2 && -f $pool_file ]]
neighbor_slots | cmp -s - neighbors
jq -e '.results[0].evidence.values.slots=="2"' receipt.json >/dev/null

# Only use the named scratch ATA disk, with no partitions, holders, mount or
# disk signatures. Observe the kernel sector counters across assignment.
check_blank_data() {
    grep -qx 'fsState="Stopped"' /var/local/emhttp/var.ini
    [[ $(lsblk -dnro SERIAL /dev/sda) == DEVDATA1 ]]
    [[ $(lsblk -nro NAME /dev/sda) == sda && -z $(lsblk -dnro MOUNTPOINT /dev/sda) ]]
    [[ -z $(ls -A /sys/block/sda/holders) && -z $(wipefs --noheadings --output TYPE /dev/sda) ]]
}
data_fingerprint() {
    local blocks
    blocks=$(blockdev --getsz /dev/sda)
    [[ $blocks == 16777216 ]]
    { dd if=/dev/sda bs=512 count=64 status=none; dd if=/dev/sda bs=512 skip=$((blocks-64)) count=64 status=none; } | sha256sum
    awk '{print $5,$7,$12,$14}' /sys/block/sda/stat
}
slot_field() {
    php -r '$rows=array_column(parse_ini_file("/var/local/emhttp/disks.ini",true,INI_SCANNER_RAW),null,"name"); if (!isset($rows[$argv[1]][$argv[2]])) exit(1); echo $rows[$argv[1]][$argv[2]];' -- "$pool" "$1"
}
cleanup_member() {
    # Unassign only this fixture member at its attested serial and slot. Never
    # remove the pool unless all its slots are then independently proven empty.
    check_stopped || return 1
    if [[ $(slot_field id) == "$data_id" && $(slot_field device) == sda && $(slot_field idx) == "$member_slot" ]]; then
        emcmd "changeDevice=apply&slotId.$member_slot=" >/dev/null || return 1
        for i in {1..50}; do [[ $(slot_field id) == '' ]] && break; sleep .1; done
    fi
    cleanup_pool
}
check_blank_data
member_slot=$(slot_field idx)
[[ $member_slot =~ ^[0-9]+$ && $(slot_field id) == '' && $(slot_field device) == '' ]]
data_fingerprint >disk-before
trap 'rc=$?; cleanup_member || rc=1; cleanup; exit "$rc"' EXIT
member_input=$(jq -c --arg id "$data_id" '.+{disk:$id,members:[$id],slot:1}' <<<"$pool_input")
member_targets="disk:$data_id,pool:$pool"
apply member storage.pool.disk.assign "$member_targets" "$member_input"
[[ $(slot_field id) == "$data_id" && $(slot_field device) == sda && $(slot_field idx) == "$member_slot" ]]
neighbor_slots | cmp -s - neighbors
check_blank_data
data_fingerprint | cmp -s - disk-before
echo 'PASS pool.disk.assign selected the unassigned scratch ATA serial without media writes'
original_comment=$(slot_field comment)
[[ -z $original_comment ]]
for value in 'scratch pool' "$original_comment"; do
    input=$(jq -cn --arg p "$pool" --arg id "$data_id" --arg v "$value" '{pool:$p,target:$id,members:[$id],comment:$v}')
    apply member storage.disk.settings.update "$member_targets" "$input"
    [[ $(slot_field comment) == "$value" ]]
    php -r '$v=parse_ini_file($argv[1],false,INI_SCANNER_RAW); exit(($v["diskComment"]??null)===$argv[2]?0:1);' -- "$pool_file" "$value"
done
echo 'PASS disk.settings.update changed and restored a test pool comment on the same serial and persisted pool'
apply member storage.pool.disk.unassign "$member_targets" "$member_input"
[[ $(pool_slots) == 2 ]]
neighbor_slots | cmp -s - neighbors
check_blank_data
data_fingerprint | cmp -s - disk-before
trap 'rc=$?; cleanup_pool || rc=1; cleanup; exit "$rc"' EXIT
echo 'PASS pool.disk.unassign restored the empty slot, signatures, sector counters and boundary bytes'
apply pool storage.pool.remove "pool:$pool" "$pool_input"
[[ $(pool_slots) == 0 && ! -e $pool_file ]]
jq -e '.results[0].evidence.values.slots=="0"' receipt.json >/dev/null
cleanup_pool
trap cleanup EXIT
echo 'PASS pool.create and pool.remove verified two empty guest pool slots, disk assignments and persistence'

# Exercise the existing empty parity slot while the scratch guest is stopped.
# The native array is never started and the test owns no array lifecycle token.
parity_field() {
    php -r '$d=array_column(parse_ini_file("/var/local/emhttp/disks.ini",true,INI_SCANNER_RAW),null,"name"); $r=$d["parity"]??[]; if (($r["idx"]??"")!=="0" || ($r["type"]??"")!=="Parity") exit(1); if (!isset($r[$argv[1]])) exit(1); echo $r[$argv[1]];' -- "$1"
}
array_slot_offline() {
    # emhttp reports ERROR:NO_DATA_DISKS when parity is the sole assigned md
    # member. The filesystem stays stopped throughout this selector operation.
    grep -qx 'fsState="Stopped"' /var/local/emhttp/var.ini &&
        grep -Eq '^mdState="(STOPPED|ERROR:NO_DATA_DISKS)"$' /var/local/emhttp/var.ini &&
        mdcmd status | awk -F= '$1=="mdState" && ($2=="STOPPED" || $2=="ERROR:NO_DATA_DISKS") {ok=1} END {exit !ok}'
}
recover_parity_slot() {
    array_slot_offline || return 1
    if [[ $(parity_field id) == "$data_id" && $(parity_field device) == sda ]]; then
        emcmd 'changeDevice=apply&slotId.0=' >/dev/null || return 1
        for i in {1..50}; do [[ $(parity_field id) == '' ]] && break; sleep .1; done
    fi
    [[ -z $(parity_field id) && -z $(parity_field device) ]] && cmp -s "$disk_cfg" initial.cfg
}
check_blank_data
[[ -z $(parity_field id) && -z $(parity_field idSb) && -z $(parity_field device) ]]
[[ -z $(ls -A /sys/block/sda/holders) ]]
[[ $(setting "$disk_cfg") == "$original" ]]
data_fingerprint >disk-before-parity
trap 'rc=$?; recover_parity_slot || rc=1; cleanup; exit "$rc"' EXIT
slot_input=$(jq -cn --arg id "$data_id" '{target:$id,members:[$id],slot:"parity",confirm:true}')
for verb in assign unassign; do
    apply array_slot "storage.disk.slot.$verb" "disk:$data_id,slot:parity" "$slot_input"
    if [[ $verb == assign ]]; then
        [[ $(parity_field id) == "$data_id" && $(parity_field device) == sda ]]
        php -r '$c=parse_ini_file($argv[1],false,INI_SCANNER_RAW); exit(($c["diskIdSlot.0"]??null)===$argv[2]?0:1);' -- "$disk_cfg" "$data_id"
    else
        [[ -z $(parity_field id) && -z $(parity_field device) ]]
        cmp -s "$disk_cfg" initial.cfg
        neighbor_slots | cmp -s - neighbors
    fi
    array_slot_offline
    check_blank_data
    data_fingerprint | cmp -s - disk-before-parity
done
check_stopped
trap cleanup EXIT
echo 'PASS disk.slot.assign and disk.slot.unassign restored the parity selector, all original disk.cfg bytes and unchanged target sectors'

# Reject unavailable native preconditions during plan generation. Inspect the
# authenticated backend error to distinguish a real rejection from bad input.
printf 'header = "Authorization: Bearer ' >planner.curl
tr -d '\r\n' <planner >>planner.curl
printf '"\n' >>planner.curl
denied_plan() {
    local action=$1 input=$2 response
    response=$(curl -sS --cacert "$SSL_CERT_FILE" --config planner.curl \
        --json "$(jq -cn --arg a "${action##*.}" --argjson input "$input" '{action:$a,input:$input}')" \
        -o denial.json -w '%{http_code}' "$server/api/v2/workflows/${action%.*}/plans")
    [[ $response == 502 ]] && jq -e '.code=="backend"' denial.json >/dev/null || { echo "unexpected $action plan response ($response)" >&2; return 1; }
    printf 'PASS %s native precondition denied before dispatch\n' "$action"
}
# An already stopped array should produce a verifiable idempotent stop receipt.
# Only attempt a start preflight when the native WebGUI reports a registration
# error and no data or pool members are assigned on this isolated machine.
check_stopped
apply planner storage.array.stop host '{}'
jq -e '.results[0].evidence.ref=="STOPPED"' receipt.json >/dev/null
check_stopped
echo 'PASS idempotent array.stop, native emhttp and mdcmd still report stopped'
if grep -qx 'configValid="error"' /var/local/emhttp/var.ini; then
    php -r '
    $rows=parse_ini_file("/var/local/emhttp/disks.ini",true,INI_SCANNER_RAW);
    if (!is_array($rows) || !$rows) exit(1);
    foreach ($rows as $r) {
      $name=$r["name"]??"";
      if (!in_array($r["type"],["Data","Parity","Cache"],true) || $name==="boot" && ($r["bootPool"]??"")==="dedicated") continue;
      if (($r["id"]??"")!=="" || ($r["idSb"]??"")!=="") exit(1);
    }'
    denied_plan storage.array.start '{}'
    denied_plan storage.array.maintenance_mode.start '{"confirm":true,"members":[]}'
    check_stopped
fi
for verb in start stop pause resume; do denied_plan "storage.parity.$verb" '{}'; done
target=$(jq -cn --arg id "$data_id" '{target:$id}')
denied_plan storage.disk.smart.test.abort "$target"
denied_plan storage.disk.settings.update "$(jq -c '.+{comment:"scratch"}' <<<"$target")"
members=$(jq -c '.+{members:[.target],confirm:true}' <<<"$target")
for verb in format clear rebuild.start rebuild.cancel; do denied_plan "storage.disk.$verb" "$members"; done
denied_plan storage.disk.slot.unassign "$(jq -c '.+{slot:"parity"}' <<<"$members")"
denied_plan storage.pool.erase "$pool_input"
denied_plan storage.pool.disk.unassign "$(jq -c --arg id "$data_id" '.+{slot:1,disk:$id,members:[$id]}' <<<"$pool_input")"
check_stopped
echo 'STORAGE_STOPPED_ACCEPTANCE_PASS'
