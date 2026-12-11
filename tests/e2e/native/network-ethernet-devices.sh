#!/bin/bash
# The disposable Unraid guest has two USB Ethernet devices on private QEMU
# hub 41. Bind to their exact MACs and driver, and return both after every run.
set +x
set -Eeuo pipefail
umask 077
stage=identity
trap 'printf "FAIL Ethernet devices at %s, line %d\n" "$stage" "$LINENO" >&2' ERR
macs=(52:54:00:74:01:e1 52:54:00:74:01:e2)
: "${TEST_AGENT:?}" "${TEST_CLI:?}"
[[ $EUID == 0 && -x $TEST_AGENT && -x $TEST_CLI && $(uname -r) == *-Unraid ]]
grep -qx 'version="7.4.1"' /etc/unraid-version
[[ $(lsblk -dnro SERIAL /dev/nvme0n1) == DEVBOOT1 && $(lsblk -dnro SERIAL /dev/sda) == DEVDATA1 ]]
port_identity() {
    local n=$1 mac=$2
    [[ $(cat "/sys/class/net/$n/address") == "$mac" && $(basename "$(readlink -f "/sys/class/net/$n/device/driver")") == cdc_ether ]]
    ip -j addr show dev "$n" | jq -e 'length==1 and (.[0] | (.flags|index("UP"))==null and .mtu==1500 and .master==null and (.addr_info|length)==0)' >/dev/null
}
baseline() {
    ip -j addr show | jq -cS 'map({ifname,address,mtu,master,up:(.flags|index("UP")!=null),ips:(.addr_info|map({local,prefixlen})|sort_by(.local))})|sort_by(.ifname)'
    for family in -4 -6; do ip -j "$family" route show table main | jq -cS 'map({dst,dev,gateway,metric,protocol})|sort_by(.dst,.dev,.metric)'; done
    sha256sum /boot/config/network.cfg /etc/resolv.conf /etc/issue
}
if (($# == 0)); then
    for i in 0 1; do port_identity "usb$i" "${macs[i]}"; done
    before=$(baseline)
    root=$(mktemp -d /tmp/unraid-native-nics.XXXXXXXX)
    trap 'rmdir "$root"' EXIT
    exec 7</proc/self/ns/net 8</proc/self/ns/mnt
    rc=0
    unshare --net --mount --pid --fork --mount-proc --kill-child=KILL --propagation private \
        /bin/bash "$(readlink -f "$0")" --inside "$root" || rc=$?
    # The private namespaces have gone away. Independently check the exact
    # guest hardware and network state, including the management path.
    for i in 0 1; do port_identity "usb$i" "${macs[i]}"; done
    [[ $(baseline) == "$before" ]]
    echo 'RESTORED usb0/usb1 original MACs, names, MTU, DOWN state and guest network baseline'
    exit "$rc"
fi
[[ $# == 2 && $1 == --inside && $$ == 1 && $2 == /tmp/unraid-native-nics.* ]]
[[ $(readlink /proc/self/fd/7) != "$(readlink /proc/self/ns/net)" && $(readlink /proc/self/fd/8) != "$(readlink /proc/self/ns/mnt)" ]]
[[ $(findmnt -n -o PROPAGATION --target /boot) = private ]]
stage=private-mounts
root=$2
mount -t tmpfs -o mode=0700,nodev,nosuid tmpfs "$root"
install -m 0700 "$TEST_AGENT" "$root/agent"
install -m 0700 "$TEST_CLI" "$root/cli"
mount -t sysfs -o ro,nosuid,nodev,noexec sysfs /sys
at_uid=$(stat -c %u /var/spool/atjobs)
at_gid=$(stat -c %g /var/spool/atjobs)
at_mode=$(stat -c %a /var/spool/atjobs)
for point in /boot /run /var/local/emhttp /var/spool; do mount -t tmpfs -o mode=0755,nodev,nosuid tmpfs "$point"; done
if [[ ! /run -ef /var/run ]]; then mount --bind /run /var/run; fi
mkdir -p /run/netns /boot/config/plugins
install -d -m "$at_mode" -o "$at_uid" -g "$at_gid" /var/spool/atjobs /var/spool/atspool
printf '00000\n' >/var/spool/atjobs/.SEQ
chown "$at_uid:$at_gid" /var/spool/atjobs/.SEQ
chmod 0600 /var/spool/atjobs/.SEQ
touch "$root"/{issue,resolv,log-sink}
mount --bind "$root/issue" /etc/issue
mount --bind "$root/resolv" /etc/resolv.conf
if [[ -S /dev/log ]]; then mount --bind "$root/log-sink" /dev/log; fi
unset reason interface protocol HTTP_PROXY HTTPS_PROXY ALL_PROXY http_proxy https_proxy all_proxy
export NO_PROXY=127.0.0.1 no_proxy=127.0.0.1
touch /run/netns/{original,lab}
mount --bind /proc/self/fd/7 /run/netns/original
mount --bind /proc/self/ns/net /run/netns/lab
exec 7<&- 8<&-
ip netns add peer
nsip() { local ns=$1; shift; nsenter --net="/run/netns/$ns" ip "$@"; }
nsip peer link set lo up
ip link set lo up
moved=()
pid=
cleanup() {
    local rc=$? i ns dev mac found
    trap - EXIT ERR
    set +e
    if [[ -n $pid ]]; then kill "$pid" 2>/dev/null; wait "$pid" 2>/dev/null; fi
    for i in "${moved[@]}"; do
        mac=${macs[i]};found=false
        # These names were reserved while the namespaces were empty. Confirm
        # hardware using its USB bus identity even if bonding changed its MAC.
        for ns in lab peer; do
            for dev in "eth$((1+i))" "usb$i"; do
                local driver
                driver=$(nsenter --net="/run/netns/$ns" ethtool -i "$dev" 2>/dev/null)
                if ! grep -qx 'driver: cdc_ether' <<<"$driver" || ! grep -Fqx "bus-info: usb-0000:00:04.0-$((1+i))" <<<"$driver"; then continue; fi
                nsip "$ns" link set "$dev" nomaster 2>/dev/null
                nsip "$ns" addr flush dev "$dev"
                nsip "$ns" link set "$dev" down
                # Discard only the test VLAN/macvtap devices in this netns.
                for child in "vhost$((1+i)).71" "vhost$((1+i))" "$dev.71"; do
                    if nsip "$ns" link show dev "$child" >/dev/null 2>&1; then nsip "$ns" link del dev "$child"; fi
                done
                nsip "$ns" link set "$dev" mtu 1500
                if [[ $(nsip "$ns" -j link show dev "$dev"|jq -r '.[0].address') != "$mac" ]]; then nsip "$ns" link set "$dev" address "$mac"; fi
                if [[ $dev != "usb$i" ]]; then nsip "$ns" link set "$dev" name "usb$i" || continue; fi
                if nsip "$ns" link set "usb$i" netns original; then found=true; fi
                break
            done
            [[ $found == false ]] || break
        done
        if [[ $found != true ]]; then echo "Failed to restore authorized usb$i" >&2;rc=1; fi
    done
    exit "$rc"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
stage=assign-two-ports
for i in 0 1; do
    dev=usb$i
    nsip original -j addr show dev "$dev" | jq -e --arg m "${macs[i]}" 'length==1 and (.[0]|.address==$m and (.flags|index("UP"))==null and .master==null and (.addr_info|length)==0)' >/dev/null
    driver=$(nsenter --net=/run/netns/original ethtool -i "$dev")
    grep -qx 'driver: cdc_ether' <<<"$driver"
    grep -Fqx "bus-info: usb-0000:00:04.0-$((1+i))" <<<"$driver"
    nsip original link set "$dev" netns lab
    moved+=("$i")
    ip link set "$dev" name "eth$((1+i))"
done
[[ -e /sys/class/net/eth1/device && -e /sys/class/net/eth2/device ]]
ip link set eth2 netns peer
nsip peer link set eth2 up
nsip peer address add 192.0.2.2/24 dev eth2
nsip peer link add link eth2 name eth2.71 type vlan id 71
nsip peer link set eth2.71 up
nsip peer address add 198.51.100.2/24 dev eth2.71
ip link set eth1 up
ip address add 192.0.2.8/24 dev eth1
ping_peer() { ping -q -I "$1" -c 2 -W 2 "$2" >/dev/null; }
ping_peer eth1 192.0.2.2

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
IPADDR[1]="192.0.2.8"
NETMASK[1]="255.255.255.0"
MTU[1]="1500"
CONFIG
/usr/local/sbin/create_network_ini eth1 2>"$root/ini.log"
grep -Fqx '[eth1]' "$ini"
stage=agent
admin() { "$root/agent" --state-dir "$root/state" "$@"; }
admin token init >/dev/null
admin policy set --only-write-domain network >/dev/null
actions=network.interface.update,network.vlan.add,network.vlan.remove,network.bridge.update,network.bond.update
admin token issue --actions "$actions" --targets interface:eth1,interface:eth2,interface:br1,interface:bond1 --out "$root/write" >/dev/null
export SSL_CERT_FILE=$root/ca
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj '/CN=ethernet-device-e2e' -addext 'subjectAltName=IP:127.0.0.1' -keyout "$root/key" -out "$SSL_CERT_FILE" >/dev/null 2>&1
endpoint=https://127.0.0.1:19447
"$root/agent" --state-dir "$root/state" --adapters native --listen 127.0.0.1:19447 --tls-cert "$SSL_CERT_FILE" --tls-key "$root/key" >"$root/agent.log" 2>&1 &
pid=$!
for ((i=0;i<60;i++));do kill -0 "$pid"; if [[ $(curl -s --max-time 1 --cacert "$SSL_CERT_FILE" -o /dev/null -w '%{http_code}' "$endpoint/api/v2/openapi.json") == 401 ]];then break;fi;sleep 1;done
ss -H -ltnp 'sport = :19447'|grep -Fq "pid=$pid,"
cli() { "$root/cli" --json --server "$endpoint" --token-file "$root/write" "$@"; }
call() {
    local a=$1
    stage=$a
    if ! cli call "network.$a" --input "$2" --apply >"$root/out" 2>"$root/cli.log"; then
        printf 'CLI call failed for %s\n' "$a" >&2
        sed -E -n 's/^.*(HTTP [1-5][0-9][0-9]|backend_unavailable|target_unavailable|precondition_failed).*$/\1/p' "$root/cli.log" >&2
        return 1
    fi
    jq -c '{action,id,status,targets}' "$root/out"
    jq -e --arg a "network.$a" '.action==$a and .status=="succeeded" and .results[0].status=="succeeded"' "$root/out" >/dev/null
}
call interface.update '{"target":"eth1","address":"192.0.2.17/24","mtu":1400,"confirm":true}'
shfile=$(jq -er '.results[0].evidence.ref' "$root/out")
[[ $shfile == /boot/config/plugins/unraid-cli/recovery/ethernet-eth1-*/restore.sh && -f $shfile ]]
grep -Fqx 'IPADDR[1]="192.0.2.17"' "$cfg"
grep -Fqx 'IPADDR:0="192.0.2.17"' "$ini"
[[ $(cat /sys/class/net/eth1/mtu) == 1400 ]]
ping_peer eth1 192.0.2.2
stage=local-recovery
sh "$shfile" >"$root/recovery.log" 2>&1
grep -Fqx 'IPADDR[1]="192.0.2.8"' "$cfg"
[[ $(cat /sys/class/net/eth1/mtu) == 1500 ]]
ip -j addr show dev eth1 | jq -e '.[0].addr_info|any(.local=="192.0.2.8" and .prefixlen==24)' >/dev/null
ping_peer eth1 192.0.2.2
echo 'PASS static IPv4 and MTU, private peer ping, local console recovery and restored ping'
call vlan.add '{"target":"eth1","vlan_id":71,"address":"198.51.100.8/24"}'
ip -j -d link show dev eth1.71 | jq -e '.[0].linkinfo.info_kind=="vlan" and .[0].linkinfo.info_data.id==71' >/dev/null
ping_peer eth1.71 198.51.100.2
call vlan.remove '{"target":"eth1","vlan_id":71,"confirm":true}'
[[ ! -e /sys/class/net/eth1.71 ]]
ping_peer eth1 192.0.2.2
echo 'PASS tagged peer ping and VLAN removal'
call bridge.update '{"target":"eth1","previous_members":[],"members":["eth1"]}'
[[ $(basename "$(readlink -f /sys/class/net/eth1/master)") == br1 ]]
ping_peer br1 192.0.2.2
call bridge.update '{"target":"eth1","previous_members":["eth1"],"members":[]}'
ping_peer eth1 192.0.2.2
call bond.update '{"target":"eth1","previous_members":[],"members":["eth1"],"mode":1}'
[[ $(cat /sys/class/net/bond1/bonding/slaves) == eth1 ]]
ping_peer bond1 192.0.2.2
call bond.update '{"target":"eth1","previous_members":["eth1"],"members":[],"mode":1}'
ping_peer eth1 192.0.2.2
# Consume the second card as a real bond slave only after the independent
# peer checks. Active-backup selects one transmitting link on the shared hub.
stage=second-bond-member
nsip peer link del eth2.71
nsip peer link set eth2 down
nsip peer addr flush dev eth2
nsip peer link set eth2 netns lab
ip link set eth2 up
/usr/local/sbin/create_network_ini eth2 2>"$root/ini.log"
call bond.update '{"target":"eth1","previous_members":[],"members":["eth1","eth2"],"mode":1}'
[[ $(cat /sys/class/net/bond1/bonding/mode) == 'active-backup 1' && $(cat /sys/class/net/bond1/bonding/primary) == eth1 ]]
[[ $(tr ' ' '\n' </sys/class/net/bond1/bonding/slaves | sort | xargs) == 'eth1 eth2' ]]
[[ $(cat /sys/class/net/bond1/bonding/active_slave) == eth1 ]]
call bond.update '{"target":"eth1","previous_members":["eth1","eth2"],"members":[],"mode":1}'
[[ ! -e /sys/class/net/bond1 && ! -e /sys/class/net/eth1/master && ! -e /sys/class/net/eth2/master ]]
echo 'PASS both physical ports in active-backup, primary eth1, both members released'
echo 'NETWORK_ETHERNET_DEVICE_ACCEPTANCE_PASS'
