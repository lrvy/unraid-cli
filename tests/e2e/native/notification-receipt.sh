#!/bin/bash
# Run inside the designated disposable Unraid 7.4.1 guest as root. Put the
# sibling notification-recipient.php beside this file. Supply TEST_BOOT_DISK,
# TEST_BOOT_SERIAL, and TEST_CLI (the delivered Linux CLI). The installed
# agent, native PHP notify and its real transport invocation are exercised.
set -euo pipefail
umask 077
trap 'echo "notification receipt assertion failed on line $LINENO" >&2' ERR

: "${TEST_BOOT_DISK:?}" "${TEST_BOOT_SERIAL:?}" "${TEST_CLI:?}"
[[ $EUID = 0 && -b $TEST_BOOT_DISK ]]
[[ $(lsblk -ndo SERIAL "$TEST_BOOT_DISK" | xargs) = "$TEST_BOOT_SERIAL" ]]
grep -qx 'version="7.4.1"' /etc/unraid-version
[[ $(uname -r) = *-Unraid ]]
self=$(readlink -f "$0")
if [[ $# = 0 ]]; then
    exec unshare --mount --net --propagation private -- /bin/bash "$self" --inside
fi
[[ $# = 1 && $1 = --inside ]]
[[ $(readlink /proc/self/ns/mnt) != "$(readlink /proc/1/ns/mnt)" ]]
[[ $(readlink /proc/self/ns/net) != "$(readlink /proc/1/ns/net)" ]]
[[ $(findmnt -n -o PROPAGATION --target /boot/config/plugins) = private ]]
ip link set lo up
# A fresh namespace may have dormant kernel devices such as tunl0. Require
# exactly one enabled link and check every IPv4 and IPv6 routing table.
ip -o link show up | awk -F': ' '$2 == "lo" {lo++} $2 != "lo" {other++} END {exit !(lo == 1 && !other)}'
for family in -4 -6; do
    ip "$family" -o route show table all | awk '
        $1 != "local" && $1 != "broadcast" {exit 1}
        {
            on_loopback = 0
            for (i = 1; i <= NF; i++) {
                if ($i == "via" || $i == "nexthop" || $i == "encap") exit 1
                if ($i == "dev") {
                    if ($(i+1) != "lo") exit 1
                    on_loopback = 1
                }
            }
            if (!on_loopback) exit 1
        }'
done

agent=/usr/local/sbin/unraid-agent
[[ $("$agent" --version) = v0.1.0 && $("$TEST_CLI" --version) = v0.1.0 ]]
[[ -x /usr/local/emhttp/webGui/scripts/notify && -d /boot/config/plugins ]]
root=$(mktemp -d /tmp/unraid-notification-receipt.XXXXXXXX)
agent_pid=
recipient_pid=
bound=
stop_recipient() {
    if [[ -n $recipient_pid ]]; then
        kill "$recipient_pid" 2>/dev/null || true
        wait "$recipient_pid" 2>/dev/null || true
        recipient_pid=
    fi
}
cleanup() {
    if [[ -n $agent_pid ]]; then
        kill "$agent_pid" 2>/dev/null || true
        wait "$agent_pid" 2>/dev/null || true
    fi
    stop_recipient
    if [[ -n $bound ]]; then umount /boot/config/plugins; fi
    rm -rf -- "$root"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

cp -- "${self%/*}/notification-recipient.php" "$root/router.php"
cp -- "$TEST_CLI" "$root/cli"
cmp -- "$TEST_CLI" "$root/cli"
export A6_INBOX=$root/inbox
mkdir -p "$A6_INBOX"/{pending,denied,confirmed} "$root/records"/{unread,archive}
touch "$A6_INBOX/arrivals" "$root/attempts"
nonce=$(cat /proc/sys/kernel/random/uuid)
printf 'A6 accept %s\n' "$nonce" >"$A6_INBOX/accepted-description"
for role in transport operator; do
    openssl rand -hex 32 >"$A6_INBOX/$role.key"
    printf 'X-Test-Key: %s\n' "$(cat "$A6_INBOX/$role.key")" >"$root/$role.header"
done

plugins=$root/plugins
hook=$plugins/dynamix/notifications/agents/loopback
mkdir -p "${hook%/*}"
printf '[notify]\npath="%s"\nnormal="4"\nwarning="0"\nalert="0"\n' "$root/records" >"$plugins/dynamix/dynamix.cfg"
# The stock 7.4.1 notify script invokes active agents with these environment
# variables. The bridge obtains all notification data from that invocation.
printf 'private_dir=%q\n' "$root" >"$hook"
cat >>"$hook" <<'HOOK'
set -eu
printf '%s\n' "$EVENT" >>"$private_dir/attempts"
rc=0
code=$(curl --noproxy '*' --silent --max-time 3 -o /dev/null -w '%{http_code}' \
    -H "@$private_dir/transport.header" --data-urlencode "event=$EVENT" \
    --data-urlencode "subject=$SUBJECT" --data-urlencode "importance=$IMPORTANCE" \
    --data-urlencode "description=$DESCRIPTION" http://127.0.0.1:18081/deliveries) || rc=$?
printf '%s %s\n' "$rc" "$code" >"$private_dir/transport-status"
HOOK
mount --bind "$plugins" /boot/config/plugins
bound=1
[[ /boot/config/plugins/dynamix/dynamix.cfg -ef "$plugins/dynamix/dynamix.cfg" ]]

recipient=http://127.0.0.1:18081
endpoint=https://127.0.0.1:19443
request() { curl --noproxy '*' --silent --max-time 3 "$@"; }
wait_http() {
    local pid=$1 url=$2 expected=$3
    for ((i=0; i<60; i++)); do
        kill -0 "$pid"
        if [[ $(request -o /dev/null -w '%{http_code}' "$url") = "$expected" ]]; then return; fi
        sleep 1
    done
    return 1
}
start_recipient() {
    # The receiver is an independent CLI test application. Unraid's installed
    # WebUI has its own PHP request hooks, including POST-specific processing.
    # Use PHP core and the test router in this private network namespace.
    php -n -S 127.0.0.1:18081 -t "$root" "$root/router.php" >>"$root/recipient.log" 2>&1 &
    recipient_pid=$!
    wait_http "$recipient_pid" "$recipient/health" 204
    local status category
    status=$(request -X POST -o /dev/null -w '%{http_code}' "$recipient/deliveries")
    category=$(cat "$A6_INBOX/last-category" 2>/dev/null || true)
    if [[ $status != 403 || $category != key-missing ]]; then
        printf 'Receiver POST probe, HTTP %s, correlation router-not-reached\n' "$status" >&2
        return 1
    fi
    status=$(request -X POST -H "@$root/transport.header" -o /dev/null -w '%{http_code}' "$recipient/deliveries")
    category=$(cat "$A6_INBOX/last-category")
    if [[ $status != 400 || $category != event-shape ]]; then
        printf 'Receiver POST probe, HTTP %s, correlation transport-key-not-recognized\n' "$status" >&2
        return 1
    fi
}
state=$root/state
admin() { "$agent" --state-dir "$state" "$@"; }
admin token init >/dev/null
admin token issue --actions system.notifications.send --targets host --out "$root/operator" >/dev/null
admin policy set --only-write-domain system >/dev/null
jq --arg endpoint "$recipient/receipts" '.notification_receipt_url=$endpoint | .policy_version+=1' \
    "$state/state.json" >"$state/new"
mv "$state/new" "$state/state.json"
export SSL_CERT_FILE=$root/server.crt
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj '/CN=unraid-a6-guest' \
    -addext 'subjectAltName=IP:127.0.0.1' -keyout "$root/server.key" -out "$SSL_CERT_FILE" >/dev/null 2>&1
export CURL_CA_BUNDLE=$SSL_CERT_FILE
"$agent" --state-dir "$state" --adapters native --listen 127.0.0.1:19443 \
    --tls-cert "$SSL_CERT_FILE" --tls-key "$root/server.key" >"$root/agent.log" 2>&1 &
agent_pid=$!
wait_http "$agent_pid" "$endpoint/api/v2/openapi.json" 401
cli() { "$root/cli" --json --server "$endpoint" --token-file "$root/operator" "$@"; }
receipt() {
    local file=$1 state=$2 disposition=$3
    jq -e --arg key "$request_id" --arg id "$run" --arg ref "$ref" --arg state "$state" --arg d "$disposition" '
        .request_id==$key and .id==$id and .action=="system.notifications.send" and
        .targets==["host"] and .status==$state and (.results|length)==1 and
        (.results[0] | .target=="host" and .status==$state and .evidence.ref==$ref and .evidence.delivery==$d)
    ' "$file" >/dev/null
}
send() {
    message="A6 $1 $nonce"
    payload=$(jq -cn --arg message "$message" '{message:$message}')
    cli call system.notifications.send --input "$payload" --apply >"$root/run" 2>"$root/request"
    request_id=$(cat "$root/request")
    run=$(jq -er '.id' "$root/run")
    ref=$(jq -er '.results[0].evidence.ref' "$root/run")
    [[ $ref =~ ^unraid-agent-[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$ ]]
    receipt "$root/run" pending pending
    [[ $(grep -Fxc "$ref" "$root/attempts") = 1 ]]
    php -r '
        $matches=0;
        foreach (glob($argv[1]."/*") as $file) {
            $row=parse_ini_file($file,false,INI_SCANNER_RAW);
            if (($row["event"]??null)===$argv[2] && ($row["description"]??null)===$argv[3] &&
                ($row["subject"]??null)==="Agent notification") ++$matches;
        }
        exit($matches===1 ? 0 : 1);
    ' "$root/records/archive" "$ref" "$message"
}

# No listener exists yet. Native notify still archives the message and returns
# acceptance. Starting the recipient later must not create an inbox entry.
send offline
start_recipient
[[ $(request -o /dev/null -w '%{http_code}' "$recipient/receipts/$ref") = 404 ]]
cli run lookup "$request_id" >"$root/lookup"
receipt "$root/lookup" pending pending
[[ ! -s $A6_INBOX/arrivals ]]
echo 'PASS native notification accepted and archived while recipient was unreachable; receipt stayed pending'

for intent in reject accept; do
    printf 'no-receiver-post' >"$A6_INBOX/last-category"
    printf '%s\n' '0 000' >"$root/transport-status"
    send "$intent"
    if [[ $(grep -Fxc "$ref" "$A6_INBOX/arrivals") != 1 ]]; then
        read -r rc status <"$root/transport-status"
        category=$(cat "$A6_INBOX/last-category")
        [[ $rc =~ ^[0-9]{1,3}$ && $status =~ ^[0-9]{3}$ ]] || { rc=0; status=000; }
        case "$category" in
            no-receiver-post|key-missing|key-mismatch|event-shape|subject|importance|description|correlated) ;;
            *) category=unknown ;;
        esac
        printf 'Missing native arrival, curl exit %s, HTTP %s, correlation %s\n' "$rc" "$status" "$category" >&2
        exit 1
    fi
    jq -e --arg ref "$ref" --arg m "$message" '.ref==$ref and .description==$m' "$A6_INBOX/pending/$ref" >/dev/null
    cli run lookup "$request_id" >"$root/lookup"
    receipt "$root/lookup" pending pending
    touch "$A6_INBOX/conflicting-status"
    cli run lookup "$request_id" >"$root/ambiguous"
    receipt "$root/ambiguous" pending pending
    rm "$A6_INBOX/conflicting-status"
    echo 'PASS conflicting recipient statuses left the correlated run pending'
    [[ $(request -X POST -H "@$root/operator.header" -o /dev/null -w '%{http_code}' "$recipient/process-next") = 204 ]]
    status=failed
    disposition=denied
    if [[ $intent = accept ]]; then status=succeeded; disposition=confirmed; fi
    [[ ! -e $A6_INBOX/pending/$ref && -f $A6_INBOX/$disposition/$ref ]]
    cli run lookup "$request_id" >"$root/lookup"
    receipt "$root/lookup" "$status" "$disposition"
    cli call system.notifications.send --request-id "$request_id" --input "$payload" --apply >"$root/replay" 2>"$root/replay-request"
    jq -es 'length==2 and .[0]==.[1]' "$root/lookup" "$root/replay" >/dev/null
    [[ $(grep -Fxc "$ref" "$root/attempts") = 1 && $(grep -Fxc "$ref" "$A6_INBOX/arrivals") = 1 ]]
    printf 'PASS loopback recipient %s observed native event; lookup and replay retained that decision\n' "$disposition"
done
echo 'NOTIFICATION_RECEIPT_ACCEPTANCE_PASS'
