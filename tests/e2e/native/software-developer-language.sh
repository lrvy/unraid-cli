#!/bin/bash
# Run inside a disposable Unraid 7.4.1 VM. All paths changed by the stock
# language uploader are covered by private mounts before the agent starts.
set +x
set -Eeuo pipefail
umask 077
stage=identity
trap 'echo "FAIL developer language acceptance at $stage (line $LINENO)" >&2' ERR
locale=de_DE
id=lang-$locale
gui=/usr/local/emhttp/webGui
languages=/usr/local/emhttp/languages
reg=/var/log/plugins
boot=/boot/config/plugins
if [[ $# == 0 ]]; then
    : "${TEST_BOOT_DISK:?}" "${TEST_BOOT_SERIAL:?}" "${TEST_DATA_DISK:?}" "${TEST_DATA_SERIAL:?}" "${TEST_AGENT:?}" "${TEST_CLI:?}"
    [[ $EUID == 0 && -b $TEST_BOOT_DISK && -b $TEST_DATA_DISK && ! $TEST_BOOT_DISK -ef $TEST_DATA_DISK ]]
    [[ $(lsblk -ndo SERIAL "$TEST_BOOT_DISK"|xargs) == "$TEST_BOOT_SERIAL" && $(lsblk -ndo SERIAL "$TEST_DATA_DISK"|xargs) == "$TEST_DATA_SERIAL" ]]
    grep -qx 'version="7.4.1"' /etc/unraid-version
    grep -qx 'mdState="STOPPED"' /var/local/emhttp/var.ini
    grep -qx 'fsState="Stopped"' /var/local/emhttp/var.ini
    [[ $(uname -r) == *-Unraid && -f $gui/include/FileUpload.php && -x $TEST_CLI && -x $TEST_AGENT ]]
    base_state() {
        for p in "$languages/$locale" "$reg/$id.xml" "$boot/$id.xml" "$boot/dynamix/$id.zip" "/tmp/plugins/$id.xml" "/tmp/$id.zip" "$gui/javascript/translate.$locale.js"; do
            [[ ! -e $p && ! -L $p ]] || return 1
        done
        sha256sum "$gui/include/FileUpload.php" "$gui/include/languages.key"
    }
    before=$(base_state)
    stage=private-namespace
    root=$(mktemp -d /var/tmp/unraid-developer-language.XXXXXXXX)
    trap 'rmdir -- "$root"' EXIT
    exec 7</proc/self/ns/net 8</proc/self/ns/mnt
    unshare --mount --net --pid --fork --mount-proc --kill-child=KILL --propagation private /bin/bash "$(realpath "$0")" --inside "$root"
    [[ $(base_state) == "$before" ]]
    echo DEVELOPER_LANGUAGE_ACCEPTANCE_PASS
    exit
fi
[[ $# == 2 && $1 == --inside && $2 == /var/tmp/unraid-developer-language.* && $$ == 1 ]]
[[ $(readlink /proc/self/ns/net) != "$(readlink /proc/self/fd/7)" && $(readlink /proc/self/ns/mnt) != "$(readlink /proc/self/fd/8)" ]]
exec 7<&- 8<&-
root=$2
ip link set lo up
[[ -z $(ip route show default) && -z $(ip -6 route show default) ]]
mount -t tmpfs -o mode=0700,nosuid,nodev tmpfs "$root"
install -m 0700 "$TEST_AGENT" "$root/agent"
install -m 0700 "$TEST_CLI" "$root/cli"
js=$(realpath "$gui/javascript")
[[ $js == /usr/local/emhttp/plugins/dynamix/javascript || $js == "$gui/javascript" ]]
for path in "$languages" "$reg" "$js" "$boot" /run; do
    mount -t tmpfs -o mode=0755,nosuid,nodev tmpfs "$path"
    [[ $(stat -fc %T "$path") == tmpfs ]]
done
mount -t tmpfs -o mode=1777,nosuid,nodev tmpfs /tmp
mkdir -p "$boot/dynamix" /tmp/plugins "$languages/en_US"
mkdir -p "$root/v1/pack" "$root/v2/pack"
for ver in v1 v2; do printf 'developer translations %s\n' "$ver" >"$root/$ver/pack/Translations.TXT"; done
printf '{}\n' >"$root/v1/pack/retained.json"
printf 'ignored\n' >"$root/v1/pack/ignored.md"
(cd "$root/v1"; zip -q "$id.zip" pack/*)
(cd "$root/v2"; zip -q "$id.zip" pack/*)
unset HTTP_PROXY HTTPS_PROXY ALL_PROXY http_proxy https_proxy all_proxy
export NO_PROXY=127.0.0.1 no_proxy=127.0.0.1 SSL_CERT_FILE=$root/server.crt
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj '/CN=developer-language' -addext 'subjectAltName=IP:127.0.0.1' \
    -keyout "$root/tls.key" -out "$SSL_CERT_FILE" >/dev/null 2>&1
admin() { "$root/agent" --state-dir "$root/state" "$@"; }
admin token init >/dev/null
admin policy set --only-write-domain software >/dev/null
actions=software.languages.get,software.language.local.add,software.language.local.remove
admin token issue --actions "$actions" --targets "plugin:$id" --out "$root/operator" >/dev/null
endpoint=https://127.0.0.1:19449
pid=
stop() { if [[ -n $pid ]]; then kill "$pid" 2>/dev/null || :; wait "$pid" 2>/dev/null || :; pid=; fi; }
trap stop EXIT
serve() {
    stop
    "$root/agent" --state-dir "$root/state" --adapters native --listen 127.0.0.1:19449 --tls-cert "$SSL_CERT_FILE" --tls-key "$root/tls.key" \
        --approved-plugin "$root/$1/$id.zip" >"$root/agent.log" 2>&1 &
    pid=$!
    for ((i=0;i<90;i++)); do
        kill -0 "$pid"
        if [[ $(curl -s --max-time 2 --cacert "$SSL_CERT_FILE" -o /dev/null -w '%{http_code}' "$endpoint/api/v2/openapi.json") == 401 ]]; then return; fi
        sleep .1
    done
    return 1
}
cli() { "$root/cli" --json --server "$endpoint" --token-file "$root/operator" "$@"; }
input=$(jq -cn --arg t "$id" '{target:$t}')
add=software.language.local.add
remove=software.language.local.remove
deny() {
    local action=$1 payload=$2 code=$3
    if cli plan "$action" --input "$payload" >"$root/plan" 2>"$root/err"; then return 1; fi
    grep -q "HTTP $code" "$root/err"
}
change() {
    local action=$1 req
    req=$(cat /proc/sys/kernel/random/uuid)
    cli call "$action" --apply --request-id "$req" --input "$input" >"$root/receipt" 2>"$root/cli.err"
    jq -e --arg act "$action" --arg req "$req" --arg target "plugin:$id" '.action==$act and .request_id==$req and .status=="succeeded" and
        .targets==[$target] and (.results|length)==1 and .results[0].status=="succeeded" and .results[0].target==$target and (.results[0].evidence.ref|length>0)' "$root/receipt" >/dev/null
    cli run lookup "$req" >"$root/lookup"
    cli call "$action" --apply --request-id "$req" --input "$input" >"$root/replay" 2>"$root/cli.err"
    jq -es '.[0]==.[1] and .[0]==.[2]' "$root/receipt" "$root/lookup" "$root/replay" >/dev/null
}
readback() {
    local ver=$1
    [[ -f $reg/$id.xml && ! -L $reg/$id.xml && ! -e $boot/$id.xml && ! -e $boot/dynamix/$id.zip && ! -e /tmp/$id.zip ]]
    cmp "$root/$ver/pack/Translations.TXT" "$languages/$locale/translations.txt"
    cmp "$root/v1/pack/retained.json" "$languages/$locale/retained.json"
    [[ ! -e $languages/$locale/ignored.md ]]
    php -r '$p=$argv[1];$m=simplexml_load_file($p);if(!$m || (string)$m->LanguagePack!=="de_DE" || (string)$m->Name!=="German translation" ||
       (string)$m->LanguageLocal!=="Deutsch" || (string)$m->Language!=="German" || (string)$m->TemplateURL!==$p ||
       (string)$m->LanguageURL!=="" || (string)$m->Author!==gethostname() || !preg_match("/^[0-9]{4}\\.[0-9]{2}\\.[0-9]{2}$/",(string)$m->Version)) exit(1);' "$reg/$id.xml"
    cli call software.languages.get --input "$input" | jq -e --arg id "$id" --arg locale "$locale" '.items|length==1 and .[0].id==$id and .[0].locale==$locale and .[0].source=="local"' >/dev/null
}
stage=denials
serve v1
deny "$add" '{"target":"lang-fr_FR"}' 403
printf 'private data\n' >"/tmp/$id.zip"
deny "$add" "$input" 502
grep -Fx 'private data' "/tmp/$id.zip" >/dev/null
rm -- "/tmp/$id.zip"
printf 'official registration\n' >"$boot/$id.xml"
ln -s "$boot/$id.xml" "$reg/$id.xml"
deny "$add" "$input" 502
cmp "$boot/$id.xml" "$reg/$id.xml"
rm -- "$reg/$id.xml" "$boot/$id.xml"
stage=add
change "$add"
readback v1
echo 'PASS developer ZIP add used the stock PHP handler, produced a regular local registration, matched approved bytes and denied unrelated locale, temp and persistent targets'
stage=refresh
serve v2
printf 'generated\n' >"$languages/$locale/translations.dot"
printf 'generated\n' >"$js/translate.$locale.js"
change "$add"
readback v2
[[ ! -e $js/translate.$locale.js && ! -e $languages/$locale/translations.dot ]]
echo 'PASS developer ZIP refresh changed translations, retained earlier JSON, cleared both caches and verified replay after source change'
stage=remove
printf '[display]\nlocale="de_DE"\n' >"$boot/dynamix/dynamix.cfg"
deny "$remove" "$input" 502
printf '[display]\nlocale=""\n' >"$boot/dynamix/dynamix.cfg"
printf 'unowned\n' >"$languages/$locale/unrelated.dat"
deny "$remove" "$input" 502
rm -- "$languages/$locale/unrelated.dat"
printf 'generated\n' >"$js/translate.$locale.js"
change "$remove"
for path in "$languages/$locale" "$reg/$id.xml" "$boot/$id.xml" "$boot/dynamix/$id.zip" "/tmp/plugins/$id.xml" "$js/translate.$locale.js"; do
    [[ ! -e $path && ! -L $path ]]
done
echo 'PASS developer ZIP removal rejected active and mixed-content locales, removed the verified pack and caches, and preserved the receipt for replay'
