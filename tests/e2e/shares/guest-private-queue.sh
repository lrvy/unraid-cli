#!/bin/bash
# Keep the stock nchan worker, its shared files and its loopback endpoint
# private to this invocation while using the installed WebGUI and real kernel.
set -euo pipefail
umask 077
guard() {
    [[ $EUID == 0 && $(uname -m) == x86_64 ]]
    grep -qx 'version="7.4.1"' /etc/unraid-version
    [[ $(lsblk -ndo SERIAL /dev/nvme0n1 | xargs) == DEVBOOT1 && $(lsblk -ndo SERIAL /dev/sda | xargs) == DEVDATA1 ]]
}
guard
if [[ ${1-} == --mkdir-only || ${1-} == --managed-mkdir ]]; then
    inside=inside-mkdir
    if [[ $1 == --managed-mkdir ]]; then
        [[ -f ./guest-managed-mkdir.sh ]]
        inside=inside-managed-mkdir
    fi
    [[ $# == 1 && $(stat -c '%u:%a' .) == 0:700 && -x ./unraid-agent-queued-mkdir && -x ./unraid-cli ]]
    stopped() {
        grep -qx 'mdState="STOPPED"' /var/local/emhttp/var.ini
        grep -qx 'fsState="Stopped"' /var/local/emhttp/var.ini
        for id in cli-e2e-acl-a cli-e2e-acl-b; do
            for slot in /mnt/user /mnt/cache; do [[ ! -e "$slot/$id" && ! -L "$slot/$id" ]]; done
        done
    }
    stopped
    before=$(sha256sum /boot/config/share.cfg)
    launched=$(cat /proc/sys/kernel/random/boot_id)
    worker_status=0
    unshare --mount --net --pid --fork --mount-proc --propagation private bash "$0" "$inside" \
        "$(readlink /proc/self/ns/mnt)" "$(readlink /proc/self/ns/net)" "$(readlink /proc/self/ns/pid)" || worker_status=$?
    guard
    stopped
    [[ $(sha256sum /boot/config/share.cfg) == "$before" && $(cat /proc/sys/kernel/random/boot_id) == "$launched" ]]
    echo 'PASS outer guest remained stopped on the same boot; share.cfg unchanged and both test shares absent'
    exit "$worker_status"
fi
if [[ $# == 0 ]]; then
    [[ $(stat -c '%u:%a' .) == 0:700 && -x ./unraid-agent && -x ./unraid-cli ]]
    before=$(sha256sum /boot/config/share.cfg)
    unshare --mount --net --pid --fork --mount-proc --propagation private bash "$0" inside \
        "$(readlink /proc/self/ns/mnt)" "$(readlink /proc/self/ns/net)" "$(readlink /proc/self/ns/pid)"
    [[ $(sha256sum /boot/config/share.cfg) == "$before" ]]
    echo 'PASS private queue namespace exited; outer share.cfg hash unchanged'
    exit 0
fi
[[ $# == 4 && ( $1 == inside || $1 == inside-mkdir || $1 == inside-managed-mkdir ) && $$ == 1 ]]
[[ $(readlink /proc/self/ns/mnt) != "$2" && $(readlink /proc/self/ns/net) != "$3" && $(readlink /proc/self/ns/pid) != "$4" ]]
ip link set lo up
[[ $(ip -o link show up | awk -F': ' '{print $2}') == lo && -z $(ip route show default) ]]
mount -t tmpfs -o mode=0755,nosuid,nodev tmpfs /var/tmp
for dir in /run /boot /var/local/emhttp; do
    mount --bind "$dir" "$dir"
    mount -o remount,bind,ro,nosuid,nodev "$dir"
done
for ctl in /run/nginx.socket /usr/local/sbin/emcmd /usr/local/sbin/mdcmd /etc/rc.d/rc.nginx /dev/log; do
    if [[ -e $ctl ]]; then mount --bind /dev/null "$ctl"; fi
done
[[ $(stat -f -c %T /var/tmp) == tmpfs && ! -S /run/nginx.socket ]]
[[ ! -x /usr/local/sbin/emcmd && ! -x /usr/local/sbin/mdcmd ]]
if [[ $1 == inside-mkdir || $1 == inside-managed-mkdir ]]; then
    source ./guest-queued-mkdir.sh
    exit 0
fi
bash ./guest-stopped.sh --queue-only
for f in /var/tmp/file.manager.{active,jobs,pid,status,error} /var/tmp/.unraid-cli-search; do [[ ! -e $f ]]; done
[[ -z $(ss -Hln sport = :19446) ]]
echo 'PASS worker stream, jobs and anchor cleanup verified inside the isolated namespace'
