#!/bin/bash
# Helpers shared by both stages of the installed CLIDATA2 test.
# Get kernel names from the complete attested inventory. Ignore only loop
# devices and zram. Any extra device (including USB storage) fails the check.
inventory() {
    lsblk -b -d -J -o NAME,TYPE,SERIAL,SIZE,RO,TRAN,MAJ:MIN |
        jq -ce '
          [.blockdevices[]|select((.type=="loop" or (.type=="disk" and (.name|test("^zram[0-9]+$"))))|not)] |
          if (length==6 and all(.[]; .type=="disk" and (.ro==false or .ro==0) and .tran!="usb"
                 and (.name|test("^(sd[a-z]+|vd[a-z]+|nvme[0-9]+n[1-9][0-9]*)$")) and (.["maj:min"]|test("^[0-9]+:[0-9]+$")))
                 and ((map({key:.serial,value:(.size|tonumber)})|from_entries)==
                 {DEVBOOT1:8589934592,DEVDATA1:8589934592,CLIDATA2:2147483648,
                  CLIPARITY1:8589934592,CLIPOOL1:2147483648,CLIPOOL2:2147483648}))
          then sort_by(.serial) else error("unexpected physical inventory") end'
}
capture_devices() {
    inventory >disks.json
    jq -e 'any(.[];.name=="nvme0n1" and .serial=="DEVBOOT1") and any(.[];.name=="sda" and .serial=="DEVDATA1")' disks.json >/dev/null
    while IFS=$'\t' read -r serial name; do
        seq=$(cat "/sys/class/block/$name/diskseq")
        [[ $seq =~ ^[1-9][0-9]*$ ]]
        printf '%s\t%s\t%s\n' "$serial" "$name" "$seq"
    done < <(jq -r '.[]|[.serial,.name]|@tsv' disks.json) >diskseq
    node=$(jq -er '.[]|select(.serial=="CLIDATA2")|.name' disks.json)
    device=/dev/$node
    devno=$(cat "/sys/class/block/$node/dev")
    [[ $devno == "$(jq -er '.[]|select(.serial=="CLIDATA2")|.["maj:min"]' disks.json)" ]]
}
attest_physical() {
    inventory | cmp -s - disks.json || return 1
    local serial name seq
    while IFS=$'\t' read -r serial name seq; do [[ $(cat "/sys/class/block/$name/diskseq") == "$seq" ]] || return 1; done <diskseq
    [[ $(cat "/sys/class/block/$node/dev") == "$devno" ]] || return 1
    grep -qx 'fsState="Stopped"' /var/local/emhttp/var.ini || return 1
    if ! grep -Eq '^mdState="(STOPPED|NEW_ARRAY)"$' /var/local/emhttp/var.ini; then
        # Exposing three stock slots on an empty array gives emhttp the UI
        # status ERROR:NO_DEVICES. Its kernel md state remains STOPPED. This
        # branch is for slot configuration only, never signature writes.
        [[ ${1:-} == slot ]] && grep -qx 'mdState="ERROR:NO_DEVICES"' /var/local/emhttp/var.ini &&
            grep -qx 'mdNumDisks="0"' /var/local/emhttp/var.ini &&
            mdcmd status | awk -F= '$1=="mdState" && $2=="STOPPED" {ok=1} END {exit !ok}' || return 1
    fi
    mdcmd status | awk -F= '$1=="mdState" && ($2=="STOPPED"||$2=="NEW_ARRAY") {ok=1} END {exit !ok}' || return 1
    [[ -z $(ls -A "/sys/class/block/$node/holders") && $(lsblk -nrpo NAME "$device") == "$device" ]] || return 1
    [[ -z $(lsblk -dnro MOUNTPOINTS "$device") ]] || return 1
    awk -v dev="$devno" '$3==dev {bad=1} END {exit bad}' /proc/self/mountinfo || return 1
    local path type rest target_rdev
    target_rdev=$(stat -Lc '%t:%T' "$device") || return 1
    while read -r path type rest; do
        [[ $path != Filename ]] || continue
        [[ $type == file ]] && continue
        [[ $type == partition && -b $path && $(stat -Lc '%t:%T' "$path") != "$target_rdev" ]] || return 1
    done </proc/swaps
    [[ $(blockdev --getsize64 "$device") == 2147483648 && $(blockdev --getro "$device") == 0 ]] || return 1
}
neighbor_state() {
    local serial name seq sectors
    while IFS=$'\t' read -r serial name seq; do
        [[ $serial != CLIDATA2 ]] || continue
        # Live OS writes to its boot volume independently. Compare its disk
        # topology/configuration, and require zero write/discard deltas on
        # every non-boot neighboring test drive.
        if [[ $serial != DEVBOOT1 ]]; then
            sectors=$(awk 'NF>=14 {print $5,$7,$12,$14; ok=1} END{exit !ok}' "/sys/class/block/$name/stat") || return 1
            printf '%s %s\n' "$serial" "$sectors"
        fi
        lsblk -nro NAME,TYPE,SIZE,FSTYPE,PARTUUID "/dev/$name" || return 1
    done <diskseq
    php -r '$rows=parse_ini_file("/var/local/emhttp/disks.ini",true,INI_SCANNER_RAW); $v=[]; foreach ($rows as $r) $v[$r["name"]]=[$r["type"],$r["idx"],$r["id"],$r["device"],$r["idSb"]??""]; ksort($v); echo json_encode($v,JSON_THROW_ON_ERROR),"\n";' || return 1
    local cfg
    for cfg in /boot/config/ident.cfg /boot/config/disk.cfg /boot/config/super.dat /boot/config/super.old /boot/config/pools/*.cfg; do
        if [[ -f $cfg ]]; then sha256sum "$cfg" || return 1; else printf 'absent %s\n' "$cfg"; fi
    done
}
