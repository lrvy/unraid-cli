#!/bin/bash
# This component fixture uses the guest's Samba binaries and kernel in
# private namespaces. The test users and share slots are synthetic.
set -eEuo pipefail
umask 077
report_failure() {
    echo "Samba fixture assertion failed at line $1" >&2
    if [[ -n ${root-} ]]; then
        for item in last.log ready denied add.log smbd.log; do
            [[ ! -e $root/$item ]] || grep -Eo 'NT_STATUS_[[:upper:]_0-9]+|[Pp]ermission denied|[Nn]o such file or directory|[Cc]onnection refused' "$root/$item" | sort -u >&2 || true
        done
    fi
}
trap 'report_failure "$LINENO"' ERR
[[ $EUID == 0 && "$(lsblk -ndo SERIAL /dev/nvme0n1 | xargs)" == DEVBOOT1 ]]
[[ "$(lsblk -ndo SERIAL /dev/sda | xargs)" == DEVDATA1 ]]
grep -qx 'version="7.4.1"' /etc/unraid-version
grep -qx 'mdState="STOPPED"' /var/local/emhttp/var.ini
if [[ ${1-} != --inside ]]; then
    [[ $# == 0 ]]
    tmp=$(mktemp -d /var/tmp/.cli-samba-acl.XXXXXXXX)
    trap 'rm -rf -- "$tmp"' EXIT
    unshare --mount --propagation private --net --pid --fork --mount-proc \
        bash "$0" --inside "$(readlink /proc/self/ns/mnt)" "$(readlink /proc/self/ns/net)" \
        "$(readlink /proc/self/ns/pid)" "$tmp"
    echo 'PASS isolated Samba namespace exited cleanly and original guest remained STOPPED'
    grep -qx 'mdState="STOPPED"' /var/local/emhttp/var.ini
    exit 0
fi
[[ $# == 5 && "$(readlink /proc/self/ns/mnt)" != "$2" && "$(readlink /proc/self/ns/net)" != "$3" ]]
[[ "$(readlink /proc/self/ns/pid)" != "$4" && $$ == 1 ]]
root=$5
[[ "$root" =~ ^/var/tmp/\.cli-samba-acl\.[[:alnum:]]+$ && "$(stat -c %a:%u "$root")" == 700:0 ]]
ip link set lo up
[[ "$(ip -o link show up | awk -F': ' '{print $2}')" == lo ]]
[[ -z "$(ip route show default)" && -z "$(ip -6 route show default)" ]]
mount -t tmpfs -o mode=0755,size=16m,nodev,nosuid tmpfs /mnt
mount -t tmpfs -o mode=0755,size=16m,nodev,nosuid tmpfs /run
[[ "$(stat -f -c %T /mnt)" == tmpfs && "$(stat -f -c %T /run)" == tmpfs ]]
if getent passwd 60077 >/dev/null || getent group 60077 >/dev/null; then exit 1; fi
cp /etc/passwd "$root/passwd"
cp /etc/group "$root/group"
printf '%s\n' 'e2eacl:x:60077:60077:Private Samba fixture:/nonexistent:/bin/false' >>"$root/passwd"
printf '%s\n' 'e2eacl:x:60077:' >>"$root/group"
mount --bind "$root/passwd" /etc/passwd
mount --bind "$root/group" /etc/group
[[ "$(id -u e2eacl)" == 60077 ]]
mkdir -p /mnt/user/{cli-e2e-acl-a,cli-e2e-acl-b}
chmod 0755 /mnt/user
for n in a b; do
    d="/mnt/user/cli-e2e-acl-$n"
    printf 'share %s native SMB payload\n' "$n" > "$d/read.txt"
    chown -R 60077:60077 "$d"
    chmod 0700 "$d"
done
for d in private state cache lock pid ncalrpc logs; do mkdir -m 0700 "$root/$d"; done
conf="$root/smb.conf"
config() {
    cat >"$conf" <<EOF
[global]
server role = standalone server
netbios name = E2EACLSMB
workgroup = WORKGROUP
security = user
map to guest = Never
smb ports = 1445
interfaces = 127.0.0.1/8
bind interfaces only = yes
disable netbios = yes
load printers = no
disable spoolss = yes
printing = bsd
printcap name = /dev/null
private dir = $root/private
state directory = $root/state
cache directory = $root/cache
lock directory = $root/lock
pid directory = $root/pid
ncalrpc dir = $root/ncalrpc
passdb backend = tdbsam:$root/private/accounts.tdb
log file = $root/logs/log.%m
[cli-e2e-acl-a]
path = /mnt/user/cli-e2e-acl-a
read only = yes
guest ok = no
valid users = e2eacl
$1
[cli-e2e-acl-b]
path = /mnt/user/cli-e2e-acl-b
read only = yes
guest ok = no
valid users = e2eacl
EOF
    /usr/bin/testparm -s "$conf" >"$root/effective" 2>"$root/testparm.log"
}
config ''
openssl rand -hex 30 > "$root/pass"
{ cat "$root/pass"; cat "$root/pass"; } | /usr/bin/smbpasswd -s -c "$conf" -a e2eacl >"$root/add.log" 2>&1
{ printf 'username = e2eacl\npassword = '; cat "$root/pass"; printf 'domain = WORKGROUP\n'; } >"$root/client"
test "$(stat -c %a "$root/client")" = 600
/usr/bin/setsid /usr/sbin/smbd -F --no-process-group -s "$conf" >"$root/smbd.log" 2>&1 &
server=$!
trap 'kill "$server" 2>/dev/null || true; wait "$server" || true' EXIT
smb() { /usr/bin/smbclient -A "$root/client" -s "$conf" -p 1445 "//127.0.0.1/cli-e2e-acl-$1" -c "$2"; }
for _ in {1..80}; do
    if smb a 'ls' >"$root/ready" 2>&1; then break; fi
    sleep .1
done
[[ "$(ps -o pgid= -p "$server" | xargs)" == "$server" ]]
read_share() {
    rm -f -- "$root/get"
    smb "$1" "get read.txt $root/get" >"$root/last.log" 2>&1
    cmp "$root/get" "/mnt/user/cli-e2e-acl-$1/read.txt"
}
deny_write() {
    smb "$1" "put $root/put changed.txt" >"$root/last.log" 2>&1 || true
    grep -q 'NT_STATUS_ACCESS_DENIED' "$root/last.log"
    [[ ! -e "/mnt/user/cli-e2e-acl-$1/changed.txt" ]]
}
reload() { kill -HUP "$server"; sleep .4; }
read_share a
read_share b
printf 'new bytes via authenticated SMB\n' >"$root/put"
deny_write a
deny_write b
config 'write list = e2eacl'
reload
smb a "put $root/put changed.txt" >"$root/last.log" 2>&1
cmp "$root/put" /mnt/user/cli-e2e-acl-a/changed.txt
deny_write b
read_share b
config 'invalid users = e2eacl'
reload
smb a 'ls' >"$root/denied" 2>&1 || true
grep -q 'NT_STATUS_ACCESS_DENIED' "$root/denied"
read_share b
deny_write b
config ''
reload
read_share a
read_share b
rm -- /mnt/user/cli-e2e-acl-a/changed.txt
deny_write a
deny_write b
echo 'PASS isolated 7.4.1 stock Samba authenticated A/B reads, A write grant, A denial, B read-only throughout and restored A/B protection; synthetic share slots'
