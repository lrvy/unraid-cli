#!/bin/bash
# Run on the isolated, installed 7.4.1 test guest. Supply the expected
# disposable boot disk serial, the test service state directory and TLS CA.
#
# Version assertions compare against the candidate version rather than a
# fixed literal. EXPECTED_VERSION (for example v2026.12.17.0006) is used when
# set. Otherwise AGENT, when supplied, is queried with --version. With neither,
# the script accepts any vMAJOR.MINOR.PATCH or date version vYYYY.MM.DD.NNNN.
# The same version must be reported by every checked binary and by the
# system.info read.
set -euo pipefail
trap 'echo "guest assertion failed on line $LINENO" >&2' ERR
umask 077
: "${TEST_BOOT_DISK:?}" "${TEST_BOOT_SERIAL:?}" "${TEST_STATE_DIR:?}" "${SSL_CERT_FILE:?}" "${TEST_CLI:?}"
test "$(lsblk -ndo SERIAL "$TEST_BOOT_DISK" | xargs)" = "$TEST_BOOT_SERIAL"
grep -qx 'version="7.4.1"' /etc/unraid-version
test -f "$TEST_STATE_DIR/state.json"
test -s "$SSL_CERT_FILE"
/etc/rc.d/rc.unraid-cli status >/dev/null
root=$(mktemp -d)
record=
admin() { /usr/local/sbin/unraid-agent --state-dir "$TEST_STATE_DIR" "$@"; }
cleanup() {
    if [[ -n $record ]]; then admin token revoke "$record" >/dev/null; fi
    rm -rf -- "$root"
}
trap cleanup EXIT
endpoint=${TEST_ENDPOINT:-https://127.0.0.1:9443}
cli() { "$TEST_CLI" --server "$endpoint" --token-file "$root/reader" "$@"; }
status() {
    local file=$1 path=$2
    if [[ -n $file ]]; then
        # curl reads the header from a private file. It never appears in argv.
        printf 'Authorization: Bearer %s\n' "$(cat "$file")" >"$root/header"
        curl --silent --show-error --cacert "$SSL_CERT_FILE" --output "$root/http" --write-out '%{http_code}' -H "@$root/header" "$endpoint/api/v2/$path"
    else
        curl --silent --show-error --cacert "$SSL_CERT_FILE" --output "$root/http" --write-out '%{http_code}' "$endpoint/api/v2/$path"
    fi
}
agent=${AGENT:-/usr/local/sbin/unraid-agent}
version=${EXPECTED_VERSION:-}
[[ -n $version ]] || version=$("$agent" --version)
version_pattern='^v([0-9]+\.[0-9]+\.[0-9]+|[0-9]{4}\.[0-9]{2}\.[0-9]{2}\.[0-9]{4})$'
[[ $version =~ $version_pattern ]]
for binary in "$TEST_CLI" "$agent"; do [[ $("$binary" --version) = "$version" ]]; done
printf 'invalid-test-input' >"$root/invalid"
[[ $(status '' openapi.json) = 401 && $(status "$root/invalid" openapi.json) = 401 ]]
grants=system.info.get,storage.array.status.get,system.time.get,network.interfaces.get,network.routes.get,software.plugins.get,hardware.usb.get
record=$(admin token issue --out "$root/reader" --label guest-acceptance --actions "$grants")
[[ $(stat -c %a "$root/reader") = 600 ]]
# The untrusted-TLS assertion only applies to an https endpoint; a guest whose
# agent runs plain http has no certificate to be untrusted against.
if [[ $endpoint == https://* ]]; then
    if env -u SSL_CERT_FILE "$TEST_CLI" --server "$endpoint" --token-file "$root/reader" info >"$root/untrusted" 2>&1; then exit 1; fi
fi
[[ $(status "$root/reader" openapi.json) = 200 ]]
jq -e '[.paths[].post."x-action"? | select(. != null) | .id] as $seen | .openapi == "3.0.3" and ($seen | sort) == ($g | split(",") | sort)' --arg g "$grants" "$root/http" >/dev/null
cli info | jq -e 'type == "object"' >/dev/null
cli workflows | jq -e . >/dev/null
cli call system.info --action get --input '{}' >"$root/info"
jq -e --arg host "$(hostname)" --arg version "$version" '.hostname == $host and .version == $version' "$root/info" >/dev/null
cli call storage.array.status.get >"$root/status"
md=$(sed -n 's/^mdState="\(.*\)"$/\1/p' /var/local/emhttp/var.ini)
[[ -n $md ]]
# storage.array.status.get returns a flat object (state/state_enum/fs_state/...);
# the emhttp mdState value lands in `.state`.
jq -e --arg md "$md" '.state == $md' "$root/status" >/dev/null
cli call system.time.get | jq -e '.time | strings | length > 15' >/dev/null
cli call network.interfaces.get | jq -e 'any(.items[]; .ifname == "lo")' >/dev/null
cli call network.routes.get | jq -e '.items | type == "array"' >/dev/null
cli call software.plugins.get | jq -e 'any(.items[]; . == "unraid-cli" or . == "unraid-cli.plg")' >/dev/null
cli call hardware.usb.get | jq -e '.available | type == "boolean"' >/dev/null
printf 'scoped guest artifact\n' >"$root/source"
cli artifact put --file "$root/source" --action system.info.get --target host >"$root/artifact"
id=$(jq -er '.id' "$root/artifact")
cli artifact get "$id" --out "$root/copy"
cmp "$root/source" "$root/copy"
admin token revoke "$record"
record=
[[ $(status "$root/reader" openapi.json) = 401 && $(status "$root/reader" "artifacts/$id") = 401 ]]
echo "PASS package versions, pinned TLS, scoped discovery, seven native reads, artifact bytes and revocation"
