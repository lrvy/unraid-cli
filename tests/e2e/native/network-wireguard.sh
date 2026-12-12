#!/bin/bash
# Run as root in the designated disposable Unraid guest. Supply TEST_BOOT_DISK
# and TEST_BOOT_SERIAL as in the other native E2E tests. TEST_AGENT and
# TEST_CLI can point to candidate binaries. Output contains public receipts.
set +x
set -Eeuo pipefail
umask 077
stage=guest-identity
trap 'printf "WireGuard E2E failed during %s on line %s\n" "$stage" "$LINENO" >&2' ERR

: "${TEST_BOOT_DISK:?}" "${TEST_BOOT_SERIAL:?}"
[[ $EUID = 0 && -b $TEST_BOOT_DISK ]]
[[ $(lsblk -ndo SERIAL "$TEST_BOOT_DISK" | xargs) = "$TEST_BOOT_SERIAL" ]]
grep -qx 'version="7.4.1"' /etc/unraid-version
[[ $(uname -r) = *-Unraid ]]
self=$(readlink -f "$0")
if (($# == 0)); then
    # Keep the empty host-visible directory outside the child. Its contents
    # exist only on a new private tmpfs and vanish even on a failed assertion.
    scratch=$(mktemp -d /tmp/unraid-wireguard.XXXXXXXX)
    trap 'rmdir -- "$scratch"' EXIT
    unshare --mount --net --propagation private -- /bin/bash "$self" --inside "$scratch"
    exit 0
fi
[[ $# = 2 && $1 = --inside && $2 =~ ^/tmp/unraid-wireguard\.[a-zA-Z0-9]{8}$ ]]
[[ -d $2 && ! -L $2 && -O $2 && -z $(ls -A -- "$2") ]]
[[ $(readlink /proc/self/ns/net) != "$(readlink /proc/1/ns/net)" ]]
[[ $(readlink /proc/self/ns/mnt) != "$(readlink /proc/1/ns/mnt)" ]]
for path in /boot /etc /run /sys; do
    [[ $(findmnt -n -o PROPAGATION --target "$path") = private ]]
done

stage=private-mounts
root=$2
pid=
mounts=()
cleanup() {
    local result=$? i path
    trap - EXIT ERR
    set +e
    if [[ -n $pid ]]; then
        kill "$pid" 2>/dev/null
        wait "$pid" 2>/dev/null
    fi
    for ((i=${#mounts[@]}-1; i>=0; i--)); do
        path=${mounts[i]}
        if ! umount "$path" 2>/dev/null; then
            # The test owns this exact private mount. Detach any busy
            # subtree and let kernel teardown free it as the namespace exits.
            if ! umount -l "$path" 2>/dev/null; then
                printf 'WireGuard E2E could not detach private mount number %d\n' "$i" >&2
                result=1
            fi
        fi
    done
    exit "$result"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
private_mount() {
    local target=${!#}
    mount "$@"
    mounts+=("$target")
}
private_mount -t tmpfs -o mode=0700,nosuid,nodev tmpfs "$root"

agent=${TEST_AGENT:-/usr/local/sbin/unraid-agent}
cli_bin=${TEST_CLI:-$(command -v unraid-cli)}
cp -- "$agent" "$root/agent"
cp -- "$cli_bin" "$root/cli"
cmp -- "$agent" "$root/agent"
cmp -- "$cli_bin" "$root/cli"
[[ -x $root/agent && -x $root/cli ]]
mkdir -p "$root"/{boot/config/wireguard,tunnels,run}
private_mount --bind "$root/boot" /boot
private_mount --bind "$root/tunnels" /boot/config/wireguard
[[ /boot/config/wireguard -ef $root/tunnels ]]
private_mount --bind "$root/run" /run
if [[ ! /var/run -ef /run ]]; then private_mount --bind "$root/run" /var/run; fi
[[ /var/run -ef "$root/run" && ! -S /var/run/docker.sock ]]
if [[ ! -L /etc/wireguard ]]; then
    # rc.wireguard normally creates this symlink at startup. Reproduce only
    # that path in a private overlay when testing a guest without configured WG.
    [[ ! -e /etc/wireguard ]]
    mkdir "$root/etc-upper" "$root/etc-work"
    private_mount -t overlay overlay -o "lowerdir=/etc,upperdir=$root/etc-upper,workdir=$root/etc-work" /etc
    ln -s /boot/config/wireguard /etc/wireguard
fi
[[ $(readlink -f /etc/wireguard) = /boot/config/wireguard ]]
private_mount -t sysfs -o ro,nosuid,nodev,noexec sysfs /sys
ip link set lo up
ip -o link show up | awk -F': ' '$2=="lo" {n++} $2!="lo" {bad=1} END {exit !(n==1 && !bad)}'
[[ -z $(ip -4 route show default) && -z $(ip -6 route show default) ]]
unset HTTP_PROXY HTTPS_PROXY ALL_PROXY http_proxy https_proxy all_proxy
export NO_PROXY=127.0.0.1 no_proxy=127.0.0.1
port=19447
endpoint=https://127.0.0.1:$port
tunnel=wg37
target=tunnel:$tunnel
cfg=/boot/config/wireguard/$tunnel.conf
meta=/boot/config/wireguard/$tunnel.cfg
wg=/usr/bin/wg
[[ -x $wg && -z $("$wg" show interfaces) ]]

stage=private-agent
admin() { "$root/agent" --state-dir "$root/state" "$@"; }
cli() { "$root/cli" --json --server "$endpoint" --token-file "$root/operator" "$@"; }
actions=network.wireguard.tunnel.import,network.wireguard.tunnel.create,network.wireguard.tunnel.update,network.wireguard.tunnel.delete,network.wireguard.peer.add,network.wireguard.peer.delete
admin token init >/dev/null
admin policy set --only-write-domain network >/dev/null
admin token issue --actions "$actions" --targets "$target" --out "$root/operator" >/dev/null
export SSL_CERT_FILE=$root/server.crt
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj '/CN=unraid-cli-wireguard-e2e' \
    -addext 'subjectAltName=IP:127.0.0.1' -keyout "$root/server.key" -out "$SSL_CERT_FILE" >/dev/null 2>&1
"$root/agent" --state-dir "$root/state" --adapters native --listen "127.0.0.1:$port" \
    --tls-cert "$SSL_CERT_FILE" --tls-key "$root/server.key" >"$root/agent.log" 2>&1 &
pid=$!
ready=false
for ((i=0; i<60; i++)); do
    kill -0 "$pid"
    if [[ $(curl --silent --max-time 2 --cacert "$SSL_CERT_FILE" -o /dev/null -w '%{http_code}' "$endpoint/api/v2/openapi.json") = 401 ]]; then
        ready=true; break
    fi
    sleep 1
done
[[ $ready = true ]]

# The raw import and generated private keys never enter argv, receipts or logs.
stage=import
for key in server client added; do
    "$wg" genkey >"$root/$key.private"
    "$wg" pubkey <"$root/$key.private" >"$root/$key.public"
done
server_pub=$(<"$root/server.public")
client_pub=$(<"$root/client.public")
added_pub=$(<"$root/added.public")
{
    printf '[Interface]\nAddress=10.77.37.1/24\nListenPort=53101\nPrivateKey='
    cat "$root/server.private"
    printf '\n[Peer]\nPublicKey=%s\nAllowedIPs=10.77.37.2/32\n' "$client_pub"
} >"$root/import.conf"
cli credential put --target "$target" --action network.wireguard.tunnel.import --file "$root/import.conf" \
    >"$root/credential" 2>"$root/cli.log"
jq -e --arg name "$tunnel" '{target:$name,credential_ref:(.ref|select(type=="string" and length>0))}' \
    "$root/credential" >"$root/input"

receipt=$root/receipt
call() {
    local action=network.wireguard.$1 state=$2 count=$3
    stage=$action
    if ! cli call "$action" --input-file "$root/input" --apply >"$receipt" 2>"$root/cli.log"; then
        printf 'CLI call failed for %s\n' "$action" >&2
        return 1
    fi
    if ! jq -e --arg a "$action" --arg t "$target" --arg state "$state" --arg count "$count" '
        .action==$a and .targets==[$t] and .status=="succeeded" and
        (.results|length)==1 and .results[0].status=="succeeded" and .results[0].target==$t and
        (.results[0].evidence.values | .interface_state==$state and
         (.config_generation|type=="string" and length>0) and (.peer_count // "")==$count)
    ' "$receipt" >/dev/null; then
        printf 'Unexpected receipt for %s, expected %s with %s peers; status ' "$action" "$state" "${count:-zero}" >&2
        jq -r '.status | select(IN("failed","unknown","denied","succeeded","pending"))' "$receipt" >&2
        return 1
    fi
    jq -c '{action,id,status,interface_state:.results[0].evidence.values.interface_state,peer_count:.results[0].evidence.values.peer_count,latest_handshake_unix:.results[0].evidence.values.latest_handshake_unix}' "$receipt"
}
call tunnel.import inactive 1
[[ -f $cfg && -f $meta && ! -e /sys/class/net/$tunnel ]]
grep -Fqx 'Network:0="10.77.37.0/24"' "$meta"
grep -Fqx "PublicKey=$client_pub" "$cfg"
jq -e --arg public "$server_pub" '.results[0].evidence.values.local_public_key==$public' "$receipt" >/dev/null
rm -f -- "$root/import.conf" "$root/credential"

# The catalog has no tunnel activation action. Stage a real kernel interface
# from the saved wg-quick config and a second loopback-only WireGuard endpoint.
stage=kernel-handshake
ip link add "$tunnel" type wireguard
wg-quick strip "$cfg" >"$root/stripped"
"$wg" setconf "$tunnel" "$root/stripped"
rm -f -- "$root/stripped"
ip -4 addr add 10.77.37.1/32 dev "$tunnel"
ip link set "$tunnel" up
ip -4 route add 10.77.37.2/32 dev "$tunnel" proto boot scope link
# Exercise wg-quick's incremental host-route add and delete. Even the fallback
# route terminates in this namespace, with only lo and WireGuard devices.
ip -4 route add default dev lo
ip link add testwgclient type wireguard
"$wg" set testwgclient private-key "$root/client.private" peer "$server_pub" \
    allowed-ips 10.77.37.1/32 endpoint 127.0.0.1:53101 persistent-keepalive 1
ip link set testwgclient up
handshake=false
for ((i=0; i<20; i++)); do
    if "$wg" show "$tunnel" latest-handshakes | awk -v p="$client_pub" '$1==p && $2>0 {ok=1} END {exit !ok}'; then
        handshake=true; break
    fi
    sleep 1
done
[[ $handshake = true ]]

peer_input() {
    jq -cn --arg t "$tunnel" --arg k "$added_pub" '{target:$t,public_key:$k,allowed_ip:"10.77.37.3/32"}' >"$root/input"
}
peer_input
call peer.add active 2
"$wg" show "$tunnel" allowed-ips | awk -v p="$added_pub" '$1==p && $2=="10.77.37.3/32" {ok=1} END {exit !ok}'
ip -j -4 route get fibmatch 10.77.37.3 | jq -e --arg t "$tunnel" '. | length==1 and .[0].dev==$t and (.[0].dst=="10.77.37.3" or .[0].dst=="10.77.37.3/32")' >/dev/null
jq -e '(.results[0].evidence.values.latest_handshake_unix|tonumber)>0' "$receipt" >/dev/null
jq -cn --arg t "$tunnel" '{target:$t,listen_port:53103}' >"$root/input"
call tunnel.update active 2
[[ $("$wg" show "$tunnel" listen-port) = 53103 ]]
grep -Fqx 'ListenPort=53103' "$cfg"
peer_input
call peer.delete active 1
stage=check-live-peers-after-delete
[[ $("$wg" show "$tunnel" peers) = "$client_pub" ]]
stage=check-peer-host-route-removed
[[ -z $(ip -4 route show table main exact 10.77.37.3/32) ]]

# The confirmed delete removes the remaining imported peer's owned files only.
stage=kernel-down
ip link del testwgclient
ip link del "$tunnel"
ip -4 route del default dev lo
jq -cn --arg t "$tunnel" '{target:$t,confirm:true}' >"$root/input"
call tunnel.delete absent ""
[[ ! -e $cfg && ! -e $meta && ! -e /sys/class/net/$tunnel ]]
jq -cn --arg t "$tunnel" '{target:$t,address:"10.77.37.1/24",listen_port:53101}' >"$root/input"
call tunnel.create inactive 0
[[ -f $cfg && -f $meta ]]
jq -cn --arg t "$tunnel" '{target:$t,confirm:true}' >"$root/input"
call tunnel.delete absent ""
[[ ! -e $cfg && ! -e $meta && -z $("$wg" show interfaces) ]]
