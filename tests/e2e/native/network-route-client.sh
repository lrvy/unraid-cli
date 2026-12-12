#!/bin/bash
# TEST_AGENT and TEST_CLI are candidate Linux/amd64 executables. The default
# veth run checks rejection. "e1000" uses only the two reserved lab adapters.
set +x
set -Eeuo pipefail
umask 077
stage=identity
trap 'printf "FAIL route client at %s, line %s\n" "$stage" "$LINENO" >&2' ERR
mac=(00:00:5e:00:53:e1 00:00:5e:00:53:e2)
private=/run/netns
: "${TEST_AGENT:?}" "${TEST_CLI:?}"
[[ $EUID == 0 && -x $TEST_AGENT && -x $TEST_CLI && $(uname -r) == *-Unraid ]]
grep -qx 'version="7.4.1"' /etc/unraid-version
port_identity() {
    local dev=$1 expected=$2
    [[ $dev =~ ^[a-zA-Z0-9][a-zA-Z0-9.]{0,14}$ && $dev != eth0 && $dev != bond0 && $dev != br0 ]]
    [[ $(ethtool -P "$dev") == "Permanent address: $expected" ]]
    ethtool -i "$dev" | grep -Fx 'driver: e1000' >/dev/null
    ip -j addr show dev "$dev" | jq -e --arg mac "$expected" '
        length==1 and (.[0] | .address==$mac and .mtu==1500 and .master==null and
            (.flags|index("UP"))==null and (.addr_info|length)==0)' >/dev/null
    for f in -4 -6; do [[ -z $(ip "$f" route show table all dev "$dev") ]]; done
}
if [[ ${1-} != --inside ]]; then
    mode=${1:-veth}; [[ $# -le 1 && ( $mode == veth || $mode == e1000 ) ]]
    for id in DEVBOOT1 DEVDATA1; do lsblk -ndo SERIAL | awk -v id="$id" '$1==id{n++}END{exit !(n==1)}'; done
    grep -Eq '^mdState="?STOPPED"?$' /var/local/emhttp/var.ini
    devs=(rtserver rtclient)
    if [[ $mode == e1000 ]]; then
        [[ $(cat /sys/class/net/bond0/bonding/slaves) == eth0 ]]
        for i in 0 1; do
            devs[i]=$(ip -j link | jq -er --arg mac "${mac[i]}" '[.[]|select(.address==$mac)]|select(length==1)|.[0].ifname')
            port_identity "${devs[i]}" "${mac[i]}"
        done
    fi
    snapshot() {
        ip -j addr | jq -cS 'map({ifname,address,mtu,master,up:(.flags|index("UP")!=null),ips:(.addr_info|map({local,prefixlen})|sort_by(.local))})|sort_by(.ifname)'
        for f in -4 -6; do ip -j "$f" route show table main | jq -cS 'sort_by(.dev,.dst,.metric) | map(del(.expires,.age))'; done
        sha256sum /boot/config/network.cfg
    }
    before=$(snapshot)
    scratch=$(mktemp -d /tmp/route-client.XXXXXXXX)
    trap 'rmdir -- "$scratch"' EXIT
    exec 7</proc/self/ns/net 8</proc/self/ns/mnt
    rc=0
    unshare --mount --net --pid --fork --mount-proc --kill-child=KILL --propagation private \
        /bin/bash "$(realpath "$0")" --inside "$scratch" "$mode" "${devs[@]}" || rc=$?
    if [[ $mode == e1000 ]]; then
        [[ $(cat /sys/class/net/bond0/bonding/slaves) == eth0 ]]
        for i in 0 1; do port_identity "${devs[i]}" "${mac[i]}"; done
    fi
    [[ $(snapshot) == "$before" ]]
    echo 'PASS original guest addressing, main routes and network.cfg restored'
    ((rc == 0)) || exit "$rc"
    printf 'NETWORK_ROUTE_CLIENT_%s_PASS\n' "${mode^^}"
    exit
fi
stage=private-namespace
[[ $# == 5 && $$ == 1 && $2 == /tmp/route-client.* && ( $3 == veth || $3 == e1000 ) ]]
[[ $(readlink /proc/self/fd/7) == net:* && $(readlink /proc/self/fd/8) == mnt:* ]]
[[ $(readlink /proc/self/ns/net) != "$(readlink /proc/self/fd/7)" && $(readlink /proc/self/ns/mnt) != "$(readlink /proc/self/fd/8)" ]]
r=$2 mode=$3 server=$4 client=$5
[[ $(findmnt -n -o PROPAGATION --target "$r") == private ]]
mount -t tmpfs -o mode=0700,nosuid,nodev tmpfs "$r"
install -m 0700 "$TEST_AGENT" "$r/agent"
install -m 0700 "$TEST_CLI" "$r/cli"
for path in /boot /run /var/local/emhttp; do mount -t tmpfs -o mode=0755,nosuid,nodev tmpfs "$path"; done
if [[ ! /var/run -ef /run ]]; then mount --bind /run /var/run; fi
if [[ -S /dev/log ]]; then touch "$r/log-sink"; mount --bind "$r/log-sink" /dev/log; fi
mount -t sysfs -o ro,nosuid,nodev,noexec sysfs /sys
mkdir -p "$private" /boot/config/plugins
printf 'SYSNICS="1"\n' >/boot/config/network.cfg
[[ $(stat -f -c %t /run) == 1021994 && $(stat -f -c %t /boot) == 1021994 ]]
touch "$private/original" "$private/server"
mount --bind /proc/self/fd/7 "$private/original"
mount --bind /proc/self/ns/net "$private/server"
exec 7<&- 8<&-
ip netns add client
ns() { local name=$1; shift; nsenter --net="$private/$name" "$@"; }
[[ $(ns client readlink /proc/self/ns/net) != "$(readlink /proc/self/ns/net)" ]]
moved=()
agent_pid=
cleanup() {
    local rc=$? i dev name error=0
    trap - EXIT ERR
    set +e
    if [[ -n $agent_pid ]]; then kill "$agent_pid" 2>/dev/null; wait "$agent_pid" 2>/dev/null; fi
    for i in "${moved[@]}"; do
        if [[ $i == 0 ]]; then name=server; dev=$server; else name=client; dev=$client; fi
        if [[ $(ns "$name" ethtool -P "$dev") != "Permanent address: ${mac[i]}" ]]; then error=1; continue; fi
        ns "$name" ip link set dev "$dev" down || error=1
        ns "$name" ip addr flush dev "$dev" || error=1
        ns "$name" ip link set dev "$dev" netns original || error=1
    done
    ((error == 0)) || rc=1
    exit "$rc"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
if [[ $mode == e1000 ]]; then
    for i in 0 1; do
        if [[ $i == 0 ]]; then dev=$server; name=server; else dev=$client; name=client; fi
        [[ $(ns original ethtool -P "$dev") == "Permanent address: ${mac[i]}" ]]
        ns original ip link set dev "$dev" netns "$name"
        moved+=("$i")
    done
    [[ -d /sys/class/net/$server/device && $(basename "$(readlink -f "/sys/class/net/$server/device/driver")") == e1000 ]]
else
    if [[ ! -d /sys/module/veth ]] && ! grep -Eq '(^|/)veth\.ko$' "/lib/modules/$(uname -r)/modules.builtin"; then
        echo 'BLOCKED veth driver unavailable without a guest-wide module load' >&2; exit 77
    fi
    ip link add "$server" type veth peer name "$client"
    ip link set "$client" netns client
    [[ ! -e /sys/class/net/$server/device ]]
fi
ip link set lo up
ns client ip link set lo up
ip link set dev "$server" up
ns client ip link set dev "$client" up
ip -4 addr add 192.0.2.10/24 dev "$server"
ns client ip -4 addr add 192.0.2.20/24 dev "$client"
ip -6 addr add 2001:db8:74::10/64 dev "$server" nodad
ns client ip -6 addr add 2001:db8:74::20/64 dev "$client" nodad
unset HTTP_PROXY HTTPS_PROXY ALL_PROXY http_proxy https_proxy all_proxy
export NO_PROXY='*' no_proxy='*' SSL_CERT_FILE=$r/cert
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj '/CN=private-route-client' \
    -addext 'subjectAltName=IP:192.0.2.10,IP:2001:db8:74::10' -keyout "$r/key" -out "$SSL_CERT_FILE" >/dev/null 2>&1
actions=network.routing_rule.add,network.routing_rule.delete
targets=route:0.0.0.0/0,route:::/0,route:192.0.2.0/24,route:2001:db8:74::/64
admin() { "$r/agent" --state-dir "$r/state" "$@"; }
admin token init >/dev/null
admin policy set --only-write-domain network >/dev/null
admin token issue --actions "$actions" --targets "$targets" --out "$r/token" >/dev/null
{ printf 'Authorization: Bearer '; cat "$r/token"; } >"$r/header"
cat >"$r/session.php" <<'PHP'
<?php
[$script,$base,$ca,$header,$peer]=$argv;
$curl=curl_init($base.'/api/v2/domains');
curl_setopt_array($curl,[CURLOPT_HTTP_VERSION=>CURL_HTTP_VERSION_1_1,CURLOPT_HTTPHEADER=>[trim(file_get_contents($header))],
    CURLOPT_RETURNTRANSFER=>true,CURLOPT_CAINFO=>$ca,CURLOPT_NOPROXY=>'*',CURLOPT_TIMEOUT=>4]);
$port=null;
while (($line=fgets(STDIN))!==false && trim($line)==='check') {
    $body=curl_exec($curl); $info=curl_getinfo($curl);
    if ($body===false || $info['http_code']!==200 || $info['local_ip']!==$peer ||
        !in_array('network',json_decode($body,true)['domains']??[],true) ||
        curl_getinfo($curl,CURLINFO_NUM_CONNECTS)!==($port===null?1:0) ||
        ($port!==null && $info['local_port']!==$port)) exit(1);
    $port=$info['local_port']; echo $port,PHP_EOL; flush();
}
PHP
check_session() { printf 'check\n' >&"${SESSION[1]}"; read -r -t 6 -u "${SESSION[0]}" probe_port; [[ $probe_port =~ ^[1-9][0-9]*$ ]]; }
fib() {
    ip -j -details "$family" route get fibmatch "$peer" from "$local_ip" ipproto tcp sport 19447 dport "$probe_port" |
        jq -e --arg dst "$1" --arg dev "$server" 'length==1 and .[0].type=="unicast" and .[0].dst==$dst and .[0].dev==$dev' >/dev/null
}
http_plan_error() {
    local op=$1 target=$2 want=$3 code=$4 body status
    body=$(jq -nc --arg a "network.routing_rule.$op" --arg t "$target" --arg d "$server" --arg gw "$gw" --arg z "$default" \
        '{action:$a,input:({target:$t,interface:$d,metric:3137}+(if $t==$z then {gateway:$gw} else {} end))}')
    status=$(ns client curl -gsS --max-time 6 --noproxy '*' --cacert "$SSL_CERT_FILE" -H @"$r/header" -H 'Content-Type: application/json' \
        --data-binary "$body" -o "$r/error" -w '%{http_code}' "$endpoint/api/v2/workflows/network.routing_rule/plans")
    [[ $status == "$want" ]] && jq -e --arg c "$code" '.code==$c' "$r/error" >/dev/null
}
cli() { ns client "$r/cli" --json --server "$endpoint" --token-file "$r/token" "$@"; }
change() {
    local op=$1 id body
    id=$(cat /proc/sys/kernel/random/uuid)
    body=$(jq -nc --arg t "$default" --arg g "$gw" --arg d "$server" '{target:$t,gateway:$g,interface:$d,metric:3137}')
    cli call "network.routing_rule.$op" --input "$body" --apply --request-id "$id" >"$r/receipt"
    jq -e --arg a "network.routing_rule.$op" --arg t "route:$default" --arg id "$id" '
        .action==$a and .targets==[$t] and .request_id==$id and .status=="succeeded" and
        (.results|length)==1 and .results[0].status=="succeeded" and (.results[0].evidence.ref | startswith("/boot/config/plugins/unraid-cli/recovery/route-"))' "$r/receipt" >/dev/null
    cli run lookup "$id" >"$r/lookup"
    jq -es '.[0]==.[1]' "$r/receipt" "$r/lookup" >/dev/null
}
main_routes() { ip -j -details "$family" route show table main | jq -cS 'map(del(.expires,.age))|sort_by(.dst,.dev,.metric)'; }
for family in -4 -6; do
    stage="IPv${family#-}-transport"
    if [[ $family == -4 ]]; then local_ip=192.0.2.10; peer=192.0.2.20; gw=192.0.2.254; prefix=192.0.2.0/24; default=0.0.0.0/0; authority=$local_ip
    else local_ip=2001:db8:74::10; peer=2001:db8:74::20; gw=2001:db8:74::fe; prefix=2001:db8:74::/64; default=::/0; authority="[$local_ip]"; fi
    endpoint="https://$authority:19447"
    [[ -z $(ip "$family" route show default) ]]
    "$r/agent" --state-dir "$r/state" --adapters native --listen "$authority:19447" --tls-key "$r/key" --tls-cert "$SSL_CERT_FILE" >"$r/agent.log" 2>&1 &
    agent_pid=$!
    ready=0
    for ((i=0;i<65;i++)); do
        kill -0 "$agent_pid"
        if [[ $(ns client curl -gs --max-time 1 --cacert "$SSL_CERT_FILE" -o /dev/null -w '%{http_code}' "$endpoint/api/v2/domains") == 401 ]]; then ready=1; break; fi
        sleep .2
    done
    ((ready==1))
    coproc SESSION { ns client php "$r/session.php" "$endpoint" "$SSL_CERT_FILE" "$r/header" "$peer"; }
    probe_pid=$SESSION_PID
    check_session
    fib "$prefix"
    before=$(main_routes)
    for op in add delete; do http_plan_error "$op" "$prefix" 409 management_route; done
    check_session
    [[ $(main_routes) == "$before" ]]
    if [[ $mode == e1000 ]]; then
        stage="IPv${family#-}-physical-default"
        change add
        ip -j -details "$family" route show table main exact "$default" | jq -e --arg d "$server" --arg g "$gw" \
            'length==1 and (.[0] | .dst=="default" and .dev==$d and .gateway==$g and .metric==3137 and .protocol=="boot")' >/dev/null
        check_session; fib "$prefix"
        change delete
        [[ $(main_routes) == "$before" ]]
        check_session; fib "$prefix"
        echo "PASS IPv${family#-} authenticated non-loopback default add/delete, kernel/receipt lookup and same TLS connection"
        # Remove only the private connected route after saving it in the
        # kernel's native serialization. A direct on-link default then keeps
        # the client reachable but cannot authorize a change to that default.
        ip "$family" route save exact "$prefix" >"$r/connected"
        ip "$family" route add default dev "$server" metric 9147
        ip "$family" route del "$prefix" dev "$server"
        check_session; fib default
        default_only=$(main_routes)
        for op in add delete; do http_plan_error "$op" "$default" 502 backend; done
        [[ $(main_routes) == "$default_only" ]]
        ip "$family" route restore <"$r/connected"
        ip "$family" route del default dev "$server" metric 9147
        fib "$prefix"
        echo "PASS IPv${family#-} default-only return path denied with working HTTPS session"
    else
        for op in add delete; do http_plan_error "$op" "$default" 502 backend; done
        echo "PASS IPv${family#-} veth-only return path denied despite its more-specific prefix"
    fi
    check_session
    [[ $(main_routes) == "$before" ]]
    echo "PASS IPv${family#-} covering prefix add/delete rejected with 409 management_route, kernel routes unchanged and same TLS client port $probe_port"
    printf 'exit\n' >&"${SESSION[1]}"
    wait "$probe_pid"
    kill "$agent_pid"; wait "$agent_pid" || true; agent_pid=
done
