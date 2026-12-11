#!/bin/bash
# Exercise owner-only file publication on a private volume with two FAT mount masks.
set -euo pipefail
umask 077
[[ ${UNRAID_SETTINGS_FAT_E2E:-} == 1 && $EUID == 0 && -x ${TEST_DISK_BINARY:?} ]]
grep -qx 'version="7.4.1"' /etc/unraid-version
[[ $(lsblk -dnro SERIAL /dev/nvme0n1) == DEVBOOT1 && $(lsblk -dnro SERIAL /dev/sda) == DEVDATA1 ]]
if [[ ${1:-} != inside ]]; then
    exec unshare --mount --propagation private bash "$0" inside
fi
work=$(mktemp -d /var/tmp/settings-fat.XXXXXXXX)
cleanup() {
    if mountpoint -q "$work/mnt"; then umount "$work/mnt" || return 1; fi
    rm -rf -- "$work"
}
trap 'rc=$?; cleanup || rc=1; exit "$rc"' EXIT
mkdir "$work/mnt"
truncate -s 80M "$work/image"
mkfs.fat -F 32 "$work/image" >/dev/null
for mask in 000 077; do
    mount -t vfat -o "loop,nodev,nosuid,noexec,quiet,umask=$mask" "$work/image" "$work/mnt"
    device=$(findmnt -nro SOURCE -M "$work/mnt")
    [[ $device =~ ^/dev/loop[0-9]+$ && $(losetup -nO BACK-FILE "$device" | xargs) == "$work/image" ]]
    UNRAID_TEST_FAT_MOUNT="$work/mnt" UNRAID_TEST_FAT_UMASK="$mask" "$TEST_DISK_BINARY" -test.run '^TestWriteOwnedFATPermissions$' -test.v
    umount "$work/mnt"
    echo "PASS FAT32 owner-only publication with mount mask $mask"
done
