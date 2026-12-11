#!/bin/bash
# Run inside the designated disposable Unraid 7.4.1 guest.
# TEST_BOOT_DISK, TEST_BOOT_SERIAL and TEST_CLI identify the guest and client.
# TEST_AGENT optionally selects a candidate agent instead of the installed one.
set +x
set -Eeuo pipefail
umask 077
stage=guest-identification
trap 'printf "FAIL route acceptance at %s (line %s)\n" "$stage" "$LINENO" >&2' ERR

device=rte2e0
dest4=198.51.100.128/25
dest6=2001:db8:252::/64
if [[ $# == 0 ]]; then
    : "${TEST_BOOT_DISK:?}" "${TEST_BOOT_SERIAL:?}" "${TEST_CLI:?}"
    [[ $EUID == 0 && -b $TEST_BOOT_DISK ]]
    [[ $(lsblk -ndo SERIAL "$TEST_BOOT_DISK" | xargs) == "$TEST_BOOT_SERIAL" ]]
    grep -qx 'version="7.4.1"' /etc/unraid-version
    [[ $(uname -r) == *-Unraid ]]
    export TEST_AGENT=${TEST_AGENT:-/usr/local/sbin/unraid-agent}
    [[ -x $TEST_AGENT && -x $TEST_CLI ]]
    root=$(mktemp -d /tmp/unraid-network-routes.XXXXXXXX)
    trap 'rmdir -- "$root"' EXIT
    stage=outer-namespace
    # Only these observations take place in the guest's original netns.
    snapshot() {
        ip -j link show | jq -cS '[.[].ifname] | sort'
        for family in -4 -6; do
            ip -j "$family" route show table main | jq -cS \
                '[.[] | {dst,dev,gateway,metric,protocol}] | sort_by(.dst,.dev,.gateway,.metric,.protocol)'
        done
    }
    original=$(snapshot)
    [[ ! -e /sys/class/net/$device ]]
    # Inherited namespace descriptors let PID 1 prove isolation even after
    # procfs is remounted. Close them before starting any guest binary.
    exec 7</proc/self/ns/net 8</proc/self/ns/mnt
    unshare --mount --net --pid --fork --mount-proc --kill-child=KILL --propagation private \
        -- /bin/bash "$(readlink -f "$0")" --inside "$root"
    [[ $(snapshot) == "$original" && ! -e /sys/class/net/$device ]]
    echo 'PASS original guest interfaces and main IPv4/IPv6 routes match their pre-test values'
    echo 'NETWORK_ROUTES_ACCEPTANCE_PASS'
    exit 0
fi

stage=namespace-proof
[[ $# == 2 && $1 == --inside && $$ == 1 && $2 == /tmp/unraid-network-routes.* ]]
[[ $(readlink /proc/self/ns/net) != "$(readlink /proc/self/fd/7)" ]]
[[ $(readlink /proc/self/ns/mnt) != "$(readlink /proc/self/fd/8)" ]]
[[ $(readlink /proc/self/fd/7) == net:* && $(readlink /proc/self/fd/8) == mnt:* ]]
exec 7<&- 8<&-
[[ $(findmnt -n -o PROPAGATION --target /boot) == private ]]
root=$2
# Every test file, including token material, is under a private tmpfs. The
# private /boot and /run also contain the native agent's real recovery journal.
mount -t tmpfs -o mode=0700,nosuid,nodev tmpfs "$root"
install -m 0700 "$TEST_AGENT" "$root/agent"
install -m 0700 "$TEST_CLI" "$root/cli"
mount -t tmpfs -o mode=0700,nosuid,nodev tmpfs /boot
mkdir -p /boot/config/plugins
printf 'SYSNICS="1"\n' >/boot/config/network.cfg
mount -t tmpfs -o mode=0755,nosuid,nodev tmpfs /run
if [[ ! /var/run -ef /run ]]; then mount -t tmpfs -o mode=0755,nosuid,nodev tmpfs /var/run; fi
# rc.runlog can use a filesystem Unix socket outside the new netns.
if [[ -S /dev/log ]]; then touch "$root/empty"; mount --bind "$root/empty" /dev/log; fi
mount -t sysfs -o ro,nosuid,nodev,noexec sysfs /sys
agent=/usr/local/sbin/unraid-agent
if [[ ! -f $agent ]]; then
    # Expose the candidate's installed path for the actual restore.sh.
    mount -t tmpfs -o mode=0755,nosuid,nodev tmpfs /usr/local/sbin
    touch "$agent"
fi
mount --bind "$root/agent" "$agent"
cmp "$root/agent" "$agent"
[[ $(stat -f -c %t /boot/config/plugins) == 1021994 ]]
[[ $(stat -f -c %t /run) == 1021994 ]]
unset HTTP_PROXY HTTPS_PROXY ALL_PROXY http_proxy https_proxy all_proxy
export NO_PROXY=127.0.0.1 no_proxy=127.0.0.1

stage=private-link
ip -j link show | jq -e 'all(.[]; (.flags | index("UP")) == null)' >/dev/null
ip link set lo up
# Do not autoload dummy: on first load it may create dummy0 in init_net.
# Built-in drivers and already-loaded modules can create private links here.
available() {
    [[ -d /sys/module/$1 ]] || grep -Eq "(^|/)$1[.]ko$" "/lib/modules/$(uname -r)/modules.builtin"
}
if available dummy; then
    linktype=dummy
    ip link add "$device" type dummy
else
    available bridge
    linktype=bridge
    ip link add "$device" type bridge
    if available veth; then
        ip link add rte2eport type veth peer name rte2epeer
        ip link set rte2eport master "$device"
        ip link set rte2eport up
        ip link set rte2epeer up
    fi
fi
ip link set "$device" up
[[ -e /sys/class/net/$device ]]
ip -j -d link show dev "$device" | jq -e --arg kind "$linktype" 'length == 1 and .[0].linkinfo.info_kind == $kind' >/dev/null
# A bridge with no ports has no carrier. The scoped prefix tests still use
# that bridge. Use the private loopback for gateway recovery in that case.
gateway_dev=$device
if [[ $(cat "/sys/class/net/$device/carrier") != 1 ]]; then gateway_dev=lo; fi
ip -4 address add 192.0.2.2/24 dev "$gateway_dev"
ip -6 address add 2001:db8:251::2/64 dev "$gateway_dev" nodad
echo "PASS private $linktype interface $device; gateway tests use $gateway_dev"

stage=private-agent
state=$root/state
admin() { "$agent" --state-dir "$state" "$@"; }
actions=network.routing_rule.add,network.routing_rule.delete
targets="route:$dest4,route:$dest6,route:0.0.0.0/0,route:::/0"
admin token init >/dev/null
admin token issue --actions "$actions" --targets "$targets" --out "$root/operator" >/dev/null
admin policy set --only-write-domain network >/dev/null
export SSL_CERT_FILE=$root/server.crt
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj '/CN=unraid-route-e2e' \
    -addext 'subjectAltName=IP:127.0.0.1' -keyout "$root/key" -out "$SSL_CERT_FILE" >/dev/null 2>&1
endpoint=https://127.0.0.1:19447
"$agent" --state-dir "$state" --adapters native --listen 127.0.0.1:19447 \
    --tls-cert "$SSL_CERT_FILE" --tls-key "$root/key" >"$root/agent.log" 2>&1 &
pid=$!
stop_agent() {
    kill "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
}
trap stop_agent EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
[[ $(readlink "/proc/$pid/ns/net") == "$(readlink /proc/self/ns/net)" ]]
ready=false
for ((i=0; i<60; i++)); do
    kill -0 "$pid"
    if [[ $(curl --silent --max-time 2 --cacert "$SSL_CERT_FILE" -o /dev/null -w '%{http_code}' "$endpoint/api/v2/openapi.json") == 401 ]]; then
        ready=true
        break
    fi
    sleep 1
done
[[ $ready == true ]]

cli() { "$root/cli" --json --server "$endpoint" --token-file "$root/operator" "$@"; }
metric=3137
sibling=9137
change() {
    local op=$1 target=$2 dev=$3 gw=${4:-} req payload
    req=$(cat /proc/sys/kernel/random/uuid)
    payload=$(jq -cn --arg t "$target" --arg dev "$dev" --arg gw "$gw" --argjson metric "$metric" \
        '{target:$t,interface:$dev,metric:$metric} + (if $gw=="" then {} else {gateway:$gw} end)')
    cli call "network.routing_rule.$op" --request-id "$req" --input "$payload" --apply >"$root/receipt" 2>"$root/cli-stderr"
    jq -e --arg key "$req" --arg op "network.routing_rule.$op" --arg t "route:$target" '
        .request_id==$key and .action==$op and .targets==[$t] and .status=="succeeded" and
        (.results|length)==1 and .results[0].target==$t and .results[0].status=="succeeded" and
        (.results[0].evidence.ref|type=="string" and length>0)' "$root/receipt" >/dev/null
    cli run lookup "$req" >"$root/lookup"
    jq -es '.[0]==.[1]' "$root/receipt" "$root/lookup" >/dev/null
}
kernel_route() {
    local family=$1 target=$2 dev=$3 gw=$4 expected=$5
    ip -j -details "$family" route show table main exact "$target" |
        jq -e --arg dev "$dev" --arg gw "$gw" --argjson metric "$metric" --argjson count "$expected" '
            [.[]|select(.metric==$metric)] as $rows | ($rows|length)==$count and
            all($rows[]; .dev==$dev and (.gateway//"")==$gw and .type=="unicast" and .protocol=="boot")' >/dev/null
}
recover() {
    local ref
    ref=$(jq -er '.results[0].evidence.ref' "$root/receipt")
    [[ $ref =~ ^/boot/config/plugins/unraid-cli/recovery/route-[0-9a-f-]{36}/restore\.sh$ ]]
    [[ -f $ref && $(stat -f -c %t "$ref") == 1021994 ]]
    sh "$ref" | jq -e '.ref | type == "string" and length > 0' >/dev/null
}
for family in -4 -6; do
    if [[ $family == -4 ]]; then target=$dest4; default=0.0.0.0/0; gw=192.0.2.1
    else target=$dest6; default=::/0; gw=2001:db8:251::1; fi
    stage="IPv${family#-}-scoped-route"
    kernel_route "$family" "$target" "$device" '' 0
    change add "$target" "$device"
    kernel_route "$family" "$target" "$device" '' 1
    change delete "$target" "$device"
    kernel_route "$family" "$target" "$device" '' 0
    echo "PASS IPv${family#-} prefix add and delete, kernel readback and durable CLI lookup"

    stage="IPv${family#-}-default-recovery"
    ip "$family" route add default via "$gw" dev "$gateway_dev" proto static metric "$sibling"
    baseline=$(ip -j -details "$family" route show table main exact "$default" | jq -cS .)
    change add "$default" "$gateway_dev" "$gw"
    kernel_route "$family" "$default" "$gateway_dev" "$gw" 1
    recover
    recover
    [[ $(ip -j -details "$family" route show table main exact "$default" | jq -cS .) == "$baseline" ]]
    change add "$default" "$gateway_dev" "$gw"
    change delete "$default" "$gateway_dev" "$gw"
    kernel_route "$family" "$default" "$gateway_dev" "$gw" 0
    recover
    kernel_route "$family" "$default" "$gateway_dev" "$gw" 1
    change delete "$default" "$gateway_dev" "$gw"
    [[ $(ip -j -details "$family" route show table main exact "$default" | jq -cS .) == "$baseline" ]]
    echo "PASS IPv${family#-} default add/delete, console recovery for both directions and unchanged sibling"
done
