#!/bin/bash
# Run as root in the dedicated Unraid 7.4.1 development VM. Requires openssl,
# curl, jq, zip and an explicitly selected agent and CLI build.
set +x
set -Eeuo pipefail
umask 077
stage=identity
trap 'echo "FAIL software acceptance at $stage (line $LINENO)" >&2' ERR
if [[ $# == 0 ]]; then
    : "${TEST_BOOT_DISK:?}" "${TEST_BOOT_SERIAL:?}" "${TEST_DATA_DISK:?}" "${TEST_DATA_SERIAL:?}" "${TEST_AGENT:?}" "${TEST_CLI:?}"
    [[ $EUID == 0 && -b $TEST_BOOT_DISK && -b $TEST_DATA_DISK && ! $TEST_BOOT_DISK -ef $TEST_DATA_DISK ]]
    [[ $(lsblk -ndo SERIAL "$TEST_BOOT_DISK" | xargs) == "$TEST_BOOT_SERIAL" ]]
    [[ $(lsblk -ndo SERIAL "$TEST_DATA_DISK" | xargs) == "$TEST_DATA_SERIAL" ]]
    grep -qx 'version="7.4.1"' /etc/unraid-version
    [[ $(uname -r) == *-Unraid && -x $TEST_AGENT && -x $TEST_CLI ]]
    root=$(mktemp -d /var/tmp/unraid-software-e2e.XXXXXXXX)
    trap 'rm -rf -- "$root"' EXIT
    # Snapshot the actual guest before creating private cache and cron mounts.
    test ! -e /tmp/plugins/unRAIDServer.plg
    [[ ! -e /usr/local/emhttp/plugins/community.applications ]]
    exec 7</proc/self/ns/net 8</proc/self/ns/mnt
    unshare --mount --net --pid --fork --mount-proc --kill-child=KILL --propagation private \
        /bin/bash "$(realpath "$0")" --inside "$root"
    echo SOFTWARE_ACCEPTANCE_PASS
    exit
fi
[[ $# == 2 && $1 == --inside && $$ == 1 && $2 == /var/tmp/unraid-software-e2e.* ]]
[[ $(readlink /proc/self/ns/net) != "$(readlink /proc/self/fd/7)" ]]
[[ $(readlink /proc/self/ns/mnt) != "$(readlink /proc/self/fd/8)" ]]
exec 7<&- 8<&-
root=$2
ip link set lo up
ip -j link show | jq -e 'all(.[]; .ifname=="lo" or (.flags|index("UP"))==null)' >/dev/null
[[ -z $(ip route show default) && -z $(ip -6 route show default) ]]
mount -t tmpfs -o mode=1777,nosuid,nodev tmpfs /tmp
mkdir /tmp/plugins
chmod 0755 /tmp/plugins
mount -t tmpfs -o mode=0755,nosuid,nodev tmpfs /etc/cron.d
# Native registration and the manifest on the guest boot disk are deliberately
# shared. Reserve unused names before any write, and keep all executable test
# payloads out of the plugin manifests.
reg=/var/log/plugins
boot=/boot/config/plugins
lang=zz_ZZ
lid=lang-$lang
one=unraid-cli-e2e-soft-a
two=unraid-cli-e2e-soft-b
manager=/usr/local/emhttp/plugins/dynamix.plugin.manager/scripts
for id in "$one" "$two"; do
    for path in "$reg/$id.plg" "$boot/$id.plg" "$boot-removed/$id.plg"; do [[ ! -e $path && ! -L $path ]]; done
done
for path in "$reg/$lid.xml" "$boot/$lid.xml" "$boot/dynamix/$lid.zip" "/usr/local/emhttp/languages/$lang"; do [[ ! -e $path && ! -L $path ]]; done
builtin=$(sha256sum "$reg/unRAIDServer.plg")
for state_name in error stale; do
    archive="$boot-$state_name/$one.plg"
    [[ ! -e $archive && ! -L $archive ]]
done
archive_dirs=()
pid= sourcepid=
cleanup() {
    stop_agent
    if [[ -n $sourcepid ]]; then kill "$sourcepid" 2>/dev/null || :; wait "$sourcepid" 2>/dev/null || :; fi
    for id in "$one" "$two"; do
        if [[ -L $reg/$id.plg ]]; then "$manager/plugin" remove "$id.plg" >/dev/null; fi
        rm -f -- "$boot-removed/$id.plg"
    done
    if [[ -L $reg/$lid.xml ]]; then "$manager/language" remove "$lang" >/dev/null; fi
    for state_name in error stale; do rm -f -- "$boot-$state_name/$one.plg"; done
    for dir in "${archive_dirs[@]}"; do rmdir -- "$dir" || :; done
    # Clearing a partial test install also handles a failure before native registration.
    rm -f -- "$boot/dynamix/$lid.zip" "$boot/$lid.xml"
}
stop_agent() {
    if [[ -n $pid ]]; then kill "$pid" 2>/dev/null || :; wait "$pid" 2>/dev/null || :; pid=; fi
}
trap cleanup EXIT
stage=fixtures
mkdir "$root/published" "$root/v1" "$root/v2" "$root/v3" "$root/lang1" "$root/lang2"
endpoint=https://127.0.0.1:19449
sourceurl=https://127.0.0.1:19450
unset ALL_PROXY HTTPS_PROXY HTTP_PROXY all_proxy https_proxy http_proxy
export NO_PROXY=127.0.0.1 no_proxy=127.0.0.1 SSL_CERT_FILE="$root/server.crt"
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj '/CN=software-e2e' -addext 'subjectAltName=IP:127.0.0.1' \
    -keyout "$root/tls.key" -out "$SSL_CERT_FILE" >/dev/null 2>&1
# The native manager launches wget with a fixed environment. Scope private
# trust to this mount namespace so both native wget and the Go client verify TLS.
printf 'ca_certificate = %s\n' "$SSL_CERT_FILE" >"$root/wgetrc"
mount --bind "$root/wgetrc" /etc/wgetrc
for id in "$one" "$two"; do
    for version in 1 2 3; do
        printf '<PLUGIN name="%s" version="%s" pluginURL="%s/%s.plg"><FILE Name="%s/%s-%s"><INLINE>%s</INLINE></FILE></PLUGIN>\n' \
            "$id" "$version" "$sourceurl" "$id" "$root" "$id" "$version" "$version" >"$root/v$version/$id.plg"
    done
done
for version in 1 2; do
    printf '<Language><LanguagePack>%s</LanguagePack><Language>Fixture</Language><Version>%s</Version><TemplateURL>%s/%s.xml</TemplateURL><LanguageURL>%s/%s.zip</LanguageURL></Language>\n' \
        "$lang" "$version" "$sourceurl" "$lid" "$sourceurl" "$lid" >"$root/lang$version/$lid.xml"
    printf 'Installed language fixture %s\n' "$version" >"$root/lang$version/common.txt"
    (cd "$root/lang$version"; zip -q "$lid.zip" common.txt)
done
cp "$root/v1/"*.plg "$root/published/"
(cd "$root/published"; exec openssl s_server -accept 127.0.0.1:19450 -cert "$SSL_CERT_FILE" -key "$root/tls.key" -WWW -quiet) >"$root/source.log" 2>&1 &
sourcepid=$!
for ((i=0;i<50;i++)); do
    if curl -fsS --max-time 2 --cacert "$SSL_CERT_FILE" "$sourceurl/$one.plg" >"$root/download" 2>/dev/null; then break; fi
    sleep .1
done
cmp "$root/v1/$one.plg" "$root/download"
state=$root/state
admin() { "$TEST_AGENT" --state-dir "$state" "$@"; }
admin token init >/dev/null
admin policy set --only-write-domain software >/dev/null
actions=software.plugin.inactive.delete,software.plugin.reinstall,software.plugins.remove_selected,software.plugin.install,software.plugin.install_url,software.plugin.update,software.plugins.update_all,software.plugin.check_updates,software.plugin.remove,software.plugin.install_language,software.language.check_updates,software.language.update,software.language.remove
admin token issue --actions "$actions" --targets "plugin:$one,plugin:$two,plugin:$lid" --out "$root/operator" >/dev/null
admin token issue --actions software.plugins.get,software.os_update.check,software.community_apps.search,software.languages.get,software.plugins.inactive.get --out "$root/reader" >/dev/null
start_agent() {
    local langver=${2:-1}
    stop_agent
    "$TEST_AGENT" --adapters native --state-dir "$state" --listen 127.0.0.1:19449 \
        --approved-plugin "$root/$1/$one.plg" --approved-plugin "$root/$1/$two.plg" \
        --approved-plugin "$root/lang$langver/$lid.xml" --approved-plugin "$root/lang$langver/$lid.zip" \
        --tls-cert "$SSL_CERT_FILE" --tls-key "$root/tls.key" >"$root/agent.log" 2>&1 &
    pid=$!
    for ((i=0;i<80;i++)); do
        kill -0 "$pid"
        if [[ $(curl -s --cacert "$SSL_CERT_FILE" -o /dev/null -w '%{http_code}' "$endpoint/api/v2/openapi.json") == 401 ]]; then return; fi
        sleep .1
    done
    return 1
}
cli() { "$TEST_CLI" --json --server "$endpoint" --token-file "$root/operator" "$@"; }
readcli() { "$TEST_CLI" --json --server "$endpoint" --token-file "$root/reader" "$@"; }
target() { jq -cn --arg t "$1" '{target:$t}'; }
change() {
    local action=$1 input=$2 targets=$3 req
    req=$(cat /proc/sys/kernel/random/uuid)
    if ! cli call "$action" --apply --request-id "$req" --input "$input" >"$root/result" 2>"$root/cli.err"; then
        echo "failed CLI call: $action" >&2
        return 1
    fi
    jq -e --arg req "$req" --arg act "$action" --argjson targets "$targets" '
       .request_id==$req and .action==$act and .status=="succeeded" and (.targets|sort)==($targets|sort) and
       ([.results[].target]|sort)==($targets|sort) and all(.results[]; .status=="succeeded" and (.evidence.ref|length)>0)' "$root/result" >/dev/null
    cli run lookup "$req" >"$root/lookup"
    jq -es '.[0]==.[1]' "$root/result" "$root/lookup" >/dev/null
}
single() { change "$1" "$2" "$(jq -cn --arg t "plugin:$3" '[$t]')"; }
digest() { sha256sum "$1" | cut -d' ' -f1; }
installed_version() {
    local id=$1 version=$2 actual
    [[ $(readlink "$reg/$id.plg") == "$boot/$id.plg" ]]
    cmp "$reg/$id.plg" "$root/v$version/$id.plg"
    [[ $(cat "$root/$id-$version") == "$version" ]]
    actual=$("$manager/plugin" version "$reg/$id.plg")
    [[ $actual == "$version" ]]
    readcli call software.plugins.get --input "$(target "$id")" | jq -e --arg id "$id" --arg ver "$actual" '.items==[$id] and .versions=={($id):$ver}' >/dev/null
}
check_update() {
    local id=$1 old=$2 next=$3
    single software.plugin.check_updates "$(target "$id")" "$id"
    jq -e --arg id "$id" --arg old "$old" --arg next "$next" \
        --arg hash "$(digest "$root/v$next/$id.plg")" '.results[0].evidence.values|.id==$id and .installed==$old and .available==$next and .sha256==$hash' "$root/result" >/dev/null
    cmp "/tmp/plugins/$id.plg" "$root/v$next/$id.plg"
}
stage=inventory
start_agent v1
readcli call software.plugins.get >"$root/inventory"
for plg in "$reg/"*.plg; do
    id=$(basename "$plg" .plg)
    jq -e --arg id "$id" --arg ver "$("$manager/plugin" version "$plg")" '.versions[$id]==$ver and (.items|index($id))!=null' "$root/inventory" >/dev/null
done
[[ $(jq '.items|length' "$root/inventory") == $(find "$reg" -name '*.plg' | wc -l) ]]
readcli call software.os_update.check | jq -e '.values | .installed=="7.4.1" and (has("cached_version")|not) and .status=="no cached update" and (.report_status|type)=="string"' >/dev/null
if readcli call software.community_apps.search >"$root/ca-result" 2>"$root/ca-status"; then exit 1; fi
grep -q 'unknown or unauthorized action' "$root/ca-status"
readcli info | jq -e '.capabilities.keys.ca_catalog.available==false' >/dev/null
code=$({ printf 'Authorization: Bearer '; cat "$root/reader"; } | curl -sS --cacert "$SSL_CERT_FILE" --header @- \
    -H 'Content-Type: application/json' -d '{"input":{}}' -o "$root/ca-result" -w '%{http_code}' "$endpoint/api/v2/workflows/software.community_apps/actions/search")
[[ $code == 422 ]]
jq -e '.code=="capability_unavailable" and .missing==["ca_catalog"]' "$root/ca-result" >/dev/null
echo 'PASS unavailable Community Applications dependency'
echo 'PASS live plugin inventory and installed 7.4.1 OS release with no cached update'
stage=install
single software.plugin.install "$(target "$one")" "$one"
installed_version "$one" 1
single software.plugin.install_url "$(jq -cn --arg id "$two" --arg u "$sourceurl/$two.plg" '{target:$id,url:$u}')" "$two"
installed_version "$two" 1
echo 'PASS approved local and certificate-verified HTTPS install, native payload and flash registration'
stage=check-and-update
cp "$root/v2/"*.plg "$root/published/"
start_agent v2
for id in "$one" "$two"; do check_update "$id" 1 2; done
single software.plugin.update "$(target "$one")" "$one"
installed_version "$one" 2
installed_version "$two" 1
echo 'PASS native update check and digest-pinned single update with unchanged sibling'
stage=batch
cp "$root/v3/"*.plg "$root/published/"
start_agent v3
check_update "$one" 2 3
check_update "$two" 1 3
change software.plugins.update_all "$(jq -cn --arg a "$one" --arg b "$two" '{targets:[$a,$b]}')" \
    "$(jq -cn --arg a "plugin:$one" --arg b "plugin:$two" '[$a,$b]')"
for id in "$one" "$two"; do installed_version "$id" 3; done
echo 'PASS selected batch update across two live plugin registrations with individual receipts'
stage=force
rm "$root/$one-3"
single software.plugin.reinstall "$(jq -cn --arg id "$one" '{target:$id,confirm:true}')" "$one"
installed_version "$one" 3
echo 'PASS explicit same-version force reinstall restored a removed test-owned native payload'
stage=language
single software.plugin.install_language "$(target "$lid")" "$lid"
verify_language() {
    local version=$1
    [[ $(readlink "$reg/$lid.xml") == "$boot/$lid.xml" ]]
    cmp "$boot/$lid.xml" "$root/lang$version/$lid.xml"
    cmp "$boot/dynamix/$lid.zip" "$root/lang$version/$lid.zip"
    cmp "/usr/local/emhttp/languages/$lang/common.txt" "$root/lang$version/common.txt"
    readcli call software.languages.get --input "$(target "$lid")" | jq -e --arg id "$lid" --arg locale "$lang" --arg ver "$version" '.items == [{id:$id,locale:$locale,version:$ver,source:"registered"}]' >/dev/null
}
verify_language 1
readcli call software.languages.get --input '{"target":"lang-en_US"}' | jq -e '.items[0].source == "builtin"' >/dev/null
cp "$root/lang2/$lid.xml" "$root/published/"
cp "$root/lang2/$lid.zip" "$root/published/"
start_agent v3 2
single software.language.check_updates "$(target "$lid")" "$lid"
jq -e --arg id "$lid" --arg hash "$(digest "$root/lang2/$lid.xml")" \
    '.results[0].evidence.values=={id:$id,installed:"1",available:"2",sha256:$hash}' "$root/result" >/dev/null
cmp "/tmp/plugins/$lid.xml" "$root/lang2/$lid.xml"
single software.language.update "$(target "$lid")" "$lid"
verify_language 2
single software.language.remove "$(target "$lid")" "$lid"
[[ ! -e $reg/$lid.xml && ! -L $reg/$lid.xml && ! -e $boot/$lid.xml && ! -e $boot/dynamix/$lid.zip && ! -e /usr/local/emhttp/languages/$lang ]]
echo 'PASS native language installation, registered/built-in inventory, checked update and removal, verified both XMLs, ZIPs and payloads'
stage=remove
single software.plugin.remove "$(target "$one")" "$one"
[[ ! -e $reg/$one.plg && ! -L $reg/$one.plg && ! -e $boot/$one.plg ]]
installed_version "$two" 3
single software.plugin.install "$(target "$one")" "$one"
installed_version "$one" 3
change software.plugins.remove_selected "$(jq -cn --arg a "$one" --arg b "$two" '{targets:[$a,$b],confirm:true}')" \
    "$(jq -cn --arg a "plugin:$one" --arg b "plugin:$two" '[$a,$b]')"
for id in "$one" "$two"; do
    [[ ! -e $reg/$id.plg && ! -L $reg/$id.plg && ! -e $boot/$id.plg ]]
    cmp "$boot-removed/$id.plg" "$root/v3/$id.plg"
done
[[ $(sha256sum "$reg/unRAIDServer.plg") == "$builtin" ]]
echo 'PASS single removal and selected two-plugin batch removal, verified archived manifests and unchanged OS registration'
stage=inactive-archives
expected=$(digest "$root/v3/$one.plg")
for state_name in error stale; do
    if [[ ! -d $boot-$state_name ]]; then mkdir -m 0700 "$boot-$state_name"; archive_dirs+=("$boot-$state_name"); fi
    install -m 0600 "$root/v3/$one.plg" "$boot-$state_name/$one.plg"
done
for state_name in error stale; do
    input=$(jq -cn --arg state "$state_name" --arg id "$one" '{state:$state,target:$id}')
    readcli call software.plugins.inactive.get --input "$input" | jq -e --arg id "$one" --arg state "$state_name" --arg hash "$expected" \
        '.items==[{id:$id,state:$state,sha256:$hash}]' >/dev/null
    single software.plugin.inactive.delete "$(jq -c --arg hash "$expected" '.+{sha256:$hash,confirm:true}' <<<"$input")" "$one"
    [[ ! -e $boot-$state_name/$one.plg ]]
    if [[ $state_name == error ]]; then cmp "$boot-stale/$one.plg" "$root/v3/$one.plg"; fi
done
echo 'PASS native error/stale inventory and targeted archive deletion with independent sibling digest'
