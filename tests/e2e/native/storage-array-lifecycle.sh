#!/bin/bash
# Exercise a preconfigured single-data-disk array on the licensed development VM.
set -euo pipefail
umask 077
[[ ${UNRAID_ARRAY_LIFECYCLE_E2E:-} == 1 && $EUID == 0 ]]
: "${UNRAID_NATIVE_CLI:?}" "${UNRAID_NATIVE_URL:?}" "${UNRAID_NATIVE_TOKEN_FILE:?}" "${SSL_CERT_FILE:?}"
[[ $UNRAID_NATIVE_URL =~ ^https://127\.0\.0\.1:[0-9]+$ && -f $UNRAID_NATIVE_TOKEN_FILE && -f $SSL_CERT_FILE ]]
# Identity of the disposable guest; defaults match the original lab image.
BOOT_DISK=${TEST_BOOT_DISK:-/dev/nvme0n1}
BOOT_SERIAL=${TEST_BOOT_SERIAL:-DEVBOOT1}
SPARE_DISK=${TEST_SPARE_DISK-/dev/sda}
SPARE_SERIAL=${TEST_SPARE_SERIAL:-DEVDATA1}
ARRAY_DISK=${TEST_ARRAY_DISK:-/dev/sdc}
ARRAY_SERIAL=${TEST_ARRAY_SERIAL:-CLIDATA2}
grep -qx 'version="7.4.1"' /etc/unraid-version
[[ $(uname -r) == *-Unraid && $(findmnt -no SOURCE -T /boot) == flash/boot ]]
[[ $(lsblk -dnro SERIAL "$BOOT_DISK") == "$BOOT_SERIAL" ]]
if [[ -n $SPARE_DISK ]]; then
    [[ $(lsblk -dnro SERIAL "$SPARE_DISK") == "$SPARE_SERIAL" ]]
fi
[[ $(lsblk -dnro SERIAL "$ARRAY_DISK") == "$ARRAY_SERIAL" ]]
cli() { "$UNRAID_NATIVE_CLI" --json --server "$UNRAID_NATIVE_URL" --token-file "$UNRAID_NATIVE_TOKEN_FILE" "$@"; }
# Verify no additional array or pool member can be brought online by a host grant.
members() {
    BOOT_DEV=$(basename "$BOOT_DISK") ARRAY_DEV=$(basename "$ARRAY_DISK") ARRAY_SERIAL=$ARRAY_SERIAL php -r '
    $rows=parse_ini_file("/var/local/emhttp/disks.ini",true,INI_SCANNER_RAW);
    if (!is_array($rows) || !$rows) exit(1);
    $named=array_column($rows,null,"name");
    if (count($named)!==count($rows)) exit(1);
    $rows=$named;
    if (($rows["boot"]["bootPool"]??"")!=="dedicated" ||
        $rows["boot"]["device"]!==getenv("BOOT_DEV") || $rows["flash"]["id"]!==$rows["boot"]["id"]) exit(1);
    $disk=$rows["disk1"]??[];
    if (($disk["type"]??"")!=="Data" || $disk["device"]!==getenv("ARRAY_DEV") || !str_ends_with($disk["id"],"_".getenv("ARRAY_SERIAL")) ||
        $disk["idSb"]!==$disk["id"] || $disk["status"]!=="DISK_OK" || $disk["fsType"]!=="xfs") exit(1);
    foreach ($rows as $name=>$r) {
        if (in_array($name,["boot","flash","disk1"],true)) continue;
        if (($r["id"]??"")!=="" || ($r["idSb"]??"")!=="" || ($r["device"]??"")!=="") exit(1);
    }
    echo json_encode([$disk["id"]],JSON_THROW_ON_ERROR);'
}
array_state() {
    grep -Fxq "mdState=\"$1\"" /var/local/emhttp/var.ini &&
    grep -Fxq "fsState=\"$2\"" /var/local/emhttp/var.ini &&
    mdcmd status | awk -F= -v want="$1" '$1=="mdState" && $2==want {ok=1} END {exit !ok}'
}
slots=$(members)
array_state STOPPED Stopped
grep -Fxq 'configValid="yes"' /var/local/emhttp/var.ini
grep -Fxq 'sbClean="yes"' /var/local/emhttp/var.ini
[[ -z $(findmnt -rn -M /mnt/disk1) ]]
work=$(mktemp -d /var/tmp/array-lifecycle.XXXXXXXX)
cd "$work"
entered=0
cleanup() {
    local rc=$?
    trap - EXIT
    if (( entered )); then
        for (( i=0; i<45; i++ )); do
            if array_state STOPPED Stopped || array_state STARTED Started; then break; fi
            sleep 1
        done
        if [[ $(members) == "$slots" ]] && array_state STARTED Started; then
            cli call storage.array.stop --input '{}' --apply >cleanup.json 2>cleanup.request || rc=1
        fi
        array_state STOPPED Stopped || rc=1
    fi
    cd /
    if (( rc == 0 )); then
        rm -rf -- "$work"
    else
        echo "Array lifecycle evidence preserved in $work" >&2
    fi
    exit "$rc"
}
trap cleanup EXIT
apply() {
    local action=$1 input=$2
    [[ $(members) == "$slots" ]]
    cli call "$action" --input "$input" --apply >receipt.json 2>request
    local id
    id=$(cat request)
    jq -e --arg a "$action" --arg id "$id" '.action==$a and .request_id==$id and .status=="succeeded" and
        (.results|length)>0 and all(.results[]; .status=="succeeded" and (.evidence.ref|length)>0)' receipt.json >/dev/null
    case "$action" in
        storage.array.start|storage.array.stop)
            local expected=STOPPED
            [[ $action != storage.array.start ]] || expected=STARTED
            jq -e --arg want "$expected" '.targets==["host"] and (.results|length)==1 and
                .results[0].target=="host" and .results[0].evidence.ref==$want' receipt.json >/dev/null
            ;;
        storage.array.maintenance_mode.start)
            jq -e --argjson ids "$slots" '
                (.targets|sort)==((["host"]+($ids|map("disk:"+.)))|sort) and
                ([.results[].target]|sort)==(.targets|sort) and
                all(.results[]; .evidence.values.start_mode=="Maintenance" and .evidence.values.members==($ids|join(",")))
            ' receipt.json >/dev/null
            ;;
    esac
    cli run lookup "$id" >lookup.json
    jq -S . lookup.json >lookup.sorted
    jq -S . receipt.json | cmp -s - lookup.sorted
}
entered=1
apply storage.array.start '{}'
array_state STARTED Started
grep -qx 'startMode="Normal"' /var/local/emhttp/var.ini
[[ $(findmnt -nro FSTYPE -M /mnt/disk1) == xfs && $(findmnt -nro SOURCE -M /mnt/disk1) == /dev/md1p1 ]]
echo 'PASS normal array start, native emhttp, md driver and disk1 XFS mount'
apply storage.array.stop '{}'
array_state STOPPED Stopped
[[ -z $(findmnt -rn -M /mnt/disk1) ]]
echo 'PASS stop, native emhttp and md driver, disk1 unmounted'
apply storage.array.maintenance_mode.start "$(jq -cn --argjson ids "$slots" '{confirm:true,members:$ids}')"
array_state STARTED Started
grep -qx 'startMode="Maintenance"' /var/local/emhttp/var.ini
[[ -z $(findmnt -rn -M /mnt/disk1) && $(findmnt -no SOURCE -T /boot) == flash/boot ]]
echo 'PASS maintenance mode, disk1 unmounted and dedicated boot still mounted'
apply storage.array.stop '{}'
array_state STOPPED Stopped
[[ $(members) == "$slots" && -z $(findmnt -rn -M /mnt/disk1) ]]
entered=0
echo 'ARRAY_LIFECYCLE_PASS'
