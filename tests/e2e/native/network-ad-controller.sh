#!/bin/bash
# Disposable Unraid 7.4.1 guest only. AD_BASE_TAR is Debian's pinned amd64
# bookworm rootfs. AD_REPO contains debian/ and security/ local mirrors with
# unmodified signed InRelease, Packages.xz and the required pool/*.deb files.
# Base artifact and manifest are published by https://docker.debian.net/
# (bookworm/amd64, OCI manifest bcaa875e17c4f1b71b5713e1ae5ae9ae71d1c4613ddd356fce7a6f5c27b6a82e).
# No package is fetched from the network. The fixture has a single loopback NIC.
set +x
set -Eeuo pipefail
umask 077
stage=identity
trap 'printf "FAIL isolated AD controller at %s, line %s\n" "$stage" "$LINENO" >&2' ERR

: "${AD_BASE_TAR:?}" "${AD_REPO:?}" "${TEST_AGENT:?}" "${TEST_CLI:?}"
[[ $EUID == 0 && $(uname -r) == *-Unraid ]]
grep -Fxq 'version="7.4.1"' /etc/unraid-version
[[ $(lsblk -dnro SERIAL /dev/nvme0n1) == DEVBOOT1 && $(lsblk -dnro SERIAL /dev/sda) == DEVDATA1 ]]
self=$(readlink -f "$0")
if (($# == 0)); then
    grep -Fxq 'mdState="STOPPED"' /var/local/emhttp/var.ini
    [[ $AD_BASE_TAR == /* && $AD_REPO == /* && -d $AD_REPO/debian && -d $AD_REPO/security ]]
    digest=1e6e7ca511b93bafc42241ad75a24d3a61d0ff7191dfcd2337b8c61b142d978b
    [[ $(sha256sum <"$AD_BASE_TAR" | cut -d' ' -f1) == "$digest" ]]
    root=$(mktemp -d /tmp/unraid-ad-dc.XXXXXXXX)
    trap 'rmdir -- "$root"' EXIT
    exec 7</proc/self/ns/net 8</proc/self/ns/mnt 9</proc/self/ns/uts
    unshare --net --mount --ipc --uts --pid --fork --mount-proc --kill-child=KILL --propagation private \
        /bin/bash "$self" --inside "$root"
    exit 0
fi
[[ $# == 2 && $1 == --inside && $$ == 1 && $2 =~ ^/tmp/unraid-ad-dc\.[a-zA-Z0-9]{8}$ ]]
for ent in '7 net' '8 mnt' '9 uts'; do
    read -r fd type <<<"$ent"
    [[ $(readlink "/proc/self/fd/$fd") != "$(readlink "/proc/self/ns/$type")" ]]
done
exec 7<&- 8<&- 9<&-
root=$2
[[ $(findmnt -n -o PROPAGATION --target /boot) == private && -d $root && ! -L $root ]]
stage=private-runtime
mount -t tmpfs -o mode=0700,nodev,nosuid tmpfs "$root"
install -m 0700 "$TEST_AGENT" "$root/agent"
install -m 0700 "$TEST_CLI" "$root/cli"
install -m 0700 "${self%/*}/network-ad-client.sh" "$root/client.sh"
export TEST_AGENT=$root/agent TEST_CLI=$root/cli AD_PRIVATE=$root/client
mkdir -m 0700 "$AD_PRIVATE"
mount -t sysfs -o ro,nodev,nosuid,noexec sysfs /sys
ip -j link show | jq -e 'map(select((.flags // []) | index("UP"))) | length == 0' >/dev/null
ip link set lo up
# Give the two Samba identities routable-form addresses for Kerberos discovery.
# Both documentation addresses terminate on lo inside this namespace.
for ipaddr in 192.0.2.1 192.0.2.2; do
    ip -4 address add "$ipaddr/32" dev lo
    ip -j route get "$ipaddr" | jq -e '.[0].type == "local" and .[0].dev == "lo"' >/dev/null
done
for family in -4 -6; do [[ -z $(ip "$family" route show default) ]]; done
hostname member
unset HTTP_PROXY HTTPS_PROXY ALL_PROXY http_proxy https_proxy all_proxy
export NO_PROXY='*' no_proxy='*' LC_ALL=C
dc=$root/controller
mkdir -p "$dc"
tar --numeric-owner -xzf "$AD_BASE_TAR" -C "$dc"
mkdir -p "$dc"/{srv/mirror,proc,dev}
mount --bind "$AD_REPO" "$dc/srv/mirror"
mount -o remount,bind,ro,nodev,nosuid,noexec "$dc/srv/mirror"
mount -t proc -o nosuid,noexec,nodev proc "$dc/proc"
mount -t tmpfs -o mode=0755,nosuid,noexec tmpfs "$dc/dev"
for dev in null zero random urandom; do
    touch "$dc/dev/$dev"
    mount --bind "/dev/$dev" "$dc/dev/$dev"
done
mkdir -p "$dc/dev/shm"
mount -t tmpfs -o mode=1777,nodev,nosuid tmpfs "$dc/dev/shm"
# Relocate the complete private tmpfs with its child mounts before replacing
# /tmp. Even utilities that ignore Kerberos environment overrides can only
# see throwaway credentials, state, sockets and Samba databases.
mount -t tmpfs -o mode=0755,nodev,nosuid tmpfs /run
mkdir -m 0700 /run/unraid-cli-ad-fixture
mount --move "$root" /run/unraid-cli-ad-fixture
root=/run/unraid-cli-ad-fixture
dc=$root/controller
export TEST_AGENT=$root/agent TEST_CLI=$root/cli AD_PRIVATE=$root/client
mount -t tmpfs -o mode=1777,nodev,nosuid tmpfs /tmp
for point in /boot /var; do mount -t tmpfs -o mode=0755,nodev,nosuid tmpfs "$point"; done
mount -t tmpfs -o mode=0700,nodev,nosuid tmpfs /root
mkdir -p /boot/config /var/local/emhttp /var/lib/samba/private /var/cache/samba /var/log/samba /var/lock/samba /run/samba
ln -s /run /var/run
chmod 0700 /var/lib/samba/private
mkdir "$root/etc-upper" "$root/etc-work"
mount -t overlay overlay -o "lowerdir=/etc,upperdir=$root/etc-upper,workdir=$root/etc-work" /etc
[[ $(findmnt -n -o FSTYPE --target /etc) == overlay ]]
# Never follow an existing guest configuration symlink into a real mount.
rm -f -- /etc/hosts /etc/resolv.conf /etc/krb5.conf
if [[ -L /etc/samba ]]; then rm /etc/samba; fi
mkdir -p /etc/samba
mount -t tmpfs -o mode=0755,nodev,nosuid tmpfs /etc/samba
mkdir "$root/kerberos"
export KRB5CCNAME=FILE:$root/kerberos/client
cat >/etc/hosts <<'HOSTS'
127.0.0.1 localhost
192.0.2.1 member.fixture.test member
192.0.2.2 dc.fixture.test dc
HOSTS
printf 'search fixture.test\nnameserver 192.0.2.2\noptions timeout:1 attempts:2\n' >/etc/resolv.conf
cat >/etc/krb5.conf <<KRB
[libdefaults]
 default_realm = FIXTURE.TEST
 dns_lookup_kdc = false
 rdns = false
 dns_canonicalize_hostname = false
 default_ccache_name = FILE:$root/kerberos/krb5cc_%{uid}
[realms]
 FIXTURE.TEST = {
  kdc = dc.fixture.test
  admin_server = dc.fixture.test
 }
[domain_realm]
 .fixture.test = FIXTURE.TEST
 fixture.test = FIXTURE.TEST
KRB
cat >/etc/samba/smb-names.conf <<'SMB'
security = ads
realm = FIXTURE.TEST
workgroup = FIXTURE
netbios name = MEMBER
SMB
cat >/etc/samba/smb.conf <<'SMB'
[global]
 include = /etc/samba/smb-names.conf
 server role = member server
 name resolve order = host
 interfaces = 192.0.2.1/32
 bind interfaces only = yes
 kerberos method = secrets only
 idmap config * : backend = tdb
 idmap config * : range = 10000-19999
SMB
printf 'SECURITY="ads"\nDOMAIN="FIXTURE.TEST"\nDOMAIN_SHORT="FIXTURE"\n' >/boot/config/ident.cfg
printf 'NAME="MEMBER"\nshareSMBEnabled="ads"\n' >/var/local/emhttp/var.ini
# These two files are the only APT sources. Signatures, Release expiry and
# package hashes are enforced by the unmodified Debian package manager.
rm -f -- "$dc"/etc/apt/sources.list.d/*.sources "$dc"/etc/apt/sources.list.d/*.list
cat >"$dc/etc/apt/sources.list" <<'SOURCES'
deb [signed-by=/usr/share/keyrings/debian-archive-keyring.gpg] file:/srv/mirror/debian bookworm main
deb [signed-by=/usr/share/keyrings/debian-archive-keyring.gpg] file:/srv/mirror/security bookworm-security main
SOURCES
printf '#!/bin/sh\nexit 101\n' >"$dc/usr/sbin/policy-rc.d"
chmod 0755 "$dc/usr/sbin/policy-rc.d"
cp /etc/hosts "$dc/etc/hosts"
cp /etc/resolv.conf "$dc/etc/resolv.conf"
printf 'dc\n' >"$dc/etc/hostname"
stage=signed-local-packages
dcrun() { env -i LC_ALL=C HOME=/root PATH=/usr/sbin:/usr/bin:/sbin:/bin DEBIAN_FRONTEND=noninteractive chroot "$dc" "$@"; }
dcrun /usr/bin/apt-get -o Acquire::Languages=none -o Acquire::IndexTargets::deb::DEP-11::DefaultEnabled=false \
    -o APT::Get::List-Cleanup=false update >"$root/index.log" 2>&1
packages=(samba-ad-dc samba-ad-provision ldb-tools attr)
dcrun /usr/bin/apt-get -s --no-install-recommends install "${packages[@]}" >"$root/solver.log" 2>&1
dcrun /usr/bin/apt-get --yes --no-install-recommends install "${packages[@]}" >"$root/packages.log" 2>&1
dcrun /usr/sbin/samba --version
stage=provision
rm -f -- "$dc/etc/samba/smb.conf"
export AD_PASSWORD_FILE=$root/fixture.password AD_DC_ROOT=$dc
{ printf 'Aa1!'; openssl rand -base64 32 | tr -d '\n'; } >"$AD_PASSWORD_FILE"
chmod 0600 "$AD_PASSWORD_FILE"
# Set the Samba Python CLI argument only in process memory. The temporary
# password is never passed in the OS argv, exported, logged or sent off-guest.
dcrun /usr/bin/python3 - 3<"$AD_PASSWORD_FILE" >"$root/provision.log" 2>&1 <<'PYTHON'
import os, runpy, sys
with os.fdopen(3) as source:
    password = source.read()
sys.argv = ["/usr/bin/samba-tool", "domain", "provision", "--realm=FIXTURE.TEST",
            "--domain=FIXTURE", "--server-role=dc", "--host-name=dc",
            "--host-ip=192.0.2.2", "--dns-backend=SAMBA_INTERNAL",
            "--option=interfaces=192.0.2.2/32", "--option=bind interfaces only=yes",
            "--option=dns forwarder=", "--adminpass=" + password]
runpy.run_path(sys.argv[0], run_name="__main__")
PYTHON
stage=controller-readiness
dc_pid=
cleanup() {
    if [[ -n $dc_pid ]]; then kill "$dc_pid" 2>/dev/null || :; wait "$dc_pid" 2>/dev/null || :; fi
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
unshare --uts /bin/sh -c 'hostname dc; exec chroot "$1" /usr/sbin/samba -i --no-process-group -M single' sh "$dc" >"$root/dc.log" 2>&1 &
dc_pid=$!
ready=false
for ((i=0;i<60;i++)); do
    kill -0 "$dc_pid"
    if dig +time=1 +tries=1 +short @192.0.2.2 _ldap._tcp.fixture.test SRV | grep -qi '389 dc.fixture.test\.$'; then ready=true;break;fi
    sleep 1
done
[[ $ready == true ]]
for port in 53 88 389 445; do
    ss -Hln4t "sport = :$port" | awk -v p="$port" '$4 == "192.0.2.2:" p || $4 == "0.0.0.0:" p {n++} END{exit !n}'
done
stage=real-client
bash "$root/client.sh"
echo 'NETWORK_SMB_AD_CONTROLLER_ACCEPTANCE_PASS'
