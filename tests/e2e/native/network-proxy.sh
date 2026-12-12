#!/bin/bash
# TEST_AGENT and TEST_CLI must be Linux executables in the disposable 7.4.1 guest.
# The native fixed connectivity URL is forwarded to a controlled loopback origin.
set +x
set -Eeuo pipefail
umask 077
stage=identity
trap 'printf "FAIL outgoing proxy acceptance at %s, line %s\n" "$stage" "$LINENO" >&2' ERR
cfg=/boot/config/plugins/dynamix/outgoingproxy.cfg
profile=/etc/profile.d/proxy.sh
ini=/usr/local/emhttp/state/proxy.ini
if [[ $# == 0 ]]; then
    : "${TEST_AGENT:?}" "${TEST_CLI:?}"
    [[ $EUID == 0 && -x $TEST_AGENT && -x $TEST_CLI && $(uname -r) == *-Unraid ]]
    grep -qx 'version="7.4.1"' /etc/unraid-version
    for s in DEVBOOT1 DEVDATA1; do lsblk -nd -o SERIAL | awk -v s="$s" '$1==s{n++}END{exit !(n==1)}'; done
    snapshot() {
        local f
        for f in "$cfg" "$profile" "$ini"; do if [[ -f $f ]]; then sha256sum "$f"; else printf 'absent %s\n' "$f"; fi; done
    }
    before=$(snapshot)
    exec 7</proc/self/ns/net 8</proc/self/ns/mnt
    rc=0
    unshare --mount --net --pid --fork --mount-proc --kill-child=KILL --propagation private \
        -- /bin/bash "$(readlink -f "$0")" --inside || rc=$?
    [[ $(snapshot) == "$before" ]]
    echo 'PASS original guest proxy slots and generated proxy configuration retained'
    ((rc == 0)) || exit "$rc"
    echo 'NETWORK_OUTGOING_PROXY_ACCEPTANCE_PASS'
    exit
fi

stage=isolation
[[ $# == 1 && $1 == --inside && $$ == 1 ]]
[[ $(readlink /proc/self/fd/7) == net:* && $(readlink /proc/self/fd/8) == mnt:* ]]
[[ $(readlink /proc/self/fd/7) != "$(readlink /proc/self/ns/net)" && $(readlink /proc/self/fd/8) != "$(readlink /proc/self/ns/mnt)" ]]
exec 7<&- 8<&-
[[ $(findmnt -n -o PROPAGATION --target /boot) == private ]]
mount -t tmpfs -o mode=0755,nodev,nosuid tmpfs /run
if [[ ! /var/run -ef /run ]]; then mount -t tmpfs -o mode=0755,nodev,nosuid tmpfs /var/run; fi
root=/run/proxy-acceptance
mkdir -m 0700 "$root"
install -m 0700 "$TEST_AGENT" "$root/agent"
install -m 0700 "$TEST_CLI" "$root/cli"
for path in /boot /var/local/emhttp /etc/profile.d /tmp /var/log; do mount -t tmpfs -o mode=0755,nodev,nosuid tmpfs "$path"; done
[[ /usr/local/emhttp/state -ef /var/local/emhttp && ! -S /var/run/emhttpd.socket ]]
for path in /boot /usr/local/emhttp/state /etc/profile.d; do [[ $(stat -f -c %t "$path") == 1021994 ]]; done
unset HTTP_PROXY HTTPS_PROXY ALL_PROXY NO_PROXY http_proxy https_proxy all_proxy no_proxy
export NO_PROXY=127.0.0.1 no_proxy=127.0.0.1
touch "$root/log-sink"
if [[ -S /dev/log ]]; then mount --bind "$root/log-sink" /dev/log; fi
ip -j link show | jq -e 'all(.[]; (.flags|index("UP")) == null)' >/dev/null
ip link set lo up
for f in -4 -6; do [[ -z $(ip "$f" route show default) ]]; done
mkdir -p /boot/config/plugins/dynamix
openssl rand -hex 16 >"$root/marker"

stage=loopback-origin-and-proxy
cat >"$root/origin.php" <<'PHP'
<?php
$routes = ['www.msftncsi.com/ncsi.txt' => 'ncsi', 'origin.fixture.test/check' => 'client'];
$tag = $routes[($_SERVER['HTTP_HOST'] ?? '').($_SERVER['REQUEST_URI'] ?? '')] ?? null;
if ($_SERVER['REMOTE_ADDR'] !== '127.0.0.1' || $_SERVER['REQUEST_METHOD'] !== 'GET' || !$tag) { http_response_code(404); exit; }
file_put_contents('/run/proxy-acceptance/origin.log', $tag."\n", FILE_APPEND | LOCK_EX);
if ($tag === 'client') { readfile('/run/proxy-acceptance/marker'); exit; }
echo file_exists('/run/proxy-acceptance/bad-content') ? 'unexpected' : 'Microsoft NCSI';
PHP
cat >"$root/proxy.php" <<'PHP'
<?php
$server = stream_socket_server('tcp://127.0.0.1:18081', $errno, $error);
if (!$server) exit(1);
$routes = ['http://www.msftncsi.com/ncsi.txt'=>['www.msftncsi.com','/ncsi.txt','ncsi'],
           'http://origin.fixture.test/check'=>['origin.fixture.test','/check','client']];
while ($s = stream_socket_accept($server, -1)) {
    stream_set_timeout($s, 3);
    $line = trim((string)fgets($s,512));
    $parts = explode(' ', $line);
    $r = count($parts)===3 && $parts[0]==='GET' && $parts[2]==='HTTP/1.1' ? ($routes[$parts[1]] ?? null) : null;
    for ($i=0;$i<32 && ($h=fgets($s,1024))!==false && $h!=="\r\n";++$i) {}
    if (!$r) { fwrite($s,"HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"); fclose($s); continue; }
    $origin = stream_socket_client('tcp://127.0.0.2:18080', $errno, $error, 2);
    if (!$origin) exit(1);
    file_put_contents('/run/proxy-acceptance/forwarded.log',$r[2]."\n",FILE_APPEND|LOCK_EX);
    stream_set_timeout($origin,3);
    fwrite($origin,"GET ".$r[1]." HTTP/1.1\r\nHost: ".$r[0]."\r\nConnection: close\r\n\r\n");
    stream_copy_to_stream($origin,$s);
    fclose($origin); fclose($s);
}
PHP
php -n -S 127.0.0.2:18080 "$root/origin.php" >"$root/origin-server.log" 2>&1 &
origin_pid=$!
php -n "$root/proxy.php" >"$root/proxy-server.log" 2>&1 &
proxy_pid=$!
stage=agent
action=network.outgoing_proxy.update
state=$root/state
admin() { "$root/agent" --state-dir "$state" "$@"; }
admin token init >/dev/null
admin policy set --only-write-domain network >/dev/null
admin token issue --actions "$action" --targets host --out "$root/operator" >/dev/null
export SSL_CERT_FILE=$root/cert
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj '/CN=private-proxy-test' \
    -addext 'subjectAltName=IP:127.0.0.1' -keyout "$root/key" -out "$SSL_CERT_FILE" >/dev/null 2>&1
endpoint=https://127.0.0.1:19447
"$root/agent" --state-dir "$state" --adapters native --listen 127.0.0.1:19447 --tls-cert "$SSL_CERT_FILE" --tls-key "$root/key" >"$root/agent.log" 2>&1 &
pid=$!
for ((i=0; i<60; i++)); do
    kill -0 "$pid" "$origin_pid" "$proxy_pid"
    if [[ $(curl -s --max-time 1 --cacert "$SSL_CERT_FILE" -o /dev/null -w '%{http_code}' "$endpoint/api/v2/openapi.json") == 401 ]]; then break; fi
    sleep 0.5
done
cli() { "$root/cli" --json --server "$endpoint" --token-file "$root/operator" "$@"; }
change() {
    local data=$1 status=$2 suffix=$3 req
    req=$(cat /proc/sys/kernel/random/uuid)
    cli call "$action" --input "$data" --request-id "$req" --apply >"$root/receipt" 2>"$root/cli-error"
    jq -e --arg action "$action" --arg req "$req" --arg status "$status" --arg suffix "$suffix" '
        .action==$action and .request_id==$req and .status==$status and .targets==["host"] and
        .results[0].status==$status and ($status!="succeeded" or (.results[0].evidence.ref|endswith(":"+$suffix)))' "$root/receipt" >/dev/null
    cli run lookup "$req" >"$root/lookup"
    jq -es '.[0]==.[1]' "$root/receipt" "$root/lookup" >/dev/null
}
stage=active-proxy
change '{"slot":1,"name":"Loopback probe","url":"http://127.0.0.1:18081","active":"1"}' succeeded reachable
grep -Fxq 'http_proxy=http://127.0.0.1:18081' "$ini"
grep -Fxq 'proxy_active="1"' "$cfg"
[[ $(grep -c '^ncsi$' "$root/origin.log") -ge 2 ]]
cmp "$root/origin.log" "$root/forwarded.log"
( source "$profile"; curl -fsS --max-time 4 http://origin.fixture.test/check ) >"$root/result"
cmp "$root/marker" "$root/result"
[[ $(grep -c '^client$' "$root/forwarded.log") == 1 ]]
cmp "$root/origin.log" "$root/forwarded.log"
echo 'PASS active slot saved, connectivity probes reached the controlled origin before and after dispatch, generated profile routed an independent client request'

stage=unhealthy-origin
before=$(sha256sum "$cfg" "$profile" "$ini")
touch "$root/bad-content"
change '{"slot":1,"name":"Bad content"}' failed ''
[[ $(sha256sum "$cfg" "$profile" "$ini") == "$before" ]]
rm "$root/bad-content"
echo 'PASS wrong connectivity response rejected and all three files preserved'

stage=disable-and-credential-storage
change '{"slot":0,"active":"0"}' succeeded disabled
for key in http_proxy https_proxy no_proxy; do grep -Fxq "unset $key" "$profile"; grep -Fxq "$key=" "$ini"; done
generated=$(sha256sum "$profile" "$ini")
php -n -r '$v=["username"=>"proxyfixture","password"=>bin2hex(random_bytes(18))]; file_put_contents($argv[1],json_encode($v));' "$root/private.json"
cli credential put --target host --action "$action" --file "$root/private.json" >"$root/credential"
jq -ce '{slot:2,name:"Inactive credentials",url:"http://127.0.0.1:18081",credential_ref:.ref}' "$root/credential" >"$root/input"
change "@$root/input" succeeded stored
[[ $(stat -c %a "$cfg") == 600 && $(sha256sum "$profile" "$ini") == "$generated" ]]
php -r 'require "/usr/local/emhttp/plugins/dynamix/include/OutgoingProxyLib.php";
    $c=parse_plugin_config(); $want=json_decode(file_get_contents($argv[1]),true);
    exit(($c["proxy_user_2"]??null)===$want["username"] && hash_equals($want["password"],decrypt_data($c["proxy_pass_2"])) ? 0:1);' "$root/private.json"
before=$(sha256sum "$cfg" "$profile" "$ini")
change '{"slot":0,"active":"2"}' failed ''
[[ $(sha256sum "$cfg" "$profile" "$ini") == "$before" ]]
change '{"slot":2,"clear_credentials":"yes"}' succeeded stored
php -r '$c=parse_ini_file($argv[1],false,INI_SCANNER_RAW);exit(($c["proxy_user_2"]??null)==="" && ($c["proxy_pass_2"]??null)==="" ? 0:1);' "$cfg"
echo 'PASS disabled generated state, private inactive encrypted credential round trip using the release decoder, activation refusal and clearing'
echo 'SCOPE proxy and origin both in private netns loopback; no external connectivity or public origin availability tested'
