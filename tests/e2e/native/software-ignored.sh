#!/bin/bash
# Run inside the dedicated Unraid 7.4.1 development VM. Supply TEST_AGENT,
# TEST_CLI and the TEST_{BOOT,DATA}_{DISK,SERIAL} pairs used by native tests.
set +x
set -Eeuo pipefail
umask 077
stage=identity
trap 'echo "FAIL ignored OS releases at $stage (line $LINENO)" >&2' ERR

if [[ $# == 0 ]]; then
    : "${TEST_AGENT:?}" "${TEST_CLI:?}" "${TEST_BOOT_DISK:?}" "${TEST_BOOT_SERIAL:?}" "${TEST_DATA_DISK:?}" "${TEST_DATA_SERIAL:?}"
    [[ $EUID == 0 && -b $TEST_BOOT_DISK && -b $TEST_DATA_DISK && ! $TEST_BOOT_DISK -ef $TEST_DATA_DISK ]]
    [[ $(lsblk -ndo SERIAL "$TEST_BOOT_DISK" | xargs) == "$TEST_BOOT_SERIAL" ]]
    [[ $(lsblk -ndo SERIAL "$TEST_DATA_DISK" | xargs) == "$TEST_DATA_SERIAL" ]]
    grep -qx 'version="7.4.1"' /etc/unraid-version
    [[ $(uname -r) == *-Unraid && -x $TEST_AGENT && -x $TEST_CLI ]]
    root=$(mktemp -d /var/tmp/unraid-ignored-e2e.XXXXXXXX)
    trap 'rmdir -- "$root"' EXIT
    exec 7</proc/self/ns/net 8</proc/self/ns/mnt
    unshare --mount --net --pid --fork --mount-proc --kill-child=KILL --propagation private \
        /bin/bash "$(realpath "$0")" --mount "$root"
    echo SOFTWARE_IGNORED_ACCEPTANCE_PASS
    exit
fi

[[ $$ == 1 ]]
if [[ $# == 2 && $1 == --mount && $2 == /var/tmp/unraid-ignored-e2e.* ]]; then
    [[ $(readlink /proc/self/ns/net) != "$(readlink /proc/self/fd/7)" && $(readlink /proc/self/ns/mnt) != "$(readlink /proc/self/fd/8)" ]]
    exec 7<&- 8<&-
    root=$2
    ip link set lo up
    ip -j link | jq -e '[.[] | select(.flags | index("UP")) | .ifname] == ["lo"]' >/dev/null
    [[ -z $(ip route show default) && -z $(ip -6 route show default) ]]
    mount -t tmpfs -o mode=0700,nosuid,nodev tmpfs "$root"
    mkdir "$root"/{system,upper,work,usr-upper,usr-work}
    mount -t overlay overlay -o "lowerdir=/,upperdir=$root/upper,workdir=$root/work" "$root/system"
    mount -t overlay overlay -o "lowerdir=/usr,upperdir=$root/usr-upper,workdir=$root/usr-work" "$root/system/usr"
    for path in boot tmp dev run var/log; do mount -t tmpfs -o mode=0755,nosuid tmpfs "$root/system/$path"; done
    mount -t proc -o nosuid,nodev,noexec proc "$root/system/proc"
    for name in null zero random urandom; do
        touch "$root/system/dev/$name"
        mount --bind "/dev/$name" "$root/system/dev/$name"
    done
    mkdir "$root/system/fixture"
    install -m 0700 "$TEST_AGENT" "$root/system/fixture/agent"
    install -m 0700 "$TEST_CLI" "$root/system/fixture/cli"
    install -m 0700 "$0" "$root/system/fixture/check"
    exec chroot "$root/system" /bin/bash /fixture/check --run
fi
[[ $# == 1 && $1 == --run ]]
[[ $(stat -fc %T /) == overlayfs && $(stat -fc %T /usr) == overlayfs && $(stat -fc %T /boot) == tmpfs ]]
[[ $(stat -fc %T /tmp) == tmpfs && $(stat -fc %T /var/log) == tmpfs && -z $(find /dev -type b -print -quit) ]]

stage=stock-helper
helper=/usr/local/emhttp/plugins/dynamix.plugin.manager/include/UnraidCheck.php
[[ $(sha256sum "$helper" | cut -d' ' -f1) == 5b9bc5667e34be46c17e869117741184a3995a5571a2e1418e64a201f75be6c6 ]]
# Supply only the three local stock POST actions; invoke the getter without
# a request action. result.json is independent state and must keep its bytes.
cat >/fixture/stock.php <<'PHP'
<?php
$_SERVER['DOCUMENT_ROOT'] = '/usr/local/emhttp';
$_SERVER['REQUEST_METHOD'] = '';
$_GET = $_POST = [];
$op = $argv[1];
switch ($op) {
    case 'get': break;
    case 'add':
    case 'remove':
        if (count($argv) !== 3) exit(2);
        $_SERVER['REQUEST_METHOD'] = 'POST';
        $_POST = ['action' => $op === 'add' ? 'ignoreVersion' : 'removeIgnoredVersion', 'version' => $argv[2]];
        break;
    case 'clear':
        $_SERVER['REQUEST_METHOD'] = 'POST';
        $_POST = ['action' => 'removeAllIgnored'];
        break;
    default: exit(2);
}
require '/usr/local/emhttp/plugins/dynamix.plugin.manager/include/UnraidCheck.php';
if ($op === 'get') {
    echo json_encode((new UnraidOsCheck())->getIgnoredReleases(), JSON_THROW_ON_ERROR);
} elseif (http_response_code() !== 200) {
    exit(1);
}
PHP
stock() { /usr/bin/php -d short_open_tag=1 /fixture/stock.php "$@"; }
# The fixture uses a plain array of release strings. Mask just that value
# before comparing every other file byte, including whitespace and key order.
mask_releases() {
    /usr/bin/php -r '
        $raw=file_get_contents($argv[1]);
        $pattern="~(\"updateOsIgnoredReleases\"\\s*:\\s*)\\[[^\\]]*\\]~";
        $masked=preg_replace_callback($pattern, static fn($m) => $m[1]."[]", $raw, -1, $count);
        if ($count !== 1) exit(1);
        echo $masked;' -- "$ignored"
}
cache=/tmp/unraidcheck
ignored=$cache/ignored.json
[[ ! -e $cache ]]
stock get | jq -e '.==[]' >/dev/null
mkdir -m 0700 "$cache"
printf '{\n  "fixture": ["cached result",7.4],\n  "isNewer": false\n}\n' >/fixture/result.original
cp /fixture/result.original "$cache/result.json"
a=7.4.2
b=7.4.3
c=7.5.0-rc.1
# Seed one version through the real helper and add two unrelated JSON keys
# to this private test file. Independent consumers may keep data alongside
# updateOsIgnoredReleases.
stock add "$b" | jq -e --arg b "$b" '.updateOsIgnoredReleases==[$b]' >/dev/null
printf ' preserve / tabs\tand\nline endings \n' >/fixture/opaque
jq --rawfile value /fixture/opaque '. + {fixtureLabel:"neighbor",fixtureData:{opaque:$value,flags:[true,false,2]}}' "$ignored" >"$cache/seed"
mv "$cache/seed" "$ignored"
jq -Sc 'del(.updateOsIgnoredReleases)' "$ignored" >/fixture/neighbor.json
neighbors() {
    jq -Sc 'del(.updateOsIgnoredReleases)' "$ignored" | cmp - /fixture/neighbor.json
    jq -j '.fixtureData.opaque' "$ignored" | cmp - /fixture/opaque
    cmp "$cache/result.json" /fixture/result.original
}

stage=agent
endpoint=https://127.0.0.1:19449
unset ALL_PROXY HTTPS_PROXY HTTP_PROXY all_proxy https_proxy http_proxy
export SSL_CERT_FILE=/fixture/server.crt NO_PROXY=127.0.0.1 no_proxy=127.0.0.1
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj '/CN=ignored-release-fixture' -addext 'subjectAltName=IP:127.0.0.1' \
    -keyout /fixture/tls.key -out "$SSL_CERT_FILE" >/dev/null 2>&1
prefix=software.os_update.ignored
actions=$prefix.list,$prefix.add,$prefix.remove,$prefix.clear
admin() { /fixture/agent --state-dir /fixture/state "$@"; }
admin token init >/dev/null
admin policy set --only-write-domain software >/dev/null
admin token issue --actions "$actions" --targets "release:$a" --out /fixture/narrow >/dev/null
admin token issue --actions "$actions" --targets "release:$a,release:$b" --out /fixture/operator >/dev/null
admin token issue --actions "$prefix.list" --out /fixture/reader >/dev/null
pid=
stop_agent() {
    if [[ -n $pid ]]; then kill "$pid" 2>/dev/null || :; wait "$pid" 2>/dev/null || :; pid=; fi
}
trap stop_agent EXIT
start_agent() {
    stop_agent
    /fixture/agent --state-dir /fixture/state --adapters native --listen 127.0.0.1:19449 \
        --tls-cert "$SSL_CERT_FILE" --tls-key /fixture/tls.key >/fixture/agent.log 2>&1 &
    pid=$!
    for ((i=0;i<80;i++)); do
        kill -0 "$pid"
        if [[ $(curl -s --max-time 2 --cacert "$SSL_CERT_FILE" -o /dev/null -w '%{http_code}' "$endpoint/api/v2/openapi.json") == 401 ]]; then return; fi
        sleep .1
    done
    return 1
}
cli() { local token=$1; shift; /fixture/cli --server "$endpoint" --json --token-file "/fixture/$token" "$@"; }
target() { jq -cn --arg ver "$1" '{target:$ver}'; }
list_is() {
    local want=$1
    stock get | jq -e --argjson want "$want" '.==$want' >/dev/null
    cli reader call "$prefix.list" | jq -e --argjson want "$want" '.items==$want' >/dev/null
    cmp "$cache/result.json" /fixture/result.original
}
reject() {
    local code=$1 before
    shift
    before=$(sha256sum "$ignored")
    if cli "$@" >/fixture/rejected 2>/fixture/reason; then echo 'Unexpected acceptance' >&2; return 1; fi
    grep -qx "agent returned HTTP $code" /fixture/reason
    [[ $(sha256sum "$ignored") == "$before" ]]
}
# Lookup and replay use the same owner, input and request ID after stock
# mutations or an Agent restart.
change() {
    local tag=$1 token=$2 name=$3 json=$4 targets=$5 req has_neighbors=false
    if jq -e 'has("fixtureData")' "$ignored" >/dev/null; then
        mask_releases >"/fixture/$tag.neighbors"
        has_neighbors=true
    fi
    req=$(cat /proc/sys/kernel/random/uuid)
    printf '%s\n' "$req" >"/fixture/$tag.req"
    printf '%s\n' "$json" >"/fixture/$tag.input"
    if ! cli "$token" call "$prefix.$name" --apply --request-id "$req" --input "$json" >"/fixture/$tag.receipt" 2>/fixture/cli.err; then
        echo "CLI failed on $name" >&2
        grep -E '^agent returned HTTP [0-9]{3}$' /fixture/cli.err >&2 || :
        return 1
    fi
    jq -e --arg req "$req" --arg act "$prefix.$name" --argjson targets "$targets" '
      .action==$act and .request_id==$req and .status=="succeeded" and
      (.targets|sort)==($targets|sort) and ([.results[].target]|sort)==($targets|sort) and
      all(.results[]; .status=="succeeded" and (.evidence.ref|type=="string" and length>0))' "/fixture/$tag.receipt" >/dev/null
    if [[ $has_neighbors == true ]]; then mask_releases | cmp - "/fixture/$tag.neighbors"; fi
}
replay() {
    local tag=$1 token=$2 name=$3 req
    req=$(cat "/fixture/$tag.req")
    cli "$token" run lookup "$req" >/fixture/lookup
    cli "$token" call "$prefix.$name" --apply --request-id "$req" --input-file "/fixture/$tag.input" >/fixture/replay 2>/fixture/cli.err
    jq -es '.[0]==.[1] and .[0]==.[2]' "/fixture/$tag.receipt" /fixture/lookup /fixture/replay >/dev/null
}
a_only=$(jq -cn --arg a "$a" '[$a]')
b_only=$(jq -cn --arg b "$b" '[$b]')
ba=$(jq -cn --arg a "$a" --arg b "$b" '[$b,$a]')
a_grant=$(jq -cn --arg a "release:$a" '[$a]')
ba_grants=$(jq -cn --arg a "release:$a" --arg b "release:$b" '[$b,$a]')
clear_input=$(jq -cn --argjson versions "$ba" '{versions:$versions,confirm:true}')
partial_input=$(jq -cn --argjson versions "$a_only" '{versions:$versions,confirm:true}')
start_agent

stage=scope
list_is "$b_only"
cli narrow call "$prefix.list" --input "$(target "$a")" | jq -e '.items==[]' >/dev/null
reject 403 narrow call "$prefix.list" --input "$(target "$b")"
reject 403 narrow plan "$prefix.add" --input "$(target "$b")"
reject 403 narrow plan "$prefix.remove" --input "$(target "$b")"
list_is "$b_only"
neighbors
echo 'PASS stock-created state, TLS list and exact-release read/write authorization'

stage=add-remove
change first-add narrow add "$(target "$a")" "$a_grant"
list_is "$ba"
cli narrow call "$prefix.list" --input "$(target "$a")" | jq -e --argjson a "$a_only" '.items==$a' >/dev/null
neighbors
# The stock helper appends duplicates. Removal of a version must handle
# records already produced by WebGUI, including their original order.
stock add "$a" | jq -e --argjson ba "$ba" --arg a "$a" '.updateOsIgnoredReleases==($ba+[$a])' >/dev/null
list_is "$(jq -cn --argjson ba "$ba" --arg a "$a" '$ba+[$a]')"
change remove narrow remove "$(target "$a")" "$a_grant"
list_is "$b_only"
neighbors
start_agent
replay first-add narrow add
replay remove narrow remove
list_is "$b_only"
neighbors
echo 'PASS CLI add/remove with stock duplicate entries, preserved neighbors and restart lookup/replay'

stage=clear-guards
change second-add narrow add "$(target "$a")" "$a_grant"
list_is "$ba"
reject 403 narrow plan "$prefix.clear" --input "$clear_input"
reject 403 narrow plan "$prefix.clear" --input '{"versions":[],"confirm":true}'
reject 502 operator plan "$prefix.clear" --input "$partial_input"
cli operator plan "$prefix.clear" --input "$clear_input" >/fixture/clear-plan
plan=$(jq -er --argjson grants "$ba_grants" 'select((.targets|sort)==($grants|sort)) | .id' /fixture/clear-plan)
stock add "$c" >/dev/null
reject 409 operator call "$prefix.clear" --apply --plan "$plan" --input "$clear_input"
list_is "$(jq -cn --argjson ba "$ba" --arg c "$c" '$ba+[$c]')"
neighbors
stock remove "$c" >/dev/null
list_is "$ba"
neighbors
echo 'PASS clear rejected partial authority, incomplete set and changed stock state before any mutation'

stage=clear-with-neighbors
change preserved operator clear "$clear_input" "$ba_grants"
list_is '[]'
jq -e '.updateOsIgnoredReleases==[]' "$ignored" >/dev/null
neighbors
echo 'PASS clear of complete authorized set left unrelated fields, exact decoded bytes and cached result intact'

stage=clear-stock-file
# Reset only this private ignored file with the official helper. With no
# unrelated fields, native clear removes the entire file.
stock clear | jq -e '.==[]' >/dev/null
[[ ! -e $ignored ]]
stock add "$b" >/dev/null
stock add "$a" >/dev/null
jq -e 'keys==["updateOsIgnoredReleases"]' "$ignored" >/dev/null
list_is "$ba"
change unlink operator clear "$clear_input" "$ba_grants"
[[ ! -e $ignored ]]
list_is '[]'
start_agent
replay preserved operator clear
replay unlink operator clear
[[ ! -e $ignored ]]
list_is '[]'
echo 'PASS stock single-field file removed, native getter empty, original clear receipts recovered across restart'
