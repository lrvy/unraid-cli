#!/bin/bash
# Run only inside the designated disposable Unraid VM as its local administrator.
set -euo pipefail
umask 077
trap 'echo "host exec assertion failed on line $LINENO" >&2' ERR
: "${TEST_BOOT_DISK:?}" "${TEST_BOOT_SERIAL:?}" "${TEST_CLI:?}"
[[ $EUID = 0 && $(lsblk -ndo SERIAL "$TEST_BOOT_DISK" | xargs) = "$TEST_BOOT_SERIAL" ]]
grep -qx 'version="7.4.1"' /etc/unraid-version
[[ $(uname -r) = *-Unraid ]]
agent=/usr/local/sbin/unraid-agent
[[ $("$agent" --version) = v0.1.0 && $("$TEST_CLI" --version) = v0.1.0 ]]
root=$(mktemp -d /tmp/unraid-host-exec.XXXXXXXX)
pid=
cleanup() {
    if [[ -n $pid ]]; then kill "$pid" 2>/dev/null || true; wait "$pid" 2>/dev/null || true; fi
    rm -rf -- "$root"
}
trap cleanup EXIT
private=$root/private
mkdir "$private" "$root/bin"
chmod 0711 "$root"
chmod 0755 "$root/bin"
fixture=$root/bin/fixture
cat >"$fixture" <<'FIXTURE'
#!/bin/sh
set -eu
printf '%s %s\n' "$1" "$$" >>"${0%/*}/events"
[ "$(id -u)" = 65534 ] && [ "$(id -g)" = 65534 ] && [ "$(id -G)" = 65534 ] || exit 90
case "$1" in
    normal) printf 'one argument'; printf 'fixture stderr' >&2 ;;
    nonzero) printf 'nonzero stderr' >&2; exit 7 ;;
    deadline) printf 'fixture started'; exec sleep 120 ;;
    interrupted) exec sleep 4 ;;
    truncation) head -c 98304 /dev/zero | tr '\000' x ;;
    *) exit 9 ;;
esac
FIXTURE
chmod 0755 "$fixture"
events=$root/bin/events
touch "$events"
chown 65534:65534 "$events"
state=$private/state
admin() { "$agent" --state-dir "$state" "$@"; }
admin token init
admin token issue --actions system.exec.host --targets host --out "$private/operator" >/dev/null
admin token issue --actions system.info.get --targets host --out "$private/reader" >/dev/null
admin token issue --actions system.exec.host --targets pool:other --out "$private/other" >/dev/null

export SSL_CERT_FILE=$private/server.crt
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj '/CN=unraid-cli-host-exec' \
    -addext 'subjectAltName=IP:127.0.0.1' -keyout "$private/key.pem" -out "$SSL_CERT_FILE" >/dev/null 2>&1
listen=$(php -r '$s=stream_socket_server("tcp://127.0.0.1:0"); if (!$s) exit(1); echo stream_socket_get_name($s,false);')
endpoint=https://$listen
start_agent() {
    "$agent" --state-dir "$state" --adapters native --listen "$listen" --tls-cert "$SSL_CERT_FILE" \
        --tls-key "$private/key.pem" >>"$private/agent.log" 2>&1 &
    pid=$!
    for ((attempt=0; attempt<60; attempt++)); do
        kill -0 "$pid"
        if [[ $(curl --silent --cacert "$SSL_CERT_FILE" --max-time 2 -o /dev/null -w '%{http_code}' "$endpoint/api/v2/openapi.json") = 401 ]]; then return; fi
        sleep 1
    done
    return 1
}
start_agent
input() { jq -cn --arg f "$fixture" --arg mode "$1" --argjson timeout "${2:-10}" '{target:"host",argv:[$f,$mode],timeout:$timeout}'; }
call() {
    local token=$1 payload=$2
    shift 2
    "$TEST_CLI" --json --server "$endpoint" --token-file "$private/$token" call system.exec.host \
        --input "$payload" --apply "$@"
}
deny() {
    local token=$1 mode=$2 payload status
    payload=$(input "$mode")
    if call "$token" "$payload" >"$private/denied" 2>"$private/cli-error"; then
        echo "CLI unexpectedly accepted denied command" >&2; exit 1
    fi
    printf 'Authorization: Bearer %s\n' "$(cat "$private/$token")" >"$private/header"
    status=$(curl --silent --show-error --cacert "$SSL_CERT_FILE" -w '%{http_code}' -o "$private/response" \
        -H "@$private/header" -H 'Content-Type: application/json' -H "Idempotency-Key: $(cat /proc/sys/kernel/random/uuid)" \
        --data "$(jq -cn --argjson in "$payload" '{input:$in}')" "$endpoint/api/v2/workflows/system.exec/actions/host")
    [[ $status = 403 && ! -s $events ]]
}
# Establish why the same native command becomes available. While read-only,
# approve its exact argument array, then allow writes only in the system domain.
approve() {
    local modes=$1
    (
        flock -x 9
        jq --arg f "$fixture" --argjson modes "$modes" '.exec_allowlist=[$modes[] | [$f,.]] | .policy_version += 1' \
            "$state/state.json" >"$state/approved.new"
        mv "$state/approved.new" "$state/state.json"
    ) 9>"$state/state.lock"
}
approve '["normal"]'
deny operator normal
admin policy set --only-write-domain system >/dev/null
deny reader normal
deny other normal
deny operator nonzero
approve '["normal","nonzero","deadline","truncation"]'
deny operator unapproved
printf '%s\n' 'PASS read-only, wrong action, wrong target and unapproved argv had zero native launches'

for mode in normal nonzero deadline truncation; do
    timeout=10
    [[ $mode != deadline ]] || timeout=2
    payload=$(input "$mode" "$timeout")
    count=$(wc -l <"$events")
    call operator "$payload" >"$private/receipt" 2>"$private/request-id"
    id=$(cat "$private/request-id")
    jq -e --arg id "$id" '.request_id == $id and (.id | length > 0) and .action=="system.exec.host" and
        .targets==["host"] and (.results | length)==1 and .results[0].target=="host" and
        .results[0].status==.status' "$private/receipt" >/dev/null
    case "$mode" in
        normal) expr='.status=="succeeded" and (.results[0].evidence | .exit_code==0 and .stdout=="one argument" and .stderr=="fixture stderr" and .timeout==false and .truncated==false)' ;;
        nonzero) expr='.status=="failed" and (.results[0].evidence | .exit_code==7 and .stdout=="" and .stderr=="nonzero stderr" and .timeout==false and .truncated==false)' ;;
        deadline) expr='.status=="failed" and (.results[0].evidence | (has("exit_code")|not) and .stdout=="fixture started" and .stderr=="" and .timeout==true and (.timeout_reason|length)>0 and .truncated==false)' ;;
        truncation) expr='.status=="succeeded" and (.results[0].evidence | .exit_code==0 and (.stdout|length)==65536 and (.stdout|test("^x+$")) and .stderr=="" and .timeout==false and .truncated==true)' ;;
    esac
    jq -e "$expr" "$private/receipt" >/dev/null
    call operator "$payload" --request-id "$id" >"$private/replay" 2>"$private/replay-id"
    # JSON object member order may change when persisted evidence is decoded.
    # Compare every field, including all receipt IDs, both streams and exit data.
    jq -e -s 'length==2 and .[0]==.[1]' "$private/receipt" "$private/replay" >/dev/null
    cmp "$private/request-id" "$private/replay-id"
    read -r last_mode process < <(tail -1 "$events")
    [[ $last_mode = "$mode" && $(wc -l <"$events") -eq $((count+1)) && ! -d /proc/$process ]]
    printf 'PASS host %s, restricted identity, native process exit and single launch on replay\n' "$mode"
done
echo 'HOST_EXEC_ACCEPTANCE_PASS'

# Send a duplicate while the approved native process is still running. Both
# callers must resolve the same final run and conflicting input must do no work.
payload=$(input deadline 3)
id=$(cat /proc/sys/kernel/random/uuid)
count=$(wc -l <"$events")
call operator "$payload" --request-id "$id" >"$private/first" 2>"$private/first-id" &
first_call=$!
for ((attempt=0; attempt<60; attempt++)); do
    [[ $(wc -l <"$events") -eq $((count+1)) ]] && break
    sleep 0.05
done
read -r last_mode process < <(tail -1 "$events")
[[ $last_mode = deadline && -d /proc/$process && $(wc -l <"$events") -eq $((count+1)) ]]
call operator "$payload" --request-id "$id" >"$private/second" 2>"$private/second-id"
wait "$first_call"
"$TEST_CLI" --json --server "$endpoint" --token-file "$private/operator" run lookup "$id" >"$private/lookup"
jq -e -s --arg id "$id" 'length==3 and .[0].request_id==$id and .[0].id==.[1].id and
    .[1].request_id==$id and (.[1].status=="pending" or .[1].status=="failed") and
    .[0]==.[2] and .[2].status=="failed" and .[2].results[0].evidence.timeout==true' \
    "$private/first" "$private/second" "$private/lookup" >/dev/null
if call operator "$(input normal)" --request-id "$id" >"$private/conflict" 2>"$private/conflict-error"; then
    echo 'conflicting input reused a request ID' >&2; exit 1
fi
grep -q 'HTTP 409' "$private/conflict-error"
[[ $(wc -l <"$events") -eq $((count+1)) && ! -d /proc/$process ]]
echo 'PASS concurrent and conflicting native requests shared one dispatch and final receipt'

# Disconnect after the fixture has proven that execution began. Terminate only
# this script's private agent before it can record the process exit. The fixture
# has its own four-second lifetime even when its supervising agent disappears.
approve '["interrupted"]'
count=$(wc -l <"$events")
id=$(cat /proc/sys/kernel/random/uuid)
payload=$(input interrupted 15)
"$TEST_CLI" --json --server "$endpoint" --token-file "$private/operator" call system.exec.host \
    --apply --request-id "$id" --input "$payload" >"$private/interrupted" 2>"$private/interrupted-id" &
client_pid=$!
for ((attempt=0; attempt<60; attempt++)); do
    [[ $(wc -l <"$events") -eq $((count+1)) ]] && break
    sleep 0.05
done
read -r last_mode process < <(tail -1 "$events")
[[ $last_mode = interrupted && -d /proc/$process && $(wc -l <"$events") -eq $((count+1)) ]]
kill "$client_pid"
wait "$client_pid" 2>/dev/null || true
kill -KILL "$pid"
wait "$pid" 2>/dev/null || true
pid=
start_agent
"$TEST_CLI" --json --server "$endpoint" --token-file "$private/operator" run lookup "$id" >"$private/recovered"
jq -e --arg id "$id" '.request_id==$id and .action=="system.exec.host" and .status=="unknown" and
    .targets==["host"] and (.results|length)==1 and
    (.results[0] | .target=="host" and .status=="unknown" and (has("evidence")|not))' "$private/recovered" >/dev/null
call operator "$payload" --request-id "$id" >"$private/replay" 2>"$private/replay-id"
jq -e -s 'length==2 and .[0]==.[1]' "$private/recovered" "$private/replay" >/dev/null
for ((attempt=0; attempt<120; attempt++)); do
    [[ ! -d /proc/$process ]] && break
    sleep 0.05
done
[[ ! -d /proc/$process && $(wc -l <"$events") -eq $((count+1)) ]]
echo 'PASS lost client and interrupted agent recovered the original unknown receipt with one native launch'
