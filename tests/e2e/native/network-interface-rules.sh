#!/bin/bash
# Stage name permutations for two disposable QEMU CDC Ethernet devices.
# Pass absolute TEST_AGENT and TEST_CLI paths inside the designated guest.
# The real boot volume and the original namespace never receive a udev rule.
set +x
set -Eeuo pipefail
umask 077
macs=(52:54:00:74:01:e1 52:54:00:74:01:e2)
stage=identity
trap 'printf "FAIL interface rules at %s, line %d\n" "$stage" "$LINENO" >&2' ERR

usb_bus() { ethtool -i "$1" | sed -n 's/^bus-info: //p'; }
usb_identity() {
    local index=$1 name=usb$1
    [[ $(cat "/sys/class/net/$name/address") == "${macs[index]}" ]]
    [[ $(basename "$(readlink -f "/sys/class/net/$name/device/driver")") == cdc_ether ]]
    ip -j addr show dev "$name" | jq -e 'length==1 and (.[0] | (.flags | index("UP"))==null and .mtu==1500 and .master==null and (.addr_info | length)==0)' >/dev/null
}
original_state() {
    ip -j addr | jq -cS 'map({ifname,address,mtu,master,up:(.flags|index("UP")!=null),addresses:[.addr_info[] | {local,prefixlen}]}) | sort_by(.ifname)'
    for family in -4 -6; do ip -j "$family" route show table main | jq -cS 'map({dst,dev,gateway,metric,protocol})|sort_by(.dst,.dev,.metric)'; done
    for path in /boot/config/network-rules.cfg /tmp/network-rules.tmp; do
        if [[ -e $path ]]; then sha256sum "$path"; else echo "absent $path"; fi
    done
}
if (($# == 0)); then
    : "${TEST_AGENT:?}" "${TEST_CLI:?}"
    [[ $EUID == 0 && -x $TEST_AGENT && -x $TEST_CLI && $(uname -r) == *-Unraid ]]
    grep -qx 'version="7.4.1"' /etc/unraid-version
    [[ $(lsblk -dnro SERIAL /dev/nvme0n1) == DEVBOOT1 && $(lsblk -dnro SERIAL /dev/sda) == DEVDATA1 ]]
    usb_identity 0
    usb_identity 1
    buses=("$(usb_bus usb0)" "$(usb_bus usb1)")
    [[ ${buses[0]} == usb-* && ${buses[1]} == usb-* && ${buses[0]} != "${buses[1]}" ]]
    before=$(original_state)
    exec 7</proc/self/ns/net 8</proc/self/ns/mnt 9<"$TEST_AGENT" 10<"$TEST_CLI"
    rc=0
    unshare --net --mount --pid --fork --mount-proc --kill-child=KILL --propagation private \
        /bin/bash "$(readlink -f "$0")" --inside "${buses[@]}" || rc=$?
    usb_identity 0
    usb_identity 1
    [[ $(usb_bus usb0) == "${buses[0]}" && $(usb_bus usb1) == "${buses[1]}" ]]
    [[ $(original_state) == "$before" ]]
    ((rc == 0)) || exit "$rc"
    echo 'PASS original interfaces, routes, boot rules and pending marker preserved'
    echo 'NETWORK_INTERFACE_RULES_ACCEPTANCE_PASS'
    exit 0
fi

[[ $# == 3 && $1 == --inside && $$ == 1 && $EUID == 0 ]]
buses=("$2" "$3")
[[ $(readlink /proc/self/fd/7) == net:* && $(readlink /proc/self/fd/8) == mnt:* ]]
[[ $(readlink /proc/self/fd/7) != "$(readlink /proc/self/ns/net)" && $(readlink /proc/self/fd/8) != "$(readlink /proc/self/ns/mnt)" ]]
[[ $(findmnt -n -o PROPAGATION --target /boot) == private ]]
for dir in /run /boot /tmp; do mount -t tmpfs -o mode=0755,nosuid,nodev tmpfs "$dir"; done
root=/run/interface-rule-test
mkdir -m 0700 "$root"
install -m 0700 /proc/self/fd/9 "$root/agent"
install -m 0700 /proc/self/fd/10 "$root/cli"
mount -t sysfs -o ro,nosuid,nodev,noexec sysfs /sys
mkdir -p /run/netns /boot/config
touch /run/netns/{original,test}
mount --bind /proc/self/fd/7 /run/netns/original
mount --bind /proc/self/ns/net /run/netns/test
exec 7<&- 8<&- 9<&- 10<&-
unset HTTP_PROXY HTTPS_PROXY ALL_PROXY http_proxy https_proxy all_proxy
export no_proxy=127.0.0.1 NO_PROXY=127.0.0.1
nsip() { nsenter --net=/run/netns/original ip "$@"; }
moved=()
agentpid=
cleanup() {
    local rc=$? i name
    trap - EXIT ERR
    set +e
    if [[ -n $agentpid ]]; then kill "$agentpid" 2>/dev/null; wait "$agentpid" 2>/dev/null; fi
    for i in "${moved[@]}"; do
        name=eth$((i+1))
        [[ -d /sys/class/net/$name ]] || name=usb$i
        if [[ $(usb_bus "$name") != "${buses[i]}" || $(cat "/sys/class/net/$name/address") != "${macs[i]}" ]] ||
           [[ $(basename "$(readlink -f "/sys/class/net/$name/device/driver")") != cdc_ether ]]; then rc=1; continue; fi
        if [[ $name != "usb$i" ]]; then ip link set dev "$name" name "usb$i" || { rc=1; continue; }; fi
        ip link set dev "usb$i" netns original || rc=1
    done
    exit "$rc"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
stage=private-nics
for i in 0 1; do
    name=usb$i
    driver=$(nsenter --net=/run/netns/original ethtool -i "$name")
    grep -Fxq 'driver: cdc_ether' <<<"$driver"
    grep -Fxq "bus-info: ${buses[i]}" <<<"$driver"
    nsip -j addr show dev "$name" | jq -e --arg mac "${macs[i]}" 'length==1 and (.[0]|.address==$mac and (.flags|index("UP"))==null and .master==null and (.addr_info|length)==0)' >/dev/null
    nsip link set dev "$name" netns test
    moved+=("$i")
    ip link set dev "$name" name "eth$((i+1))"
done
ip link set lo up
[[ $(ip -j link | jq -c '[.[].ifname]|sort') == '["eth1","eth2","lo"]' ]]

rules=/boot/config/network-rules.cfg
marker=/tmp/network-rules.tmp
fixture() {
    local first=$1 second=$2
    printf '%s\r\n' '# private fixture, literal eth1 and eth2 in this comment' '' \
        "SUBSYSTEM==\"net\", ACTION==\"add\", DRIVERS==\"?*\", ATTR{address}==\"${macs[0]}\", ATTR{dev_id}==\"0x0\", ATTR{type}==\"1\", KERNEL==\"eth*\", NAME=\"$first\"" \
        '# second device' \
        "SUBSYSTEM==\"net\", ACTION==\"add\", DRIVERS==\"?*\", ATTR{address}==\"${macs[1]}\", ATTR{dev_id}==\"0x0\", ATTR{type}==\"1\", KERNEL==\"eth*\", NAME=\"$second\"" \
        'SUBSYSTEM=="net", ATTR{address}=="02:00:00:00:00:1a", NAME="wlan0"'
}
fixture eth1 eth2 >"$root/original"
fixture eth2 eth1 >"$root/swapped"
cp "$root/original" "$rules"
[[ ! -e $marker && $(stat -f -c %t /boot) == 1021994 && $(stat -f -c %t /tmp) == 1021994 ]]
stage=private-agent
admin() { "$root/agent" --state-dir "$root/state" "$@"; }
admin token init >/dev/null
admin policy set --only-write-domain network >/dev/null
admin token issue --actions network.interface_rules.get,network.interface_rules.update --targets host --out "$root/operator" >/dev/null
export SSL_CERT_FILE=$root/cert
openssl req -x509 -nodes -newkey rsa:2048 -days 1 -subj '/CN=interface-rules' \
    -addext 'subjectAltName=IP:127.0.0.1' -keyout "$root/key" -out "$SSL_CERT_FILE" >/dev/null 2>&1
endpoint=https://127.0.0.1:19447
"$root/agent" --adapters native --state-dir "$root/state" --listen 127.0.0.1:19447 \
    --tls-cert "$SSL_CERT_FILE" --tls-key "$root/key" >"$root/agent.log" 2>&1 &
agentpid=$!
for ((i=0; i<60; i++)); do
    kill -0 "$agentpid"
    if [[ $(curl -s --max-time 1 --cacert "$SSL_CERT_FILE" -o /dev/null -w '%{http_code}' "$endpoint/api/v2/openapi.json") == 401 ]]; then break; fi
    sleep 0.5
done
ss -H -ltnp 'sport = :19447' | grep -Fq "pid=$agentpid,"
cli() { "$root/cli" --json --server "$endpoint" --token-file "$root/operator" "$@"; }
boot=$(cat /proc/sys/kernel/random/boot_id)
read_state() {
    local a=$1 b=$2 pending=$3 checksum
    checksum=$(sha256sum "$rules" | cut -d' ' -f1)
    cli call network.interface_rules.get | jq -e --arg a "$a" --arg b "$b" --arg live1 "${macs[0]}" --arg live2 "${macs[1]}" \
        --arg boot "$boot" --arg hash "$checksum" --arg pending "$pending" '.values | .boot_id==$boot and .["saved.sha256"]==$hash and
        .["saved.eth1"]==$a and .["saved.eth2"]==$b and .["running.eth1"]==$live1 and .["running.eth2"]==$live2 and .reboot_required==$pending' >/dev/null
    [[ $(cat /sys/class/net/eth1/address) == "${macs[0]}" && $(cat /sys/class/net/eth2/address) == "${macs[1]}" ]]
}
write_state() {
    local first=$1 second=$2 expected=$3 request input hash
    request=$(cat /proc/sys/kernel/random/uuid)
    input=$(jq -cn --arg a "$first" --arg b "$second" '{rules:[{interface:"eth1",mac:$a},{interface:"eth2",mac:$b}]}')
    cli call network.interface_rules.update --request-id "$request" --apply --input "$input" >"$root/receipt" 2>"$root/cli.log"
    cmp "$expected" "$rules"
    hash=$(sha256sum "$expected" | cut -d' ' -f1)
    jq -e --arg req "$request" --arg hash "$hash" '.request_id==$req and .action=="network.interface_rules.update" and .status=="succeeded" and
        .targets==["host"] and (.results|length)==1 and .results[0].status=="succeeded" and .results[0].evidence.ref==$hash' "$root/receipt" >/dev/null
    cli run lookup "$request" >"$root/lookup"
    jq -es '.[0]==.[1]' "$root/receipt" "$root/lookup" >/dev/null
    [[ -f $marker && ! -L $marker && ! -s $marker ]]
    read_state "$first" "$second" true
}
stage=saved-and-live-read
read_state "${macs[0]}" "${macs[1]}" false
stage=reject-foreign-mac
request=$(cat /proc/sys/kernel/random/uuid)
input=$(jq -cn --arg a "${macs[0]}" '{rules:[{interface:"eth1",mac:$a},{interface:"eth2",mac:"52:54:00:74:01:ff"}]}')
cli call network.interface_rules.update --request-id "$request" --apply --input "$input" >"$root/rejected" 2>"$root/cli.log"
cli run lookup "$request" >"$root/lookup"
jq -es --arg req "$request" '.[0]==.[1] and (.[0] | .request_id==$req and .status=="failed" and .targets==["host"] and (.results|length)==1 and .results[0].status=="failed")' "$root/rejected" "$root/lookup" >/dev/null
cmp "$root/original" "$rules"
[[ ! -e $marker ]]
read_state "${macs[0]}" "${macs[1]}" false
echo 'PASS foreign MAC rejected, saved bytes, live MACs and absent marker preserved'
stage=stage-swap
write_state "${macs[1]}" "${macs[0]}" "$root/swapped"
stage=restore-saved-rules
write_state "${macs[0]}" "${macs[1]}" "$root/original"
echo 'PASS two staged rules exchanged and restored byte-for-byte, pending marker retained, permanent live MACs stable, both receipts confirmed by lookup'
