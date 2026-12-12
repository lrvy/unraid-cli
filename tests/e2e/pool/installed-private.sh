#!/bin/bash
# Exercise Btrfs using regular-file images and an isolated emhttp mapping.
set -euo pipefail
umask 077
[[ ${UNRAID_INSTALLED_POOL_E2E:-} == 1 && $EUID == 0 ]]
grep -qx 'version="7.4.1"' /etc/unraid-version
grep -q -- '-Unraid$' /proc/sys/kernel/osrelease
[[ $(lsblk -dnro SERIAL /dev/nvme0n1) == DEVBOOT1 && $(lsblk -dnro SERIAL /dev/sda) == DEVDATA1 ]]
grep -qx 'mdState="STOPPED"' /var/local/emhttp/var.ini
[[ -x $TEST_AGENT && -x $TEST_CLI && -x $POOL_TEST ]]
if [[ ${1:-} != inside ]]; then
    export POOL_SCRATCH=$(mktemp -d /var/tmp/unraid-btrfs.XXXXXXXX)
    test -d "$POOL_SCRATCH"
    export OUTER_POOL_MOUNT_NS=$(readlink /proc/self/ns/mnt)
    host_cron_inputs() {
        for path in /etc/cron.d/root /boot/config/plugins/dynamix/dynamix.cfg /boot/config/plugins/dynamix/{balance,scrub}_pooltest.cron /var/log/plugins/pool-e2e-sibling.plg /boot/config/plugins/pool-e2e-sibling/sibling.cron; do
            if [[ -f $path ]]; then sha256sum "$path"; else printf 'absent %s\n' "$path"; fi
        done
    }
    finish_outer() {
        local status=$? member bindings
        trap - EXIT
        # Even a failed inner process may have set up a loop mapping. Keep
        # backing files available until the kernel confirms both detached.
        for member in a b; do
            if [[ -f $POOL_SCRATCH/$member.img ]]; then
                if ! bindings=$(losetup -j "$POOL_SCRATCH/$member.img") || [[ -n $bindings ]]; then
                    echo "Loop mapping needs inspection. Retaining $POOL_SCRATCH" >&2
                    exit 1
                fi
            fi
        done
        if [[ -e $POOL_SCRATCH/cron.before ]]; then
            host_cron_inputs | cmp -s - "$POOL_SCRATCH/cron.before" || status=1
        fi
        grep -qx 'mdState="STOPPED"' /var/local/emhttp/var.ini || status=1
        rm -rf -- "$POOL_SCRATCH"
        exit "$status"
    }
    trap finish_outer EXIT
    host_cron_inputs >"$POOL_SCRATCH/cron.before"
    /usr/bin/unshare --mount --net --pid --fork --mount-proc --propagation private /bin/bash "$0" inside
    exit 0
fi
[[ $$ == 1 && $(readlink /proc/self/ns/mnt) != "$OUTER_POOL_MOUNT_NS" ]]
ip link set lo up
cd "$POOL_SCRATCH"
mount -t tmpfs tmpfs /mnt
mount -t tmpfs tmpfs /var/local/emhttp
mount -t tmpfs tmpfs /var/lib
for path in /boot/config/plugins /var/log/plugins /etc/cron.d; do
    mount -t tmpfs -o mode=0700 pool-schedule-fixture "$path"
done
mkdir -p /var/lib/btrfs /mnt/pooltest
for member in a b; do
    ( set -C; : > "$member.img" )
    truncate -s 512M "$member.img"
done
# mkfs receives only the two newly created regular files.
mkfs.btrfs -q -d single -m single a.img b.img
POOL_LOOP_A=
POOL_LOOP_B=
cleanup() {
    local status=$? member disk
    trap - EXIT
    if mountpoint -q /mnt/pooltest; then umount /mnt/pooltest || exit 1; fi
    for member in a b; do
        if [[ $member == a ]]; then disk=$POOL_LOOP_A; else disk=$POOL_LOOP_B; fi
        [[ -n $disk ]] || continue
        if [[ $(cat "/sys/class/block/${disk##*/}/loop/backing_file") != "$POOL_SCRATCH/$member.img" ]]; then
            echo "Unexpected loop backing file during cleanup" >&2
            status=1; continue
        fi
        btrfs device scan --forget "$disk" >/dev/null || status=1
        losetup -d "$disk" || status=1
    done
    exit "$status"
}
trap cleanup EXIT
POOL_LOOP_A=$(losetup -f --show a.img)
POOL_LOOP_B=$(losetup -f --show b.img)
export POOL_LOOP_A POOL_LOOP_B
[[ $(cat "/sys/class/block/${POOL_LOOP_A##*/}/loop/backing_file") == "$POOL_SCRATCH/a.img" ]]
[[ $(cat "/sys/class/block/${POOL_LOOP_B##*/}/loop/backing_file") == "$POOL_SCRATCH/b.img" ]]
mount -t btrfs -o "device=$POOL_LOOP_B" "$POOL_LOOP_A" /mnt/pooltest
php -r '$p=""; for ($i=0;$i<251;$i++) $p.=chr(($i*31+17)%251); $p=str_repeat($p,1024); $f=fopen("/mnt/pooltest/fixture.bin","xb"); for ($size=32<<20;$size>0;$size-=$n) { $n=min($size,strlen($p)); if(fwrite($f,substr($p,0,$n))!==$n) exit(1); } if (!fsync($f)) exit(2);'
cat >/var/local/emhttp/disks.ini <<MAPPING
[pooltest]
type=Cache
id=pool-e2e-a
device=${POOL_LOOP_A##*/}
fsStatus=Mounted
fsMountpoint=/mnt/pooltest
fsType=btrfs
[pooltest2]
type=Cache
id=pool-e2e-b
device=${POOL_LOOP_B##*/}
MAPPING
"$POOL_TEST" -test.v -test.run '^TestInstalledBtrfs$' -test.timeout=5m
