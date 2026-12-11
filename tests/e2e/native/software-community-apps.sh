#!/bin/bash
# Offline catalog acceptance for the pinned official CA package. The guest
# root, /usr and plugin database receive private copy-on-write layers.
set +x
set -Eeuo pipefail
umask 077
stage=identity
trap 'echo "FAIL Community Applications acceptance at $stage (line $LINENO)" >&2' ERR

if [[ $# == 0 ]]; then
    : "${TEST_BOOT_DISK:?}" "${TEST_BOOT_SERIAL:?}" "${TEST_DATA_DISK:?}" "${TEST_DATA_SERIAL:?}"
    : "${TEST_AGENT:?}" "${TEST_CLI:?}" "${TEST_CA_PLG:?}" "${TEST_CA_TXZ:?}"
    [[ $EUID == 0 && -b $TEST_BOOT_DISK && -b $TEST_DATA_DISK && ! $TEST_BOOT_DISK -ef $TEST_DATA_DISK ]]
    [[ $(lsblk -ndo SERIAL "$TEST_BOOT_DISK" | xargs) == "$TEST_BOOT_SERIAL" ]]
    [[ $(lsblk -ndo SERIAL "$TEST_DATA_DISK" | xargs) == "$TEST_DATA_SERIAL" ]]
    grep -qx 'version="7.4.1"' /etc/unraid-version
    grep -qx 'mdState="STOPPED"' /var/local/emhttp/var.ini
    grep -qx 'fsState="Stopped"' /var/local/emhttp/var.ini
    [[ $(uname -r) == *-Unraid && -x $TEST_AGENT && -x $TEST_CLI ]]
    [[ $(sha256sum "$TEST_CA_PLG" | cut -d' ' -f1) == 8fb8ace317753d6f57f6b0687b6f9025b11b64da3414f34895df556f2f2953b9 ]]
    [[ $(sha256sum "$TEST_CA_TXZ" | cut -d' ' -f1) == dc268cef741426c3bc69010bf315c8f9fb7886adab92a7b33b6b3984c1330c72 ]]
    for marker in accepted plugins_accepted; do
        [[ ! -e /boot/config/plugins/community.applications/$marker && ! -L /boot/config/plugins/community.applications/$marker ]]
    done
    [[ ! -e /var/log/plugins/fixture.plg && ! -e /boot/config/plugins/fixture.plg ]]
    for file in /var/log/plugins/lang-zz_ZZ.xml /boot/config/plugins/lang-zz_ZZ.xml /boot/config/plugins/dynamix/lang-zz_ZZ.zip /usr/local/emhttp/languages/zz_ZZ; do
        [[ ! -e $file && ! -L $file ]]
    done
    test ! -e /var/log/plugins/community.applications.plg
    root=$(mktemp -d /var/tmp/unraid-ca-e2e.XXXXXXXX)
    trap 'rmdir -- "$root"' EXIT
    exec 7</proc/self/ns/net 8</proc/self/ns/mnt
    unshare --mount --net --pid --fork --mount-proc --kill-child=KILL --propagation private \
        /bin/bash "$(realpath "$0")" --mount "$root"
    for marker in accepted plugins_accepted; do
        [[ ! -e /boot/config/plugins/community.applications/$marker && ! -L /boot/config/plugins/community.applications/$marker ]]
    done
    [[ ! -e /var/log/plugins/fixture.plg && ! -e /boot/config/plugins/fixture.plg ]]
    for file in /var/log/plugins/lang-zz_ZZ.xml /boot/config/plugins/lang-zz_ZZ.xml /boot/config/plugins/dynamix/lang-zz_ZZ.zip /usr/local/emhttp/languages/zz_ZZ; do
        [[ ! -e $file && ! -L $file ]]
    done
    test ! -e /var/log/plugins/community.applications.plg
    echo COMMUNITY_APPLICATIONS_ACCEPTANCE_PASS
    exit
fi
[[ $$ == 1 ]]
if [[ $1 == --mount ]]; then
    [[ $# == 2 && $2 == /var/tmp/unraid-ca-e2e.* ]]
    [[ $(readlink /proc/self/ns/net) != "$(readlink /proc/self/fd/7)" && $(readlink /proc/self/ns/mnt) != "$(readlink /proc/self/fd/8)" ]]
    exec 7<&- 8<&-
    root=$2
    ip link set lo up
    [[ -z $(ip route show default) && -z $(ip -6 route show default) ]]
    mount -t tmpfs -o mode=0700,nosuid,nodev tmpfs "$root"
    mkdir "$root"/{system,upper,work,uupper,uwork}
    mount -t overlay overlay -o "lowerdir=/,upperdir=$root/upper,workdir=$root/work" "$root/system"
    mount -t overlay overlay -o "lowerdir=/usr,upperdir=$root/uupper,workdir=$root/uwork" "$root/system/usr"
    for path in boot tmp dev run var/log; do mount -t tmpfs -o mode=0755,nosuid tmpfs "$root/system/$path"; done
    mount -t proc -o nosuid,nodev,noexec proc "$root/system/proc"
    for name in null zero random urandom; do
        touch "$root/system/dev/$name"
        mount --bind "/dev/$name" "$root/system/dev/$name"
    done
    mkdir -m 0700 "$root/system/fixture"
    install -m 0700 "$TEST_AGENT" "$root/system/fixture/agent"
    install -m 0700 "$TEST_CLI" "$root/system/fixture/cli"
    install -m 0700 "$0" "$root/system/fixture/check"
    install -m 0600 "$TEST_CA_PLG" "$root/system/fixture/community.applications.plg"
    install -m 0600 "$TEST_CA_TXZ" "$root/system/fixture/ca.txz"
    exec chroot "$root/system" /bin/bash /fixture/check --catalog
fi
[[ $# == 1 && $1 == --catalog ]]
[[ $(stat -fc %T /) == overlayfs && $(stat -fc %T /usr) == overlayfs && $(stat -fc %T /boot) == tmpfs && ! -b /dev/sda ]]
unset HTTP_PROXY HTTPS_PROXY ALL_PROXY http_proxy https_proxy all_proxy
export NO_PROXY=127.0.0.1 no_proxy=127.0.0.1 SSL_CERT_FILE=/fixture/server.crt
manager=/usr/local/emhttp/plugins/dynamix.plugin.manager/scripts/plugin
ca=community.applications
p=/usr/local/emhttp/plugins/$ca
boot=/boot/config/plugins
mkdir -p "$boot/$ca" "$boot/dynamix" /tmp/plugins /var/log/plugins /var/log/pkgtools
install -m 0600 /fixture/ca.txz "$boot/$ca/$ca-2026.11.22-x86_64-1.txz"
stage=official-installer
"$manager" install /fixture/community.applications.plg >/fixture/install.log 2>&1
[[ $("$manager" version "/var/log/plugins/$ca.plg") == 2026.11.22 ]]
[[ $(readlink "/var/log/plugins/$ca.plg") == "$boot/$ca.plg" && -x $p/scripts/pluginInstall.php ]]
cmp "/var/log/plugins/$ca.plg" /fixture/community.applications.plg
[[ -f /var/lib/pkgtools/packages/$ca-2026.11.22-x86_64-1 ]]
echo 'PASS native installer registered official CA 2026.11.22 and installed its verified Slackware package'
stage=offline-index
# The official action initializes this directory and invalidates an old index
# if it is absent. Initialize it before asking the helper to publish the feed.
mkdir -p /tmp/community.applications/tempFiles/templates-community-apps
cat >/fixture/index.php <<'PHP'
<?php
$_SERVER["DOCUMENT_ROOT"]="/usr/local/emhttp";
$_POST["action"]="fixture";
$docroot=$_SERVER["DOCUMENT_ROOT"];
require "$docroot/plugins/community.applications/include/paths.php";
require "$docroot/plugins/community.applications/include/helpers.php";
if (!is_dir(dirname($caPaths["logging"])) && !mkdir(dirname($caPaths["logging"]),0700,true)) exit(1);
if (!touch($caPaths["logging"])) exit(1);
$fixture=["Name"=>"Offline Fixture", "Plugin"=>true, "RepoName"=>"Fixture Author", "PluginURL"=>"https://127.0.0.1:19450/fixture.plg", "Support"=>""];
$hidden=$fixture; $hidden["Name"]="Hidden Fixture"; $hidden["Blacklist"]=true;
$language=["Name"=>"Offline Translation", "Language"=>"Test", "LanguagePack"=>"zz_ZZ", "RepoName"=>"Language Lab",
           "LanguageURL"=>"https://127.0.0.1:19450/lang-zz_ZZ.zip", "TemplateURL"=>"https://127.0.0.1:19450/lang-zz_ZZ.xml", "Version"=>"1"];
$otherXML=$language; $otherXML["TemplateURL"]="https://127.0.0.1:19450/other.xml";
$otherZIP=$language; $otherZIP["LanguageURL"]="https://127.0.0.1:19450/other.zip";
$rows=[$fixture,$hidden,$language,$otherXML,$otherZIP];
writeJsonFile($caPaths["community-templates-info"], $rows);
if (readJsonFile($caPaths["community-templates-info"]) !== $rows) exit(1);
if (!is_array(unserialize(file_get_contents($caPaths["community-templates-info"]),["allowed_classes"=>false]))) exit(1);
PHP
php -d display_errors=1 -d short_open_tag=1 /fixture/index.php >/fixture/index.log 2>&1 || { grep -m1 -E "Fatal error|Uncaught" /fixture/index.log; exit 1; }
# Prepare locally approved plugin and language sources. CA's warning remains outstanding.
mkdir /fixture/published
cat >/fixture/fixture.plg <<'PLG'
<PLUGIN name="fixture" version="1" pluginURL="https://127.0.0.1:19450/fixture.plg">
  <FILE Name="/fixture/installed-payload"><INLINE>CA offline fixture</INLINE></FILE>
</PLUGIN>
PLG
cp /fixture/fixture.plg /fixture/published/fixture.plg
id=$(php -r 'echo hash("sha256",json_encode(["plugin","Offline Fixture","","https://127.0.0.1:19450/fixture.plg","Fixture Author"],JSON_UNESCAPED_SLASHES));')
origin=https://127.0.0.1:19450
lid=lang-zz_ZZ
cat >/fixture/$lid.xml <<'XML'
<Language><LanguagePack>zz_ZZ</LanguagePack><Language>Test</Language><Version>1</Version>
<TemplateURL>https://127.0.0.1:19450/lang-zz_ZZ.xml</TemplateURL><LanguageURL>https://127.0.0.1:19450/lang-zz_ZZ.zip</LanguageURL></Language>
XML
printf 'CA language payload\n' >/fixture/translations.txt
(cd /fixture; zip -q "$lid.zip" translations.txt)
cp "/fixture/$lid.xml" "/fixture/$lid.zip" /fixture/published/
# Independently derive the resource IDs, including both source URLs. Each row
# deliberately has the same name, publisher and locale.
language_id() {
    jq -cn --arg zip "$origin/$1" --arg xml "$origin/$2" '["language","Offline Translation","",$zip,"Language Lab","zz_ZZ",$xml]' |
        tr -d '\n' | sha256sum | cut -d' ' -f1
}
lang_id=$(language_id "$lid.zip" "$lid.xml")
other_xml_id=$(language_id "$lid.zip" other.xml)
other_zip_id=$(language_id other.zip "$lid.xml")
admin() { /fixture/agent --state-dir /fixture/state "$@"; }
admin token init >/dev/null
admin policy set --only-write-domain software >/dev/null
admin token issue --actions software.community_apps.search --out /fixture/reader >/dev/null
admin token issue --actions software.community_apps.install --targets "package:$id,package:$lang_id,package:$other_xml_id,package:$other_zip_id" --out /fixture/operator >/dev/null
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj '/CN=ca-e2e' -addext 'subjectAltName=IP:127.0.0.1' \
    -keyout /fixture/tls.key -out "$SSL_CERT_FILE" >/dev/null 2>&1
endpoint=https://127.0.0.1:19449
/fixture/agent --state-dir /fixture/state --adapters native --listen 127.0.0.1:19449 --approved-plugin /fixture/fixture.plg \
    --approved-plugin "/fixture/$lid.xml" --approved-plugin "/fixture/$lid.zip" \
    --tls-cert "$SSL_CERT_FILE" --tls-key /fixture/tls.key >/fixture/agent.log 2>&1 &
pid=$!
children=("$pid")
cleanup() {
    kill "${children[@]}" 2>/dev/null || :
    wait "${children[@]}" 2>/dev/null || :
}
trap cleanup EXIT
stage=agent
for ((i=0;i<100;i++)); do
    kill -0 "$pid"
    code=$(curl -s --cacert "$SSL_CERT_FILE" -w '%{http_code}' -o /dev/null "$endpoint/api/v2/openapi.json") || :
    if [[ $code == 401 ]]; then break; fi
    sleep .1
done
[[ $code == 401 ]]
cli() { /fixture/cli --json --server "$endpoint" --token-file /fixture/operator "$@"; }
query() { /fixture/cli --json --server "$endpoint" --token-file /fixture/reader "$@"; }
query call software.community_apps.search --input '{"query":"Fixture"}' | jq -e --arg id "$id" \
    '.items==[{id:$id,kind:"plugin",name:"Offline Fixture",repo:"",source:"https://127.0.0.1:19450/fixture.plg",author:"Fixture Author"}]' >/dev/null
query call software.community_apps.search --input "$(jq -cn --arg id "$id" '{target:$id}')" | jq -e --arg id "$id" '.items|length==1 and .[0].id==$id' >/dev/null
echo 'PASS HTTPS searches by name and scoped package ID against the CA-written serialized offline index'
stage=local-warning
[[ ! -e $boot/$ca/accepted && ! -e /var/log/plugins/fixture.plg ]]
if cli plan software.community_apps.install --input "$(jq -cn --arg id "$id" '{target:$id}')" >/fixture/plan 2>/fixture/reason; then exit 1; fi
grep -q 'HTTP 502' /fixture/reason
[[ ! -e $boot/$ca/accepted && ! -e $boot/fixture.plg && ! -e /var/log/plugins/fixture.plg ]]
echo 'PASS CA install preflight refused while local administrator warning is outstanding'
stage=private-origins
# The stock PHP auto-prepend validates same-origin POST requests using
# state/var.ini. Provision a fresh CSRF secret exclusively in this chroot.
[[ $(stat -fc %T "$(realpath /usr/local/emhttp/state)") == overlayfs ]]
php -r '$v=bin2hex(random_bytes(32)); if (file_put_contents("/fixture/csrf",$v)!==64 || !file_put_contents("/usr/local/emhttp/state/var.ini","csrf_token=\"".$v."\"\n")) exit(1);'
(cd /fixture/published; exec openssl s_server -quiet -WWW -accept 127.0.0.1:19450 -cert "$SSL_CERT_FILE" -key /fixture/tls.key) >/fixture/source.log 2>&1 &
children+=("$!")
php -d short_open_tag=1 -d display_errors=0 -S 127.0.0.1:19451 -t /usr/local/emhttp >/fixture/php.log 2>&1 &
children+=("$!")
warning_url=http://127.0.0.1:19451/plugins/community.applications/include/exec.php
for ((i=0;i<100;i++)); do
    if curl -fsS --cacert "$SSL_CERT_FILE" --max-time 2 https://127.0.0.1:19450/fixture.plg >/fixture/fetched 2>/dev/null &&
       curl -fsS --max-time 2 "http://127.0.0.1:19451/plugins/community.applications/Apps.page" >/dev/null 2>/dev/null; then break; fi
    sleep .1
done
cmp /fixture/fetched /fixture/fixture.plg
[[ $(stat -fc %T "$boot/$ca") == tmpfs ]]
input=$(jq -cn --arg id "$id" '{target:$id}')
# Execute CA's own acknowledgement handlers solely in the private tmpfs
# configuration. The PHP listener and package origin share only guest loopback.
stage=first-acknowledgement
code=$(curl -sS -d 'action=dismiss_warning' "$warning_url" -o /fixture/no-csrf -w '%{http_code}')
[[ $code == 403 && ! -e $boot/$ca/accepted ]]
curl -fsS -d 'action=dismiss_warning' --data-urlencode 'csrf_token@/fixture/csrf' "$warning_url" | jq -e '.status=="warning dismissed"' >/dev/null
[[ $(cat "$boot/$ca/accepted") == "warning dismissed" && ! -e $boot/$ca/plugins_accepted ]]
if cli plan software.community_apps.install --input "$input" >/fixture/plan 2>/fixture/reason; then exit 1; fi
grep -q 'HTTP 502' /fixture/reason
[[ ! -e $boot/fixture.plg && ! -L /var/log/plugins/fixture.plg ]]
echo 'PASS CA plugin installation still refused until the native plugin privilege warning is acknowledged'
stage=language-catalog
query call software.community_apps.search --input '{"query":"Offline Translation"}' >/fixture/language-rows
jq -e --arg origin "$origin" --arg id "$lang_id" --arg x "$other_xml_id" --arg z "$other_zip_id" '
  ([.items[].id]|sort)==([$id,$x,$z]|sort) and
  all(.items[]; .kind=="language" and .name=="Offline Translation" and .language_pack=="zz_ZZ") and
  any(.items[]; .id==$id and .template_url==($origin+"/lang-zz_ZZ.xml") and .source==($origin+"/lang-zz_ZZ.zip"))
' /fixture/language-rows >/dev/null
language_absent() {
    for path in "$boot/$lid.xml" "$boot/dynamix/$lid.zip" "/var/log/plugins/$lid.xml" /usr/local/emhttp/languages/zz_ZZ; do
        [[ ! -e $path && ! -L $path ]]
    done
}
for bad in "$other_xml_id" "$other_zip_id"; do
    if cli plan software.community_apps.install --input "$(jq -cn --arg id "$bad" '{target:$id}')" >/fixture/plan 2>/fixture/reason; then exit 1; fi
    grep -q 'HTTP 502' /fixture/reason
    language_absent
done
echo 'PASS same-locale language catalog rows retain distinct IDs and mismatched XML or ZIP origins cannot preflight'
lang_input=$(jq -cn --arg id "$lang_id" '{target:$id}')
for ext in xml zip; do
    printf 'Unapproved content\n' >"/fixture/published/$lid.$ext"
    req=$(cat /proc/sys/kernel/random/uuid)
    cli call software.community_apps.install --apply --request-id "$req" --input "$lang_input" >/fixture/rejected 2>/fixture/cli.err
    jq -e --arg req "$req" --arg resource "package:$lang_id" '
      .status=="failed" and .request_id==$req and .targets==[$resource] and
      (.results|length)==1 and .results[0].status=="failed" and .results[0].target==$resource' /fixture/rejected >/dev/null
    language_absent
    cp "/fixture/$lid.$ext" "/fixture/published/$lid.$ext"
done
echo 'PASS HTTPS origin content changes rejected independently for XML and ZIP before native language installation'
[[ ! -e $boot/$ca/plugins_accepted ]]
req=$(cat /proc/sys/kernel/random/uuid)
cli call software.community_apps.install --apply --request-id "$req" --input "$lang_input" >/fixture/language-receipt 2>/fixture/cli.err
xsha=$(sha256sum "/fixture/$lid.xml" | cut -d' ' -f1)
zsha=$(sha256sum "/fixture/$lid.zip" | cut -d' ' -f1)
jq -e --arg req "$req" --arg resource "package:$lang_id" --arg ref "$lid:$xsha:$zsha" '
  .status=="succeeded" and .action=="software.community_apps.install" and .request_id==$req and .targets==[$resource]
  and (.results|length)==1 and .results[0].status=="succeeded" and .results[0].target==$resource and .results[0].evidence.ref==$ref' /fixture/language-receipt >/dev/null
[[ $(readlink "/var/log/plugins/$lid.xml") == "$boot/$lid.xml" ]]
cmp "/fixture/$lid.xml" "$boot/$lid.xml"
cmp "/fixture/$lid.zip" "$boot/dynamix/$lid.zip"
cmp /fixture/translations.txt /usr/local/emhttp/languages/zz_ZZ/translations.txt
cli run lookup "$req" >/fixture/language-lookup
cli call software.community_apps.install --apply --request-id "$req" --input "$lang_input" >/fixture/language-replay 2>/fixture/cli.err
jq -es '.[0]==.[1] and .[0]==.[2]' /fixture/language-receipt /fixture/language-lookup /fixture/language-replay >/dev/null
echo 'PASS CA language install through its verified catalog XML and ZIP, native language registration, translation bytes, lookup and replay'
stage=second-acknowledgement
curl -fsS -d 'action=dismiss_plugin_warning' --data-urlencode 'csrf_token@/fixture/csrf' "$warning_url" | jq -e '.status=="disclaimed"' >/dev/null
[[ $(cat "$boot/$ca/plugins_accepted") == "disclaimer ok" ]]
stage=scope
other=$(printf 'a%.0s' {1..64})
[[ $other != "$id" ]]
if cli plan software.community_apps.install --input "$(jq -cn --arg id "$other" '{target:$id}')" >/fixture/scope 2>/fixture/reason; then exit 1; fi
grep -q 'HTTP 403' /fixture/reason
stage=install
ca_before=$(sha256sum "$boot/$ca.plg")
req=$(cat /proc/sys/kernel/random/uuid)
cli call software.community_apps.install --apply --request-id "$req" --input "$input" > /fixture/receipt 2>/fixture/cli.err
sha=$(sha256sum /fixture/fixture.plg | cut -d' ' -f1)
jq -e --arg req "$req" --arg resource "package:$id" --arg ref "fixture:1:$sha" '
  .action=="software.community_apps.install" and .request_id==$req and .status=="succeeded" and .targets==[$resource]
  and (.results|length)==1 and .results[0].target==$resource and .results[0].status=="succeeded" and .results[0].evidence.ref==$ref' /fixture/receipt >/dev/null
[[ $(readlink /var/log/plugins/fixture.plg) == "$boot/fixture.plg" ]]
cmp /fixture/fixture.plg "$boot/fixture.plg"
[[ $("$manager" version /var/log/plugins/fixture.plg) == 1 && $(cat /fixture/installed-payload) == 'CA offline fixture' ]]
cli run lookup "$req" >/fixture/lookup
jq -es '.[0]==.[1]' /fixture/receipt /fixture/lookup >/dev/null
cli call software.community_apps.install --apply --request-id "$req" --input "$input" > /fixture/replay 2>/fixture/cli.err
jq -es '.[0]==.[1]' /fixture/receipt /fixture/replay >/dev/null
[[ $(sha256sum "$boot/$ca.plg") == "$ca_before" ]]
echo 'PASS CA catalog plugin install via verified HTTPS, persistent registration, native payload, receipt lookup and replay'
# Remove only the private, CA-written test index. A disconnected guest must
# surface the unavailable inventory and leave the missing index absent.
stage=unavailable-feed
cache=/tmp/community.applications/tempFiles/templates_new.json
[[ -f $cache && -z $(ip route show default) && -z $(ip -6 route show default) ]]
rm -- "$cache"
if query call software.community_apps.search --input '{"query":"Offline Fixture"}' > /fixture/no-feed 2>/fixture/refresh-error; then exit 1; fi
grep -q 'HTTP 502' /fixture/refresh-error
[[ ! -e $cache ]]
echo 'PASS missing index on a disconnected guest returned HTTP 502 and remained absent'
