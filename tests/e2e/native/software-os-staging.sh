#!/bin/bash
# Exercise native staging in a disposable clone of an existing 7.4.0 boot
# snapshot while the designated 7.4.1 guest continues running.
set +x
set -Eeuo pipefail
umask 077
stage=identity
trap 'echo "FAIL OS staging at $stage (line $LINENO)" >&2' ERR
digest() { sha256sum "$1" | cut -d' ' -f1; }
if [[ $# == 0 ]]; then
    : "${TEST_BOOT_DISK:?}" "${TEST_DATA_DISK:?}" "${TEST_BOOT_SERIAL:?}" "${TEST_DATA_SERIAL:?}" "${TEST_BOOT_SNAPSHOT:?}"
    : "${TEST_AGENT:?}" "${TEST_CLI:?}" "${TEST_OS_ZIP:?}" "${TEST_OS_OLD_PLG:?}" "${TEST_OS_NEW_PLG:?}" "${TEST_OS_MD5:?}"
    [[ $EUID == 0 && -b $TEST_BOOT_DISK && -b $TEST_DATA_DISK && ! $TEST_BOOT_DISK -ef $TEST_DATA_DISK ]]
    [[ $(lsblk -ndo SERIAL "$TEST_BOOT_DISK" | xargs) == "$TEST_BOOT_SERIAL" ]]
    [[ $(lsblk -ndo SERIAL "$TEST_DATA_DISK" | xargs) == "$TEST_DATA_SERIAL" ]]
    grep -qx 'version="7.4.1"' /etc/unraid-version
    grep -qx 'mdState="STOPPED"' /var/local/emhttp/var.ini
    grep -qx 'fsState="Stopped"' /var/local/emhttp/var.ini
    [[ $(uname -r) == 6.18.64-Unraid && $(findmnt -n -o FSTYPE /boot) == zfs ]]
    src=$(findmnt -n -o SOURCE /boot)
    [[ $TEST_BOOT_SNAPSHOT == "$src@"* && $(zfs get -Hp -o value type "$TEST_BOOT_SNAPSHOT") == snapshot ]]
    [[ $(zfs get -Hp -o value available "$src") -gt 1800000000 ]]
    [[ $(digest "$TEST_OS_ZIP") == 3372cf69676d28c31e9e92e2d6f9ebfe51b8fdabfe23d965a059a090a516c3b7 ]]
    [[ $(digest "$TEST_OS_NEW_PLG") == 02f501317cf2d1549ac926a1b6c0440f84dfd3a3c8dbf1d1afaeff8e04fdf2ff ]]
    [[ $(digest "$TEST_OS_OLD_PLG") == a3b3ad86e47fc1161ef291ba54b17405c37c919654c60bbed0e8ed23c0345f3a ]]
    [[ $(digest "$TEST_OS_MD5") == abfe654a5ec1322af44ee3fc943fd4b518f2e937d116c34e395d7f619e02a905 ]]
    active_boot_hashes() { (cd /boot && sha256sum bzimage bzroot bzroot-gui bzmodules bzfirmware changes.txt); }
    initial=$(active_boot_hashes)
    bootid=$(cat /proc/sys/kernel/random/boot_id)
    params=$(mktemp -d /var/tmp/unraid-os-e2e.XXXXXXXX)
    clone="${src%/*}/unraid-cli-os-test-${params##*.}"
    owner=$(cat /proc/sys/kernel/random/uuid)
    cleanup_clone() {
        if zfs list -H "$clone" >/dev/null 2>&1; then
            [[ $(zfs get -Hp -o value origin "$clone") == "$TEST_BOOT_SNAPSHOT" ]] || return 1
            [[ $(zfs get -Hp -o value org.unraid-cli:test-owner "$clone") == "$owner" ]] || return 1
            zfs destroy "$clone" || return 1
        fi
        rmdir -- "$params"
    }
    trap cleanup_clone EXIT
    trap 'exit 130' INT
    trap 'exit 143' TERM
    trap 'exit 129' HUP
    zfs clone -o mountpoint=legacy -o canmount=noauto -o "org.unraid-cli:test-owner=$owner" "$TEST_BOOT_SNAPSHOT" "$clone"
    exec 7</proc/self/ns/net 8</proc/self/ns/mnt
    unshare --mount --net --pid --fork --mount-proc --kill-child=KILL --propagation private \
        /bin/bash "$(realpath "$0")" --mount "$params" "$clone"
    [[ $(findmnt -n -o SOURCE /boot) == "$src" && $(active_boot_hashes) == "$initial" ]]
    [[ $(cat /proc/sys/kernel/random/boot_id) == "$bootid" ]]
    grep -qx 'version="7.4.1"' /etc/unraid-version
    cleanup_clone
    trap - EXIT
    if zfs list -H "$clone" >/dev/null 2>&1; then exit 1; fi
    echo 'PASS active boot images and kernel boot ID unchanged; disposable clone destroyed'
    echo SOFTWARE_OS_STAGING_PASS
    exit
fi
[[ $$ == 1 ]]
if [[ $1 == --mount ]]; then
    [[ $# == 3 && $2 == /var/tmp/unraid-os-e2e.* && $3 == */unraid-cli-os-test-* ]]
    [[ $(readlink /proc/self/ns/net) != "$(readlink /proc/self/fd/7)" && $(readlink /proc/self/ns/mnt) != "$(readlink /proc/self/fd/8)" ]]
    exec 7<&- 8<&-
    path=$2
    clone=$3
    [[ $(zfs get -Hp -o value origin "$clone") == "$TEST_BOOT_SNAPSHOT" ]]
    ip link set lo up
    [[ -z $(ip route show default) && -z $(ip -6 route show default) ]]
    mount -t tmpfs -o mode=0700,nosuid,nodev tmpfs "$path"
    mkdir "$path"/{root,upper,work,uupper,uwork}
    root=$path/root
    mount -t overlay overlay -o "lowerdir=/,upperdir=$path/upper,workdir=$path/work" "$root"
    mount -t overlay overlay -o "lowerdir=/usr,upperdir=$path/uupper,workdir=$path/uwork" "$root/usr"
    mount -t zfs "$clone" "$root/boot"
    [[ $(findmnt -n -o SOURCE --target "$root/boot") == "$clone" ]]
    # Hide the cloned configuration before running any release code.
    mount -t tmpfs -o mode=0700,nosuid,nodev tmpfs "$root/boot/config"
    for dir in tmp dev run var/log; do mount -t tmpfs -o mode=0755,nosuid tmpfs "$root/$dir"; done
    mount -t proc -o nosuid,nodev,noexec proc "$root/proc"
    mount -t sysfs -o ro,nosuid,nodev,noexec sysfs "$root/sys"
    mount --bind "$root/proc/sys" "$root/proc/sys"
    mount -o remount,bind,ro "$root/proc/sys"
    mkdir -m 0700 "$root/fixture"
    # The upstream PLG performs a kernel-wide cache drop. Record the write in
    # a private file, then verify the final on-disk bytes separately.
    touch "$root/fixture/drop-caches"
    mount --bind "$root/fixture/drop-caches" "$root/proc/sys/vm/drop_caches"
    for name in null zero random urandom; do
        touch "$root/dev/$name"
        mount --bind "/dev/$name" "$root/dev/$name"
    done
    for assignment in "agent=$TEST_AGENT" "cli=$TEST_CLI" "suite=$0" "new.plg=$TEST_OS_NEW_PLG" "old.plg=$TEST_OS_OLD_PLG" "checksum=$TEST_OS_MD5"; do
        install -m 0700 "${assignment#*=}" "$root/fixture/${assignment%%=*}"
    done
    touch "$root/fixture/update.zip"
    mount --bind "$TEST_OS_ZIP" "$root/fixture/update.zip"
    mount -o remount,bind,ro "$root/fixture/update.zip"
    exec chroot "$root" /bin/bash /fixture/suite --stage "$clone"
fi
[[ $# == 2 && $1 == --stage && $(findmnt -no SOURCE /boot) == "$2" ]]
[[ $(stat -fc %T /boot/config) == tmpfs && $(stat -fc %T /usr) == overlayfs && $(stat -fc %T /) == overlayfs ]]
[[ ! -e /dev/zfs && ! -b /dev/sda && /fixture/drop-caches -ef /proc/sys/vm/drop_caches ]]
grep -q '^# Version 7.4.0 ' /boot/changes.txt
grep -qx 'version="7.4.1"' /etc/unraid-version
verify_release() {
    local dir=$1 id=$2 image
    grep -q "^# Version $id " "$dir/changes.txt"
    for image in bzimage bzroot bzroot-gui bzmodules bzfirmware; do
        [[ $(digest "$dir/$image") == "$(cat "$dir/$image.sha256")" ]] || return 1
    done
}
stage=release-inputs
verify_release /boot 7.4.0
(cd /boot && sha256sum bzimage bzroot bzroot-gui bzmodules bzfirmware changes.txt) >/fixture/old.sha256
mkdir /tmp/plugins /var/log/plugins
mkdir -p /boot/config/plugins/dynamix
chmod 0755 /tmp/plugins
manager=/usr/local/emhttp/plugins/dynamix.plugin.manager/scripts/plugin
[[ $("$manager" version /fixture/old.plg) == 7.4.0 && $("$manager" version /fixture/new.plg) == 7.4.1 ]]
cp /fixture/new.plg /tmp/plugins/unRAIDServer.plg
cp /fixture/old.plg /usr/local/emhttp/plugins/unRAIDServer/unRAIDServer.plg
ln -s /usr/local/emhttp/plugins/unRAIDServer/unRAIDServer.plg /var/log/plugins/unRAIDServer.plg
# An immutable, authentic historical userspace version record is read from
# bzroot solely for the native 7.4.0 -> 7.4.1 bundle rehearsal. The kernel
# stays at 7.4.1, and this is never presented as a live product upgrade.
offset=$(php -r '
$f=fopen($argv[1],"rb");
while (($h=fread($f,110))!==false && strlen($h)==110 && substr($h,0,6)=="070701") {
    $len=hexdec(substr($h,54,8)); $n=hexdec(substr($h,94,8)); if ($n<1||$n>4096) exit(2);
    $name=rtrim(fread($f,$n),"\0"); fseek($f,(-ftell($f))&3,SEEK_CUR);
    if ($name=="TRAILER!!!") { $n=(ftell($f)+511)&~511; fseek($f,$n); if(bin2hex(fread($f,4))!="28b52ffd")exit(2); echo $n;exit; }
    fseek($f,$len,SEEK_CUR); fseek($f,(-ftell($f))&3,SEEK_CUR);
} exit(2);' /boot/bzroot)
dd if=/boot/bzroot bs=512 skip="$((offset/512))" status=none | zstd -dc | cpio -i --quiet --to-stdout etc/unraid-version >/fixture/old-version
grep -qx 'version="7.4.0"' /fixture/old-version
cp /etc/unraid-version /fixture/running-version
cp /fixture/old-version /etc/unraid-version
# Set up the stock manager's offline cache with the verified files. No URL,
# release metadata, version field or script in either manifest is edited.
touch /tmp/unRAIDServer.zip
mount --bind /fixture/update.zip /tmp/unRAIDServer.zip
mount -o remount,bind,ro /tmp/unRAIDServer.zip
touch /tmp/unRAIDServer.md5
mount --bind /fixture/checksum /tmp/unRAIDServer.md5
mount -o remount,bind,ro /tmp/unRAIDServer.md5
stage=stock-manager-update
"$manager" update unRAIDServer.plg >/fixture/native-update.log 2>&1 || { tail -12 /fixture/native-update.log; exit 1; }
verify_release /boot 7.4.1
verify_release /boot/previous 7.4.0
(cd /boot/previous && sha256sum --quiet -c /fixture/old.sha256)
cmp /tmp/plugins/unRAIDServer.plg /boot/config/plugins/unRAIDServer.plg
grep -q 'Update successful' /fixture/native-update.log
[[ $(cat /fixture/drop-caches) == 3 ]]
echo 'PASS stock manager staged the published 7.4.1 release on a 7.4.0 clone; new and previous boot images match all five sidecars'
cp /fixture/running-version /etc/unraid-version
# The next portion uses the actual running kernel and its 7.4.1 version file.
# Read genuine emhttp stop-state markers before permitting a rollback plan.
grep -qx 'version="7.4.1"' /etc/unraid-version
grep -qx 'mdState="STOPPED"' /var/local/emhttp/var.ini
grep -qx 'fsState="Stopped"' /var/local/emhttp/var.ini
stage=agent
admin() { /fixture/agent --state-dir /fixture/state "$@"; }
admin token init >/dev/null
admin policy set --only-write-domain software >/dev/null
admin token issue --actions software.os_update.check,software.os_update.apply,software.os_rollback --targets host --out /fixture/operator >/dev/null
export SSL_CERT_FILE=/fixture/server.crt
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj '/CN=os-stage' -addext 'subjectAltName=IP:127.0.0.1' \
    -keyout /fixture/key -out "$SSL_CERT_FILE" >/dev/null 2>&1
endpoint=https://127.0.0.1:19449
start() {
    /fixture/agent --state-dir /fixture/state --adapters native --listen 127.0.0.1:19449 \
        --tls-key /fixture/key --tls-cert "$SSL_CERT_FILE" >/fixture/agent.log 2>&1 &
    pid=$!
    for ((i=0;i<100;i++)); do
        kill -0 "$pid"
        code=$(curl -s --cacert "$SSL_CERT_FILE" -w '%{http_code}' -o /dev/null "$endpoint/api/v2/openapi.json") || :
        if [[ $code == 401 ]]; then return; fi
        sleep .1
    done
    return 1
}
start
trap 'kill "$pid" 2>/dev/null || :; wait "$pid" 2>/dev/null || :' EXIT
cli(){ /fixture/cli --json --server "$endpoint" --token-file /fixture/operator "$@"; }
cli call software.os_update.check | jq -e '.values | .installed=="7.4.1" and .cached_version=="7.4.1" and .status=="up to date" and .report_status=="not_checked"' >/dev/null
if cli plan software.os_update.apply >/fixture/plan 2>/fixture/err; then exit 1; fi
grep -q 'HTTP 502' /fixture/err
echo 'PASS genuine equal-version stable manifest reported up to date; forward update preflight rejected'
stage=rollback
request=$(cat /proc/sys/kernel/random/uuid)
cli call software.os_rollback --apply --request-id "$request" >/fixture/receipt 2>/fixture/err
jq -e --arg id "$request" '.request_id==$id and .status=="running" and .results[0].target=="host" and .results[0].status=="running" and (.results[0].evidence.ref|contains(":7.4.0:"))' /fixture/receipt >/dev/null
verify_release /boot 7.4.0
(cd /boot && sha256sum --quiet -c /fixture/old.sha256)
grep -q 'DOWNGRADE TO VERSION.*7.4.0' /usr/local/emhttp/plugins/unRAIDServer/README.md
kill "$pid"
wait "$pid" || :
start
cli run lookup "$request" >/fixture/looked-up
jq -es '.[0]==.[1]' /fixture/receipt /fixture/looked-up >/dev/null
echo 'PASS CLI rollback staged the previous five verified boot files; the original receipt stays running through an Agent restart on the same boot'
