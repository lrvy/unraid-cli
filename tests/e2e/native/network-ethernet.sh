#!/bin/bash
# Run as root inside the disposable 7.4.1 guest using TEST_AGENT and TEST_CLI.
# eth1/eth2 are deliberately virtual. The write API must refuse them. The
# real rc.inet1 and create_network_ini phases separately exercise the kernel.
set +x
set -Eeuo pipefail
umask 077
stage=identity
trap 'printf "FAIL Ethernet test at %s, line %s\n" "$stage" "$LINENO" >&2' ERR

baseline() {
    ip -j -d link show | jq -cS '[.[]|{ifname,mtu,master,kind:.linkinfo.info_kind}]|sort_by(.ifname)'
    for family in -4 -6; do
        ip -j "$family" route show table main | jq -cS '[.[]|{dst,dev,gateway,metric,protocol}]|sort_by(.dst,.dev,.metric)'
    done
    sha256sum /boot/config/network.cfg /etc/issue /etc/resolv.conf
}
if [[ $# == 0 ]]; then
    : "${TEST_AGENT:?}" "${TEST_CLI:?}"
    [[ $EUID == 0 && -x $TEST_AGENT && -x $TEST_CLI ]]
    grep -qx 'version="7.4.1"' /etc/unraid-version
    [[ $(uname -r) == *-Unraid ]]
    for serial in DEVBOOT1 DEVDATA1; do
        lsblk -nd -o SERIAL | awk -v want="$serial" '$1==want{n++} END{exit !(n==1)}'
    done
    root=$(mktemp -d /tmp/unraid-ethernet.XXXXXXXX)
    trap 'rmdir -- "$root"' EXIT
    original=$(baseline)
    exec 7</proc/self/ns/net 8</proc/self/ns/mnt
    rc=0
    unshare --net --mount --pid --fork --mount-proc --kill-child=KILL --propagation private \
        -- /bin/bash "$(readlink -f "$0")" --inside "$root" || rc=$?
    [[ $(baseline) == "$original" ]]
    echo 'PASS original guest links, routes, network.cfg, resolver and console banner retained'
    ((rc == 0)) || exit "$rc"
    echo 'NETWORK_ETHERNET_VIRTUAL_ACCEPTANCE_PASS'
    exit 0
fi

stage=isolation
[[ $# == 2 && $1 == --inside && $$ == 1 && $2 == /tmp/unraid-ethernet.* ]]
[[ $(readlink /proc/self/fd/7) == net:* && $(readlink /proc/self/fd/8) == mnt:* ]]
[[ $(readlink /proc/self/fd/7) != "$(readlink /proc/self/ns/net)" && $(readlink /proc/self/fd/8) != "$(readlink /proc/self/ns/mnt)" ]]
exec 7<&- 8<&-
[[ $(findmnt -n -o PROPAGATION --target /boot) == private ]]
root=$2
mount -t tmpfs -o mode=0700,nodev,nosuid tmpfs "$root"
install -m 0700 "$TEST_AGENT" "$root/agent"
install -m 0700 "$TEST_CLI" "$root/cli"
mount -t sysfs -o ro,nosuid,nodev,noexec sysfs /sys
# The native .ini generator also writes /etc/issue and schedules a delayed
# service refresh. Its true at/atq/atrm commands only see a private spool.
at_uid=$(stat -c %u /var/spool/atjobs)
at_gid=$(stat -c %g /var/spool/atjobs)
at_mode=$(stat -c %a /var/spool/atjobs)
for point in /boot /run /var/local/emhttp /var/spool; do
    mount -t tmpfs -o mode=0755,nodev,nosuid tmpfs "$point"
    [[ $(stat -f -c %t "$point") == 1021994 ]]
done
if [[ ! /var/run -ef /run ]]; then mount -t tmpfs -o mode=0755,nosuid,nodev tmpfs /var/run; fi
mkdir -p /boot/config/plugins
install -d -m "$at_mode" -o "$at_uid" -g "$at_gid" /var/spool/atjobs /var/spool/atspool
printf '00000\n' >/var/spool/atjobs/.SEQ
chown "$at_uid:$at_gid" /var/spool/atjobs/.SEQ
chmod 0600 /var/spool/atjobs/.SEQ
touch "$root/issue" "$root/log-sink"
mount --bind "$root/issue" /etc/issue
if [[ -S /dev/log ]]; then mount --bind "$root/log-sink" /dev/log; fi
unset reason interface protocol HTTP_PROXY HTTPS_PROXY ALL_PROXY http_proxy https_proxy all_proxy
export NO_PROXY=127.0.0.1 no_proxy=127.0.0.1
# These drivers are already active on the designated guest. An unprepared
# guest must not implicitly load a module when creating the temporary links.
for driver in bridge 8021q bonding; do [[ -e /sys/module/$driver ]]; done
ip -j link show | jq -e 'all(.[]; (.flags | index("UP")) == null)' >/dev/null
ip link set lo up
for i in 1 2; do
    ip link add "ethbase$i" address "02:00:00:ef:00:0$i" type bridge
    ip link set "ethbase$i" up
    ip link add link "ethbase$i" name "eth$i" type vlan id "$((100+i))"
    ip link set "eth$i" up
    [[ ! -e /sys/class/net/eth$i/device ]]
    ip -j -d link show dev "eth$i" | jq -e 'length==1 and .[0].linkinfo.info_kind=="vlan"' >/dev/null
done
cfg=/boot/config/network.cfg
ini=/var/local/emhttp/network.ini
cat >"$cfg" <<'CONFIG'
SYSNICS="3"
IFNAME[0]="eth0"
IFNAME[1]="eth1"
IFNAME[2]="eth2"
PROTOCOL[1]="ipv4"
PROTOCOL[2]="ipv4"
USE_DHCP[1]="no"
USE_DHCP[2]="no"
MTU[1]="1500"
CONFIG
refresh_ini() {
    /usr/local/sbin/create_network_ini "$1" 2>"$root/ini-errors"
    # The banner generator also queries the deliberately absent management
    # eth0. Only that diagnostic is expected in this private namespace.
    if grep -Fvx 'Device "eth0" does not exist.' "$root/ini-errors" >&2; then return 1; fi
    [[ $(atq | awk 'END{ print NR }') == 1 ]]
}
cp "$cfg" "$root/before.cfg"
refresh_ini eth1
grep -Fxq '[eth1]' "$ini"

stage=agent
state=$root/state
admin() { "$root/agent" --state-dir "$state" "$@"; }
admin token init >/dev/null
admin policy set --only-write-domain network >/dev/null
actions=network.interface.update,network.vlan.add,network.vlan.remove,network.bridge.update,network.bond.update
admin token issue --actions "$actions" --targets interface:eth1,interface:eth2,interface:br1,interface:bond1 --out "$root/write" >/dev/null
admin token issue --actions network.interfaces.get --targets host --out "$root/read" >/dev/null
export SSL_CERT_FILE=$root/server.crt
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj '/CN=unraid-ethernet-test' \
    -addext 'subjectAltName=IP:127.0.0.1' -keyout "$root/key" -out "$SSL_CERT_FILE" >/dev/null 2>&1
endpoint=https://127.0.0.1:19447
"$root/agent" --state-dir "$state" --adapters native --listen 127.0.0.1:19447 \
    --tls-cert "$SSL_CERT_FILE" --tls-key "$root/key" >"$root/agent.log" 2>&1 &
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
cli() {
    local grant=$1; shift
    "$root/cli" --json --server "$endpoint" --token-file "$root/$grant" "$@"
}
read_links() {
    local shape='map({ifname,mtu,master,addresses:([.addr_info[]?|{family,local,prefixlen}]|sort_by(.local))})|sort_by(.ifname)'
    cli read call network.interfaces.get >"$root/report"
    diff <(jq -S ".items|$shape" "$root/report") <(ip -j address | jq -S "$shape")
}
read_links
config_guard=$(sha256sum "$cfg" "$ini")
links() { ip -j -d link show | jq -cS '[.[]|{ifname,mtu,master,kind:.linkinfo.info_kind}]|sort_by(.ifname)'; }
link_guard=$(links)
refuse() {
    local action=$1 data=$2 expected=$3 req
    req=$(cat /proc/sys/kernel/random/uuid)
    if cli write call "$action" --input "$data" --request-id "$req" --apply >"$root/result" 2>"$root/error"; then
        [[ $expected == failed ]]
        jq -e --arg req "$req" --arg action "$action" '.status=="failed" and .request_id==$req and .action==$action and (.results|length)==1 and .results[0].status=="failed"' "$root/result" >/dev/null
        cli write run lookup "$req" >"$root/lookup"
        jq -es '.[0]==.[1]' "$root/result" "$root/lookup" >/dev/null
    else
        [[ $expected == preflight && $(<"$root/error") == *'agent returned HTTP 502'* ]]
    fi
    [[ $(sha256sum "$cfg" "$ini") == "$config_guard" && $(links) == "$link_guard" ]]
    echo "PASS $action refused virtual endpoints ($expected), unchanged kernel links and native settings"
}
stage=api-physical-preconditions
refuse network.interface.update '{"target":"eth1","confirm":true,"mtu":1420,"address":"192.0.2.21/24"}' failed
refuse network.vlan.add '{"target":"eth1","vlan_id":71}' failed
refuse network.bridge.update '{"target":"eth1","previous_members":[],"members":["eth1","eth2"]}' preflight
refuse network.bond.update '{"target":"eth1","previous_members":[],"members":["eth1","eth2"],"mode":1}' preflight

stage=api-existing-vlan
ip link add link eth1 name eth1.71 type vlan id 71
ip link set eth1.71 up
printf 'VLANS[1]="2"\nVLANID[1,1]="71"\n' >>"$cfg"
refresh_ini eth1
grep -Fxq 'VLANID:1="71"' "$ini"
ip -j -d link show dev eth1.71 | jq -e '.[0] | .link=="eth1" and .linkinfo.info_data.id==71' >/dev/null
original_config_guard=$config_guard
config_guard=$(sha256sum "$cfg" "$ini")
link_guard=$(links)
refuse network.vlan.remove '{"target":"eth1","vlan_id":71,"confirm":true}' failed
ip link del eth1.71
cp "$root/before.cfg" "$cfg"
refresh_ini eth1
config_guard=$original_config_guard
[[ $(sha256sum "$cfg" "$ini") == "$config_guard" ]]

stage=native-inet1-start
# Use a bridge + bond topology so rc.inet1 uses its native bridge path. No
# macvtap driver or DHCP hooks are needed. Each address is documentation space.
cat >"$cfg" <<'CONFIG'
SYSNICS="2"
IFNAME[0]="eth0"
IFNAME[1]="br1"
BONDNAME[1]="bond1"
BONDNICS[1]="eth1 eth2"
BONDING_MODE[1]="1"
BONDING_MIIMON[1]="100"
BRNAME[1]="br1"
BRNICS[1]="bond1"
BRSTP[1]="0"
BRFD[1]="0"
MTU[1]="1420"
USE_MTU[1]="yes"
PROTOCOL[1]="ipv4"
USE_DHCP[1]="no"
IPADDR[1]="192.0.2.21"
NETMASK[1]="255.255.255.0"
VLANS[1]="2"
VLANID[1,1]="71"
PROTOCOL[1,1]="ipv4"
USE_DHCP[1,1]="no"
IPADDR[1,1]="198.51.100.21"
NETMASK[1,1]="255.255.255.0"
CONFIG
/etc/rc.d/rc.inet1 br1_start
refresh_ini br1
stage=native-kernel-and-emhttp
for name in br1 br1.71 bond1 bond1.71; do [[ -e /sys/class/net/$name ]]; done
[[ $(cat /sys/class/net/br1/mtu) == 1420 ]]
[[ $(cat /sys/class/net/bond1/bonding/mode) == 'active-backup 1' ]]
[[ $(cat /sys/class/net/bond1/bonding/miimon) == 100 && $(cat /sys/class/net/bond1/bonding/primary) == eth1 ]]
[[ $(tr ' ' '\n' </sys/class/net/bond1/bonding/slaves | sort | xargs) == 'eth1 eth2' ]]
[[ $(readlink -f /sys/class/net/bond1/master) == "$(readlink -f /sys/class/net/br1)" ]]
[[ $(readlink -f /sys/class/net/bond1.71/master) == "$(readlink -f /sys/class/net/br1.71)" ]]
[[ $(cat /sys/class/net/br1/bridge/stp_state) == 0 && $(cat /sys/class/net/br1/bridge/forward_delay) == 0 ]]
ip -j -d link show dev bond1.71 | jq -e '.[0] | .link=="bond1" and .linkinfo.info_kind=="vlan" and .linkinfo.info_data.id==71' >/dev/null
for row in 'br1 192.0.2.21' 'br1.71 198.51.100.21'; do
    read -r name addr <<<"$row"
    ip -j -4 addr show dev "$name" | jq -e --arg ip "$addr" 'any(.[0].addr_info[]; .local==$ip and .prefixlen==24)' >/dev/null
done
for line in 'BONDING="yes"' 'BONDING_MODE="1"' 'BONDNICS="eth1,eth2"' 'BRIDGING="yes"' 'BRNICS="bond1"' 'MTU="1420"' 'VLANID:1="71"' 'IPADDR:0="192.0.2.21"' 'IPADDR:1="198.51.100.21"'; do
    grep -Fxq "$line" "$ini"
done
read_links
echo 'PASS native rc.inet1 and create_network_ini plus Agent HTTPS read: two static addresses, MTU 1420, VLAN 71, bridge masters and active-backup bond membership'
stage=native-inet1-stop
/etc/rc.d/rc.inet1 br1_stop
cp "$root/before.cfg" "$cfg"
refresh_ini eth1
for name in br1 br1.71 bond1 bond1.71; do [[ ! -e /sys/class/net/$name ]]; done
for name in eth1 eth2; do [[ -e /sys/class/net/$name && ! -e /sys/class/net/$name/master ]]; done
[[ $(sha256sum "$cfg" "$ini") == "$config_guard" ]]
read_links
echo 'PASS native stop removed both bridges, bond and VLAN, released both virtual members and restored settings and emhttp readback'
