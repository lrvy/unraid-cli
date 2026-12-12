#!/bin/bash
# Runs inside the installed-private Engine after the local fixture image import.
set +x
set -Eeuo pipefail
umask 077
stage=identity
trap 'echo "FAIL private CA container at $stage (line $LINENO)" >&2' ERR
proof=/run/unraid-cli-private-engine
nonce=$(cat "$proof/id")
[[ $EUID == 0 && $nonce =~ ^[0-9a-f-]{36}$ && $(cat /boot/private-engine-id) == "$nonce" ]]
[[ $(stat -fc %T /) == tmpfs && ! -b /dev/sda && ! -b /dev/nvme0n1 ]]
[[ $(docker info --format '{{.DockerRootDir}}') == /var/lib/docker/private-"$nonce" ]]
[[ $(docker info --format '{{json .Labels}}') == *"unraid-cli.private-devlab=$nonce"* ]]
[[ -z $(ip route show default) && -z $(ip -6 route show default) ]]
grep -qx 'version="7.4.1"' /etc/unraid-version
digest() { sha256sum "$1" | cut -d' ' -f1; }
[[ $(digest /tests/community.applications.plg) == 8fb8ace317753d6f57f6b0687b6f9025b11b64da3414f34895df556f2f2953b9 ]]
[[ $(digest /tests/community.applications.txz) == dc268cef741426c3bc69010bf315c8f9fb7886adab92a7b33b6b3984c1330c72 ]]
[[ $(digest /tests/stock-php.ini) == 8e07c94aba9e63e99b5b0483f27fa87e93a048af70675bbfd0bc47f93bd07c06 ]]
if [[ $# == 0 ]]; then
    outer=$(readlink /proc/self/ns/mnt)
    exec unshare --mount --propagation private /bin/bash "$0" "$outer"
fi
[[ $# == 1 && $(readlink /proc/self/ns/mnt) != "$1" ]]
work=$(mktemp -d /tmp/unraid-ca-container.XXXXXXXX)
mkdir "$work"/{lower,upper,overlay-work}
mount --bind /usr "$work/lower"
mount -o remount,bind,ro "$work/lower"
mount -t overlay overlay -o "lowerdir=$work/lower,upperdir=$work/upper,workdir=$work/overlay-work" /usr
[[ $(stat -fc %T /usr) == overlayfs ]]
install -m 0644 /tests/stock-php.ini /etc/php.ini
[[ $(digest /tests/stock-errors-php.ini) == f88abff0227247b2acef5f5e54ceafc660de06362d8ea1c8f3d7dbee0da00e99 ]]
mkdir -p /etc/php.d /etc/cron.d /etc/cron.daily /var/spool/cron/{crontabs,cronstamps}
install -m 0644 /tests/stock-errors-php.ini /etc/php.d/errors-php.ini
ln -s /usr/share/zoneinfo/UTC /etc/localtime
mkdir -p /tmp/plugins /var/local/emhttp/plugins /var/lib/php /var/log/plugins /boot/config/plugins/dynamix
chmod 0755 /tmp/plugins
mkdir -p /var/lib/pkgtools/{packages,scripts,removed_packages,removed_scripts} /var/log/pkgtools
for sub in packages scripts removed_packages removed_scripts; do
    ln -s "/var/lib/pkgtools/$sub" "/var/log/$sub"
done
[[ ! -e /var/log/plugins/community.applications.plg ]]
ca=community.applications
boot=/boot/config/plugins
stage=official-ca-install
mkdir "$boot/$ca"
install -m 0600 /tests/community.applications.txz "$boot/$ca/$ca-2026.11.22-x86_64-1.txz"
manager=/usr/local/emhttp/plugins/dynamix.plugin.manager/scripts/plugin
"$manager" install /tests/community.applications.plg >"$work/plugin.log" 2>&1 || { tail -10 "$work/plugin.log"; exit 1; }
[[ $("$manager" version /var/log/plugins/$ca.plg) == 2026.11.22 ]]
cmp /tests/community.applications.plg "$boot/$ca.plg"
[[ -f /var/lib/pkgtools/packages/$ca-2026.11.22-x86_64-1 ]]
echo 'PASS private Engine installed the stock CA plugin and package'
name=unraid-ca-fixture
image=cli-test-image:local
side=unraid-ca-sibling
id=$(php -r 'echo hash("sha256",json_encode(["container",$argv[1],$argv[2],"","Acceptance"],JSON_UNESCAPED_SLASHES));' -- "$name" "$image")
[[ $id =~ ^[0-9a-f]{64}$ && -z $(docker ps -aq) ]]
sibling=$(docker run --pull=never --name "$side" --network=none -d "$image" /fixture)
side_start=$(docker inspect -f '{{.State.StartedAt}}' "$sibling")
image_id=$(docker image inspect -f '{{.Id}}' "$image")
extra=unraid-ca-extra
network_id=$(docker network create --driver bridge "$extra")
stage=offline-index
mkdir -p /tmp/community.applications/tempFiles/templates-community-apps
cat >"$work/index.php" <<'PHP'
<?php
$_SERVER["DOCUMENT_ROOT"]="/usr/local/emhttp";
$_POST["action"]="fixture";
$docroot=$_SERVER["DOCUMENT_ROOT"];
require "$docroot/plugins/community.applications/include/paths.php";
require "$docroot/plugins/community.applications/include/helpers.php";
if (!is_dir(dirname($caPaths["logging"])) && !mkdir(dirname($caPaths["logging"]),0700,true)) exit(1);
if (!touch($caPaths["logging"])) exit(1);
$app=["Name"=>$argv[1],"Repository"=>$argv[2],"RepoName"=>"Acceptance","Compatible"=>true];
writeJsonFile($caPaths["community-templates-info"],[$app]);
if (readJsonFile($caPaths["community-templates-info"]) !== [$app]) exit(1);
PHP
php "$work/index.php" "$name" "$image" >"$work/index.log" 2>&1
cat >"$work/template.xml" <<XML
<Container version="2">
  <Name>$name</Name><Repository>$image</Repository><Network>bridge</Network><ExtraNetworks>$extra</ExtraNetworks>
  <Privileged>false</Privileged><PostArgs>/fixture</PostArgs>
</Container>
XML
template="$boot/dockerMan/templates-user/my-$name.xml"
[[ ! -e $template ]]
# Only the fresh private WebGUI state is used for this acknowledgement.
php -r '$csrf=bin2hex(random_bytes(32)); if (file_put_contents($argv[1],$csrf)!==64 || !file_put_contents("/var/local/emhttp/var.ini","csrf_token=\"".$csrf."\"\nNAME=\"private-ca\"\ntimeZone=\"UTC\"\n")) exit(1);' -- "$work/csrf"
php -S 127.0.0.1:19451 -t /usr/local/emhttp >"$work/php.log" 2>&1 &
php_pid=$!
agent_pid=
cleanup() {
    [[ -z $agent_pid ]] || kill "$agent_pid" 2>/dev/null || :
    kill "$php_pid" 2>/dev/null || :
    wait 2>/dev/null || :
}
trap cleanup EXIT
stage=agent
admin() { /tests/unraid-agent --state-dir "$work/state" "$@"; }
admin token init >/dev/null
admin policy set --only-write-domain software >/dev/null
admin token issue --actions software.community_apps.install --targets "package:$id" --out "$work/operator" >/dev/null
admin token issue --actions software.community_apps.search --out "$work/reader" >/dev/null
export SSL_CERT_FILE=$work/ca.crt
openssl req -config /dev/null -x509 -newkey rsa:2048 -nodes -days 1 -subj '/CN=private-ca' -addext 'subjectAltName=IP:127.0.0.1' \
    -keyout "$work/key" -out "$SSL_CERT_FILE" >/dev/null 2>&1
/tests/unraid-agent --adapters native --state-dir "$work/state" --listen 127.0.0.1:19449 \
    --tls-cert "$SSL_CERT_FILE" --tls-key "$work/key" --approved-plugin "$work/template.xml" >"$work/agent.log" 2>&1 &
agent_pid=$!
endpoint=https://127.0.0.1:19449
for ((i=0;i<100;i++)); do
    kill -0 "$agent_pid"
    code=$(curl -s --cacert "$SSL_CERT_FILE" -w '%{http_code}' -o /dev/null "$endpoint/api/v2/openapi.json") || :
    [[ $code != 401 ]] || break
    sleep .1
done
[[ $code == 401 ]]
cli() { /tests/unraid-cli --json --server "$endpoint" --token-file "$work/operator" "$@"; }
input=$(jq -cn --arg id "$id" '{target:$id}')
/tests/unraid-cli --json --server "$endpoint" --token-file "$work/reader" call software.community_apps.search --input "$input" \
    | jq -e --arg id "$id" --arg n "$name" --arg repo "$image" '.items==[{id:$id,kind:"container",name:$n,repo:$repo,source:"",author:"Acceptance"}]' >/dev/null
stage=approval
if cli plan software.community_apps.install --input "$input" >"$work/before" 2>"$work/reason"; then exit 1; fi
grep -q 'HTTP 502' "$work/reason"
curl -fsS -d 'action=dismiss_warning' --data-urlencode "csrf_token@$work/csrf" \
    http://127.0.0.1:19451/plugins/community.applications/include/exec.php | jq -e '.status=="warning dismissed"' >/dev/null
[[ $(cat "$boot/$ca/accepted") == 'warning dismissed' && ! -e $boot/$ca/plugins_accepted ]]
req=$(cat /proc/sys/kernel/random/uuid)
stage=deployment
cli call software.community_apps.install --apply --request-id "$req" --input "$input" >"$work/receipt" 2>"$work/reason"
cid=$(docker inspect -f '{{.Id}}' "$name")
[[ $cid =~ ^[0-9a-f]{64}$ && $cid != "$sibling" ]]
cmp "$template" "$work/template.xml"
jq -e --arg req "$req" --arg target "package:$id" --arg ref "$cid:$(digest "$template")" '
    .request_id==$req and .action=="software.community_apps.install" and .status=="succeeded" and .targets==[$target] and
    (.results|length)==1 and .results[0].target==$target and .results[0].status=="succeeded" and .results[0].evidence.ref==$ref' "$work/receipt" >/dev/null
docker inspect "$cid" | jq -e --arg n "/$name" --arg image "$image_id" --arg extra "$extra" --arg nid "$network_id" '
    .[0] | .Name==$n and .State.Running and .Image==$image and .HostConfig.NetworkMode=="bridge" and (.NetworkSettings.Networks|keys|sort)==(["bridge",$extra]|sort) and
    .NetworkSettings.Networks[$extra].NetworkID==$nid and .HostConfig.Privileged==false and
    .Config.Labels["net.unraid.docker.managed"]=="dockerman" and .Path=="/fixture"' >/dev/null
cli run lookup "$req" >"$work/lookup"
cli call software.community_apps.install --apply --request-id "$req" --input "$input" >"$work/replay" 2>"$work/reason"
jq -es '.[0]==.[1] and .[0]==.[2]' "$work/receipt" "$work/lookup" "$work/replay" >/dev/null
[[ $(docker inspect -f '{{.State.Running}} {{.State.StartedAt}}' "$sibling") == "true $side_start" && $(docker ps -q | wc -l) -eq 2 ]]
echo 'PASS CA catalog container deployed by DockerMan with local image, two native networks, exact persistent template, live Engine ID, scoped receipt/replay and unchanged sibling'
