#!/bin/bash
# Run inside the designated 7.4.1 guest with TEST_AGENT and TEST_CLI.
# FTP changes use the Agent. SMB daemon lifecycle uses the release rc.samba,
# then verifies the existing setting via the Agent. NFS remains stopped.
set +x
set -Eeuo pipefail
umask 077
stage=identity
trap 'printf "FAIL service acceptance at %s, line %s\n" "$stage" "$LINENO" >&2' ERR

original() {
    for port in 21 445 2049; do /sbin/ss -H -ltnp "sport = :$port" | sort; done
    local f
    for f in /etc/inetd.conf /etc/vsftpd.conf /etc/default/nfs /boot/config/{ident.cfg,share.cfg,default/nfs,vsftpd.user_list} /var/lib/nfs/etab /proc/fs/{nfs,nfsd}/{threads,portlist}; do
        if [[ -f $f ]]; then sha256sum "$f"; else printf 'absent %s\n' "$f"; fi
    done
}
if [[ $# == 0 ]]; then
    : "${TEST_AGENT:?}" "${TEST_CLI:?}"
    [[ $EUID == 0 && -x $TEST_AGENT && -x $TEST_CLI ]]
    grep -qx 'version="7.4.1"' /etc/unraid-version
    [[ $(uname -r) == *-Unraid ]]
    for s in DEVBOOT1 DEVDATA1; do lsblk -nd -o SERIAL | awk -v s="$s" '$1==s{n++}END{exit !(n==1)}'; done
    root=$(mktemp -d /tmp/unraid-network-services.XXXXXXXX)
    trap 'rmdir -- "$root"' EXIT
    before=$(original)
    exec 7</proc/self/ns/net 8</proc/self/ns/mnt
    rc=0
    unshare --net --mount --pid --ipc --uts --fork --mount-proc --kill-child=KILL --propagation private \
        -- /bin/bash "$(readlink -f "$0")" --inside "$root" || rc=$?
    [[ $(original) == "$before" ]]
    echo 'PASS original guest service listeners, NFS kernel state, exports and configurations retained'
    ((rc == 0)) || exit "$rc"
    echo 'NETWORK_PRIVATE_SERVICES_ACCEPTANCE_PASS'
    exit 0
fi

stage=isolation
[[ $# == 2 && $1 == --inside && $$ == 1 && $2 == /tmp/unraid-network-services.* ]]
[[ $(readlink /proc/self/fd/7) == net:* && $(readlink /proc/self/fd/8) == mnt:* ]]
[[ $(readlink /proc/self/fd/7) != "$(readlink /proc/self/ns/net)" && $(readlink /proc/self/fd/8) != "$(readlink /proc/self/ns/mnt)" ]]
exec 7<&- 8<&-
[[ $(findmnt -n -o PROPAGATION --target /boot) == private ]]
root=$2
exec 3<"$TEST_AGENT" 4<"$TEST_CLI"
mount -t tmpfs -o mode=1777,nosuid,nodev tmpfs /tmp
mkdir -m 0700 "$root"
install -m 0700 /proc/self/fd/3 "$root/agent"
install -m 0700 /proc/self/fd/4 "$root/cli"
exec 3<&- 4<&-
cd "$root"
# Snapshot only non-sensitive, current emhttp service fields before masking
# the live control socket and boot volume. Preserve the observed array state.
keys='^(fsState|shareNFSEnabled|shareSMBEnabled|fuse_remember|hideDotFiles|enableFruit|serverMultiChannel|USE_NETBIOS|USE_WSD)$'
for f in /boot/config/{ident,share}.cfg /var/local/emhttp/var.ini; do
    awk -F= -v keys="$keys" '$1~keys {sub(/\r$/,"");print}' "$f" >"$root/${f##*/}"
done
for row in 'fsState="Stopped"' 'shareSMBEnabled="yes"' 'shareNFSEnabled="no"'; do grep -qxF "$row" "$root/var.ini"; done
base=/tmp/service-release-etc
mkdir -m 0755 "$base"
mount --bind /etc "$base"
mount -o remount,bind,ro "$base"
for path in /etc /boot /run /mnt /root /var/local/emhttp /var/log /var/lib/nfs /var/lib/samba /var/cache/samba; do
    mount -t tmpfs -o mode=0755,nosuid,nodev tmpfs "$path"
    [[ $(stat -f -c %t "$path") == 1021994 ]]
done
if [[ ! /var/run -ef /run ]]; then mount -t tmpfs -o mode=0755,nosuid,nodev tmpfs /var/run; fi
[[ ! -S /var/run/emhttpd.socket ]]
[[ ! -e /proc/fs/nfsd/threads && ! -e /proc/fs/nfs/threads ]]
# The unchanged rc scripts and libraries are read through a read-only bind.
# Isolate paths that sed replaces by rename, daemon databases, and accounts.
for src in "$base"/*; do
    name=${src##*/}
    case $name in default|samba|inetd.conf|passwd|shadow|group|hosts.allow|hosts.deny|gshadow|smbpasswd|machine-id) continue;; esac
    ln -s "$src" "/etc/$name"
done
mkdir -p /etc/{samba,default} /boot/config/{default,plugins} /var/lib/samba/private /var/log/samba /var/lib/nfs /tmp/emhttp /mnt/probe
touch /etc/hosts.allow /etc/hosts.deny /etc/gshadow /etc/shadow
chmod 0700 /var/lib/samba/private
chmod 0600 /etc/{shadow,gshadow}
openssl rand -hex 16 >/etc/machine-id
for f in nfs rpc; do cp "$base/default/$f" "/etc/default/$f"; done
awk -F: '$1=="root" || $1=="daemon" || $1=="ftp" || $1=="nobody"' "$base/passwd" >/etc/passwd
awk -F: '$1=="root" || $1=="daemon" || $1=="ftp" || $1=="nobody" || $1=="users" || $1=="nogroup"' "$base/group" >/etc/group
printf 'svcprobe:x:47321:47321:Private service fixture:/mnt:/bin/bash\n' >>/etc/passwd
printf 'svcprobe:x:47321:\n' >>/etc/group
chmod 0644 /etc/{passwd,group}
openssl rand -hex 18 >"$root/pass"
{ printf 'svcprobe:'; openssl passwd -6 -stdin <"$root/pass" | tr -d '\n'; printf ':20000:0:99999:7:::\n'; } >>/etc/shadow
printf 'machine 127.0.0.1 login svcprobe password %s\n' "$(<"$root/pass")" >"$root/netrc"
chmod 0600 "$root/netrc"
printf 'Private service fixture\n' >/mnt/probe/proof
chmod 0755 /mnt /mnt/probe
chmod 0644 /mnt/probe/proof
cp "$root/ident.cfg" "$root/share.cfg" /boot/config/
cp "$root/var.ini" /var/local/emhttp/var.ini
printf '[svcprobe]\nname="svcprobe"\n' >/var/local/emhttp/users.ini
awk '/^#?ftp[[:space:]]/ && $NF=="vsftpd" {sub(/^#?/,"#"); print; n++}END{exit n!=1}' "$base/inetd.conf" >/etc/inetd.conf
printf '[global]\ninclude = /etc/samba/smb-names.conf\nsmb ports = 445\nguest account = nobody\n[probe]\npath = /mnt/probe\nread only = yes\nguest ok = yes\n' >/etc/samba/smb.conf
touch /etc/samba/smb-names.conf "$root/log-sink"
if [[ -S /dev/log ]]; then mount --bind "$root/log-sink" /dev/log; fi
hostname filesvc-e2e
ip -j link show | jq -e 'all(.[]; (.flags|index("UP")) == null)' >/dev/null
ip link set lo up
unset HTTP_PROXY HTTPS_PROXY ALL_PROXY http_proxy https_proxy all_proxy
export NO_PROXY=127.0.0.1 no_proxy=127.0.0.1 HOME=/root
stage=agent
state=$root/state
admin() { "$root/agent" --state-dir "$state" "$@"; }
admin token init >/dev/null
admin policy set --only-write-domain network >/dev/null
admin token issue --actions network.ftp.service.update,network.smb.service.update,network.nfs.service.update --targets host --out "$root/operator" >/dev/null
export SSL_CERT_FILE=$root/cert
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj '/CN=private-services' \
    -addext 'subjectAltName=IP:127.0.0.1' -keyout "$root/key" -out "$SSL_CERT_FILE" >/dev/null 2>&1
endpoint=https://127.0.0.1:19447
"$root/agent" --state-dir "$state" --adapters native --listen 127.0.0.1:19447 --tls-cert "$SSL_CERT_FILE" --tls-key "$root/key" >"$root/agent.log" 2>&1 &
pid=$!
trap 'kill "$pid" 2>/dev/null || true; wait "$pid" 2>/dev/null || true' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
for ((i=0; i<60; i++)); do
    kill -0 "$pid"
    if [[ $(curl -s --max-time 1 --cacert "$SSL_CERT_FILE" -o /dev/null -w '%{http_code}' "$endpoint/api/v2/openapi.json") == 401 ]]; then break; fi
    sleep 1
done
ss -H -ltnp 'sport = :19447' | grep -Fq "pid=$pid,"
cli() { "$root/cli" --json --server "$endpoint" --token-file "$root/operator" "$@"; }
apply() {
    local action=$1 data=$2 listening=$3 req
    req=$(cat /proc/sys/kernel/random/uuid)
    cli call "$action" --input "$data" --request-id "$req" --apply >"$root/receipt" 2>"$root/error"
    jq -e --arg a "$action" --arg r "$req" --arg on "$listening" '
        .status=="succeeded" and .action==$a and .request_id==$r and .targets==["host"] and
        .results[0].status=="succeeded" and (.results[0].evidence.ref|endswith(":listening="+$on))' "$root/receipt" >/dev/null
    cli run lookup "$req" >"$root/lookup"
    jq -es '.[0]==.[1]' "$root/lookup" "$root/receipt" >/dev/null
}
owner() { ss -H -ltnp "sport = :$1" | grep -Fq "(\"$2\",pid="; }
absent() { [[ -z $(ss -H -ltnp "sport = :$1") ]]; }

stage=ftp
/etc/rc.d/rc.inetd start
/etc/rc.d/rc.inetd status >/dev/null
absent 21
apply network.ftp.service.update '{"enabled":"yes","users":"svcprobe"}' true
owner 21 inetd
[[ $(</boot/config/vsftpd.user_list) == svcprobe ]]
grep -Eq '^ftp[[:space:]].*vsftpd$' /etc/inetd.conf
curl --silent --show-error --connect-timeout 3 --max-time 15 --netrc-file "$root/netrc" ftp://127.0.0.1/probe/proof >"$root/download"
cmp "$root/download" /mnt/probe/proof
apply network.ftp.service.update '{"enabled":"no","users":""}' false
absent 21
grep -Eq '^#ftp[[:space:]].*vsftpd$' /etc/inetd.conf
[[ -z $(</boot/config/vsftpd.user_list) ]]
/etc/rc.d/rc.inetd stop
echo 'PASS FTP Agent enable and disable, inetd-owned 21, private account allowlist, authenticated vsftpd download and receipt lookup'

stage=smb
absent 445
/etc/rc.d/rc.samba start
/etc/rc.d/rc.samba status >/dev/null
owner 445 smbd
# This is the existing setting from the real guest's read-only snapshot.
# It checks a live listener without issuing a change to an emhttp controller.
apply network.smb.service.update '{"shareSMBEnabled":"yes"}' true
smbclient --option='client min protocol=SMB3' -N -U 'e2eunknown%' //127.0.0.1/probe -c "get proof $root/smb-proof" >"$root/smbclient" 2>&1
cmp "$root/smb-proof" /mnt/probe/proof
/etc/rc.d/rc.samba stop
absent 445
echo 'PASS release rc.samba start/stop, smbd-owned 445, SMB3 guest file transfer, Agent listening proof on unchanged enabled setting'

stage=nfs-offline-settings
absent 2049
[[ ! -S /var/run/emhttpd.socket && ! -e /proc/fs/nfsd/threads && ! -e /proc/fs/nfs/threads ]]
if pgrep -x rpc.mountd >/dev/null; then exit 1; fi
grep -Fxq 'RPC_NFSD_COUNT="8"' /etc/default/nfs
grep -Fxq 'RPC_NFSD_VERS=""' /etc/default/nfs
apply network.nfs.service.update '{"nfs_threads":"16","nfs_version":"3"}' false
grep -Fxq 'RPC_NFSD_COUNT="16"' /boot/config/default/nfs
grep -Fxq 'RPC_NFSD_VERS="-N 4"' /boot/config/default/nfs
apply network.nfs.service.update '{"nfs_threads":"8","nfs_version":"4"}' false
grep -Fxq 'RPC_NFSD_COUNT="8"' /boot/config/default/nfs
grep -Fxq 'RPC_NFSD_VERS=""' /boot/config/default/nfs
absent 2049
[[ ! -e /proc/fs/nfsd/threads && ! -e /proc/fs/nfs/threads && ! -s /var/lib/nfs/etab ]]
echo 'PASS NFS Agent private configuration round trip, versions 4/3/4 and threads 8/16/8 with no kernel NFS registration or exports'
