#!/bin/bash
# Run on the designated installed guest. The output directory receives only
# the public contracts visible to the test credential under each policy.
set -euo pipefail
umask 077
: "${TEST_BOOT_DISK:?}" "${TEST_BOOT_SERIAL:?}" "${TEST_CLI:?}" "${TEST_OPENAPI_OUT:?}"
agent=${TEST_AGENT:-/usr/local/sbin/unraid-agent}
[[ -b $TEST_BOOT_DISK && $(lsblk -ndo SERIAL "$TEST_BOOT_DISK" | xargs) = "$TEST_BOOT_SERIAL" ]]
grep -qx 'version="7.4.1"' /etc/unraid-version
[[ -d $TEST_OPENAPI_OUT && -z $(ls -A "$TEST_OPENAPI_OUT") ]]
root=$(mktemp -d)
pid=
cleanup() {
    if [[ -n $pid ]]; then kill "$pid" 2>/dev/null || true; wait "$pid" 2>/dev/null || true; fi
    rm -rf -- "$root"
}
trap cleanup EXIT
url=https://127.0.0.1:19450
[[ -z $(ss -ltnH 'sport = :19450') ]]
export SSL_CERT_FILE=$root/server.pem
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj '/CN=unraid-cli-test' \
    -addext 'subjectAltName=IP:127.0.0.1' -keyout "$root/key.pem" -out "$SSL_CERT_FILE" >/dev/null 2>&1
admin() { "$agent" --state-dir "$root/state" "$@"; }
admin token init >/dev/null
grants=system.time.get,system.time.set,system.notifications.send,storage.mover.settings.update
record=$(admin token issue --out "$root/operator" --actions "$grants" --targets host)
printf 'Authorization: Bearer %s\n' "$(cat "$root/operator")" >"$root/header"
admin policy set --global read_only --domain system=read_write >/dev/null
"$agent" --state-dir "$root/state" --adapters native --listen 127.0.0.1:19450 \
    --tls-cert "$SSL_CERT_FILE" --tls-key "$root/key.pem" >"$root/service.log" 2>&1 &
pid=$!
fetch() { curl --noproxy '*' --silent --show-error --cacert "$SSL_CERT_FILE" --max-time 5 "$@"; }
for ((i=0; i<50; i++)); do
    kill -0 "$pid"
    if [[ $(fetch -o /dev/null -w '%{http_code}' "$url/api/v2/openapi.json" 2>/dev/null) = 401 ]]; then break; fi
    sleep 0.1
done
[[ $(ss -lntpH 'sport = :19450') == *"pid=$pid,"* ]]
"$agent" --openapi >"$TEST_OPENAPI_OUT/offline.json"
contract() {
    local file=$1 expected=$2
    fetch --fail -H "@$root/header" "$url/api/v2/openapi.json" >"$file"
    jq -e --arg expected "$expected" '.openapi == "3.0.3" and
        ([.paths[].post."x-action".id // empty] | sort) == ($expected | split(",") | sort)' "$file" >/dev/null
}
deny() {
    local path=$1 body=$2
    [[ $(fetch -H "@$root/header" -H 'Content-Type: application/json' --data "$body" \
        -o "$root/error" -w '%{http_code}' "$url/api/v2/workflows/$path/plans") = 403 ]]
    jq -e '.code=="forbidden"' "$root/error" >/dev/null
}
contract "$TEST_OPENAPI_OUT/read.json" system.time.get
deny system.notifications '{"action":"send","input":{"message":"fixture"}}'
admin policy set --only-write-domain system >/dev/null
contract "$TEST_OPENAPI_OUT/write.json" system.time.get,system.time.set,system.notifications.send
deny storage.mover.settings '{"action":"update","input":{"logging":"no"}}'
"$TEST_CLI" --server "$url" --token-file "$root/operator" --json call system.time --action get --input '{}' |
    jq -e '.time | strings | length>0' >/dev/null
admin token revoke "$record" >/dev/null
[[ $(fetch -H "@$root/header" -o /dev/null -w '%{http_code}' "$url/api/v2/openapi.json") = 401 ]]
echo 'PASS HTTPS discovery, global and domain filtering, denied preflights, CLI read and revocation'
