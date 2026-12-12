#!/bin/bash
# Real guest WebUI, TLS client, CLI, Agent and independent 120-second watchdog.
# Includes one restricted test receiver for the emhttpd changePorts Unix socket.
set +x
set -Eeuo pipefail
umask 077
stage=identity
trap 'printf "FAIL management acceptance at %s (line %s)\n" "$stage" "$LINENO" >&2' ERR
if [[ $# == 0 || ( $# == 1 && $1 == --bindings ) ]]; then
    export NETWORK_BINDING_TEST=${1:-}
    : "${TEST_CLI:?}" "${TEST_AGENT:?}"
    [[ $EUID == 0 && -x $TEST_CLI && -x $TEST_AGENT && $(uname -r) == *-Unraid ]]
    grep -qx 'version="7.4.1"' /etc/unraid-version
    for serial in DEVBOOT1 DEVDATA1; do lsblk -dno SERIAL | grep -qx "$serial"; done
    snapshot() {
        sha256sum /boot/config/ident.cfg /etc/nginx/conf.d/servers.conf
        stat -c "%d:%i %a %s %Y" /etc/shadow
        cat /var/run/nginx.pid
        # The two dedicated hotplugged USB Ethernet fixtures may concurrently
        # move to a different test namespace. Track all other guest interfaces.
        ip -j link show | jq -cS '[.[] | select(.address != "52:54:00:74:01:e1" and .address != "52:54:00:74:01:e2") | .ifname] | sort'
        ip -j route show default | jq -cS .
        curl --noproxy '*' --silent --max-time 3 -o /dev/null -w '%{http_code}' http://127.0.0.1/
    }
    original=$(snapshot)
    [[ ${original: -3} == 302 ]]
    exec 7</proc/self/ns/net 8</proc/self/ns/mnt 9</proc/self/ns/uts
    unshare --mount --uts --ipc --net --pid --fork --mount-proc --kill-child=KILL --propagation private \
        -- /bin/bash "$(readlink -f "$0")" --inside
    [[ $(snapshot) == "$original" ]]
    echo 'PASS original guest nginx PID, WebUI HTTP 302, ident, shadow, nginx server configuration, interfaces and default route preserved'
    if [[ $NETWORK_BINDING_TEST == --bindings ]]; then echo 'NETWORK_BINDINGS_ACCEPTANCE_PASS'; else echo 'NETWORK_MANAGEMENT_ACCEPTANCE_PASS'; fi
    exit
fi

stage=namespace-proof
[[ $# == 1 && $1 == --inside && $$ == 1 ]]
for entry in net:7 mnt:8 uts:9; do
    name=${entry%:*}; fd=${entry#*:}
    [[ $(readlink "/proc/self/fd/$fd") == "$name:"* ]]
    [[ $(readlink "/proc/self/ns/$name") != "$(readlink "/proc/self/fd/$fd")" ]]
done
exec 7<&- 8<&- 9<&-
[[ $(findmnt -n -o PROPAGATION --target /boot) == private ]]
export NO_PROXY='*' no_proxy='*'
unset HTTP_PROXY HTTPS_PROXY ALL_PROXY http_proxy https_proxy all_proxy
mount -t tmpfs -o mode=0755,nosuid,nodev tmpfs /run
if [[ ! /run -ef /var/run ]]; then mount -t tmpfs -o mode=0755,nosuid,nodev tmpfs /var/run; fi
root=/run/management-e2e
mkdir -m 0700 "$root"
install -m 0700 "$TEST_AGENT" "$root/agent"
install -m 0700 "$TEST_CLI" "$root/cli"
install -m 0600 "$(dirname "$(readlink -f "$0")")/network-management-emhttp.php" "$root/form.php"
if [[ $NETWORK_BINDING_TEST == --bindings ]]; then
    # Service update scripts use sed -i on /etc/default/nfs and /etc/hosts.
    # Give every path under /etc a private writable upper layer.
    [[ -d /sys/module/overlay ]]
    mkdir "$root/etc-upper" "$root/etc-work"
    mount -t overlay overlay -o "lowerdir=/etc,upperdir=$root/etc-upper,workdir=$root/etc-work" /etc
    [[ $(stat -f -c %t /etc) == 794c7630 ]]
fi
cp -a /etc/nginx "$root/nginx"
mount --bind "$root/nginx" /etc/nginx
agent=/usr/local/sbin/unraid-agent
[[ -f $agent && -d /usr/local/emhttp/plugins/unraid-cli ]]
mount --bind "$root/agent" "$agent"
mount --bind /usr/local/emhttp /usr/local/emhttp
mount -o remount,bind,ro /usr/local/emhttp
# Translations.php builds helptext.dot on the first login of a fresh boot.
# Let it build the cache against the installed release data inside the fixture.
mkdir "$root/en_US"
cp -a /usr/local/emhttp/languages/en_US/. "$root/en_US/"
mount --bind "$root/en_US" /usr/local/emhttp/languages/en_US
for dir in /tmp /var/tmp /var/log /var/local/emhttp /var/lib/nginx /var/lib/php /boot /mnt /usr/local/emhttp/plugins/unraid-cli; do
    mount -t tmpfs -o mode=0755,nosuid,nodev tmpfs "$dir"
done
if [[ -S /dev/log ]]; then touch "$root/quiet"; mount --bind "$root/quiet" /dev/log; fi
mount -t sysfs -o ro,nosuid,nodev,noexec sysfs /sys
for dir in /run /var/run /boot /etc/nginx /var/local/emhttp /usr/local/emhttp/plugins/unraid-cli; do
    [[ $(stat -f -c %t "$dir") == 1021994 ]]
done
[[ ! -e /var/run/emhttpd.socket && ! -e /var/run/nginx.pid && ! -e /var/run/php-fpm.sock ]]
touch "$root/private-namespace"
# Use a namespace-local shadow entry for the native WebUI login form.
# No real password or hash is copied. Both the generated password and cookie stay in tmpfs.
php -n -r '$d=$argv[1]; $p=bin2hex(random_bytes(24)); file_put_contents("$d/password",$p);
    file_put_contents("$d/shadow","root:".password_hash($p,PASSWORD_BCRYPT).":19000:0:99999:7:::\n");' "$root"
mount --bind "$root/shadow" /etc/shadow
[[ $(stat -f -c %t /etc/shadow) == 1021994 ]]
hostname mgmt-private
[[ -d /sys/module/bridge ]]
ip link set lo up
ip link add br0 type bridge
ip link set br0 up
ip address add 192.0.2.44/24 dev br0
if [[ $NETWORK_BINDING_TEST == --bindings ]]; then
    for dev in br4 extra0; do ip link add "$dev" type bridge; ip link set "$dev" up; done
    ip address add 198.51.100.44/24 dev extra0
    ip address add 203.0.113.44/24 dev br4
    mkdir -p /run/dbus
    dbus-daemon --system --fork --nopidfile
fi
test -z "$(ip route show default)"
mkdir -p /var/log/nginx /boot/config/plugins/unraid-cli /boot/config/ssl/certs
cat >/boot/config/ident.cfg <<'CFG'
PORT="18380"
PORTSSL="18443"
USE_SSL="no"
PORTSSH="22"
USE_SSH="no"
PORTTELNET="23"
USE_TELNET="no"
NAME="mgmt-private"
LOCAL_TLD="local"
CFG
cp /boot/config/ident.cfg /var/local/emhttp/var.ini
php -n -r 'echo "csrf_token=\"",bin2hex(random_bytes(24)),"\"\n";' >>/var/local/emhttp/var.ini
# Native rc.nginx reads this dedicated test certificate for USE_SSL=yes.
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj '/CN=mgmt-private.local' \
    -addext 'subjectAltName=DNS:mgmt-private.local' -keyout "$root/web.key" -out "$root/web.crt" >/dev/null 2>&1
cat "$root/web.crt" "$root/web.key" >/boot/config/ssl/certs/mgmt-private_unraid_bundle.pem
stage=native-services
php-fpm --nodaemonize --allow-to-run-as-root >"$root/php-fpm.log" 2>&1 &
fpm=$!
php -n "$root/form.php" >"$root/form.log" 2>&1 &
receiver=$!
/etc/rc.d/rc.nginx renew >"$root/renew.log" 2>&1
kill -0 "$receiver" "$fpm"
[[ -S /var/run/emhttpd.socket && -S /var/run/php-fpm.sock && -s /var/run/nginx.pid ]]
[[ $(curl -s --max-time 4 -o /dev/null -w '%{http_code}' http://192.0.2.44:18380/) == 302 ]]

state=$root/agent-state
admin() { "$agent" --state-dir "$state" "$@"; }
admin token init >/dev/null
admin token issue --actions network.management_access.update,network.management_access.confirm,network.tls_certificate.update,network.tls_certificate.provision,network.network_extra.update,network.settings.update --targets host --out "$root/operator" >/dev/null
admin policy set --only-write-domain network >/dev/null
export SSL_CERT_FILE=$root/agent.crt
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj '/CN=management-e2e' \
    -addext 'subjectAltName=IP:127.0.0.1' -keyout "$root/agent.key" -out "$SSL_CERT_FILE" >/dev/null 2>&1
endpoint=https://127.0.0.1:19447
start_agent() {
    "$agent" --state-dir "$state" --adapters native --listen 127.0.0.1:19447 \
        --tls-cert "$SSL_CERT_FILE" --tls-key "$root/agent.key" >"$root/agent.log" 2>&1 &
    agentpid=$!
    for ((i=0; i<60; i++)); do
        kill -0 "$agentpid"
        if [[ $(curl -s --max-time 2 --cacert "$SSL_CERT_FILE" -o /dev/null -w '%{http_code}' "$endpoint/api/v2/openapi.json") == 401 ]]; then return; fi
        sleep 0.5
    done
    return 1
}
cli() { "$root/cli" --json --server "$endpoint" --token-file "$root/operator" "$@"; }
stage=agent-readiness
start_agent
if [[ $NETWORK_BINDING_TEST == --bindings ]]; then
    stage=webui-selector-change
    web_status() { curl -s --max-time 2 -o /dev/null -w '%{http_code}' "http://$1:18380/" || true; }
    [[ $(web_status 192.0.2.44) == 302 && $(web_status 203.0.113.44) == 302 && $(web_status 198.51.100.44) == 000 ]]
    request=$(cat /proc/sys/kernel/random/uuid)
    if ! cli call network.network_extra.update --apply --request-id "$request" \
        --input '{"include":["extra0"],"exclude":["br4"]}' >"$root/bind-run" 2>"$root/bind-error"; then
        sed -nE '/^agent returned HTTP [0-9]+/p' "$root/bind-error" >&2
        echo 'FAIL private binding request' >&2
        exit 1
    fi
    jq -e '.status=="succeeded" and (.results[0].evidence.ref|endswith(":nginx-listeners"))' "$root/bind-run" >/dev/null
    cli run lookup "$request" >"$root/bind-lookup"
    jq -es '.[0]==.[1]' "$root/bind-run" "$root/bind-lookup" >/dev/null
    [[ $(web_status 192.0.2.44) == 302 && $(web_status 198.51.100.44) == 302 && $(web_status 203.0.113.44) == 000 ]]
    grep -qx 'include_interfaces="extra0"' /boot/config/network-extra.cfg
    grep -qx 'exclude_interfaces="br4"' /boot/config/network-extra.cfg
    # The release helper can repeat an interface's address after its name.
    read -ra selectors <<<"$(/usr/local/emhttp/webGui/scripts/show_interfaces)"
    [[ " ${selectors[*]} " == *' br0 '* && " ${selectors[*]} " == *' extra0 '* ]]
    for selector in "${selectors[@]}"; do
        [[ $selector == br0 || $selector == extra0 || $selector == 198.51.100.44 ]]
    done
    if /usr/sbin/avahi-daemon -c; then
        grep -Fxq "allow-interfaces=$(IFS=,; echo "${selectors[*]}")" /etc/avahi/avahi-daemon.conf
        echo 'PASS native Avahi running with both included interfaces'
    fi
    stage=webui-selector-recovery
    sh /boot/config/plugins/unraid-cli/recovery/restore-network-extra.sh >"$root/bind-restore" 2>&1
    [[ $(web_status 192.0.2.44) == 302 && $(web_status 203.0.113.44) == 302 && $(web_status 198.51.100.44) == 000 ]]
    echo 'PASS native include/exclude, three independent HTTP endpoint probes, durable receipt and local console recovery'
    exit 0
fi
stage_change() {
    local port=$1 settings=$2
    origin=https://mgmt-private.local:$port
    request=$(cat /proc/sys/kernel/random/uuid)
    jq -cn --arg url "$origin" --argjson fields "$settings" '$fields + {target:"host",public_origin:$url}' >"$root/input"
    cli call network.management_access.update --apply --request-id "$request" --input "@$root/input" >"$root/pending" 2>"$root/request.log"
    jq -e '.status=="pending" and .results[0].evidence.configuration_saved and .results[0].evidence.service_listening and (.results[0].evidence.client_confirmed==false)' "$root/pending" >/dev/null
    id=$(jq -er '.id | select(test("^[a-f0-9]{64}$"))' "$root/pending")
    url=$(jq -er '.results[0].evidence.verification_url' "$root/pending")
    [[ $url == "$origin/plugins/unraid-cli/management-confirm/$id.php" ]]
    cli run lookup "$request" | jq -e --arg id "$id" '.id==$id and .status=="pending"' >/dev/null
}
web() {
    local port=$1
    shift
    curl --silent --show-error --max-time 5 --cacert "$root/web.crt" --resolve "mgmt-private.local:$port:192.0.2.44" "$@"
}
stage=first-migration
stage_change 18444 '{"PORT":"18381","PORTSSL":"18444","USE_SSL":"yes"}'
[[ $(ss -Hlt 'sport = :18380') == '' ]]
[[ $(web 18444 -o /dev/null -w '%{http_code}' "$url") == 302 ]]
stage=webui-login
[[ $(web 18444 --data-urlencode username=root --data-urlencode "password@$root/password" -c "$root/cookies" -o /dev/null -w '%{http_code}' "$origin/login") == 302 ]]
stage=proof-download
[[ $(web 18444 -b "$root/cookies" -o "$root/proof" -w '%{http_code}' "$url") == 200 ]]
[[ $(wc -c <"$root/proof") == 64 ]]
cli credential put --target host --action network.management_access.confirm --file "$root/proof" >"$root/credential"
jq -ec --arg id "$id" '{target:"host",stage_id:$id,credential_ref:.ref}' "$root/credential" >"$root/confirm"
cli call network.management_access.confirm --apply --input "@$root/confirm" >"$root/confirmed" 2>"$root/confirm.log"
jq -e '.status=="succeeded"' "$root/confirmed" >/dev/null
cli run lookup "$request" | jq -e --arg id "$id" '.id==$id and .status=="succeeded" and .results[0].evidence.client_confirmed' >/dev/null
[[ ! -e /run/unraid-cli-management-proof.json && ! -e /usr/local/emhttp/plugins/unraid-cli/management-confirm/$id.php ]]
rm -f "$root/proof" "$root/credential" "$root/confirm"
echo 'PASS HTTP to HTTPS migration, old listener closed, native WebUI login and TLS proof download, owner confirmation and original receipt lookup'
stage=custom-certificate
# Sign test-domain leaves with a private CA, using only this namespace's tmpfs.
openssl req -x509 -newkey rsa:2048 -nodes -days 3 -subj '/CN=Private Unraid E2E CA' \
    -addext 'basicConstraints=critical,CA:TRUE' -addext 'keyUsage=critical,keyCertSign,cRLSign' \
    -keyout "$root/ca.key" -out "$root/ca.crt" >/dev/null 2>&1
issue_leaf() {
    local name=$1
    openssl req -new -nodes -newkey rsa:2048 -subj "/CN=$name" -keyout "$root/new.key" -out "$root/request.csr" >/dev/null 2>&1
    printf 'subjectAltName=DNS:%s\nbasicConstraints=CA:FALSE\nextendedKeyUsage=serverAuth\n' "$name" >"$root/extensions"
    openssl x509 -req -days 2 -sha256 -CA "$root/ca.crt" -CAkey "$root/ca.key" -CAcreateserial \
        -in "$root/request.csr" -extfile "$root/extensions" -out "$root/new.crt" >/dev/null 2>&1
    cat "$root/new.crt" "$root/ca.crt" "$root/new.key" >"$root/new.bundle"
}
send_certificate() {
    cli credential put --target host --action network.tls_certificate.update --file "$root/new.bundle" >"$root/credential"
    jq -ec '{target:"host",credential_ref:.ref}' "$root/credential" >"$root/cert-input"
    cert_request=$(cat /proc/sys/kernel/random/uuid)
    cli call network.tls_certificate.update --apply --request-id "$cert_request" --input "@$root/cert-input" >"$root/cert-run" 2>"$root/cert.log"
}
issue_leaf other-private.local
send_certificate
jq -e '.status=="failed"' "$root/cert-run" >/dev/null
[[ $(web 18444 -o /dev/null -w '%{http_code}' "$origin/") == 302 ]]
issue_leaf mgmt-private.local
send_certificate
digest=$(openssl x509 -in "$root/new.crt" -outform DER | sha256sum | cut -d' ' -f1)
jq -e --arg prefix "sha256:$digest:expires=" '.status=="succeeded" and (.results[0].evidence.ref | startswith($prefix))' "$root/cert-run" >/dev/null
cli run lookup "$cert_request" >"$root/cert-lookup"
jq -es '.[0]==.[1]' "$root/cert-lookup" "$root/cert-run" >/dev/null
cmp "$root/new.bundle" /boot/config/ssl/certs/mgmt-private_unraid_bundle.pem
[[ ! -e /boot/config/ssl/certs/mgmt-private_unraid_bundle.pem.previous ]]
# The old self-signed trust anchor must now fail. Trust the new one only after this check.
if web 18444 -o /dev/null "$origin/" 2>/dev/null; then exit 1; else [[ $? == 60 ]]; fi
cp "$root/ca.crt" "$root/web.crt"
[[ $(web 18444 -o /dev/null -w '%{http_code}' "$origin/") == 302 ]]
rm -f "$root/new.bundle" "$root/new.key" "$root/credential" "$root/cert-input"
echo 'PASS private CA: wrong-host bundle rejected, matching issued leaf saved and served after native reload, fingerprint and trust checked by independent client'
stage=official-provisioning-prerequisites
touch /var/local/emhttp/network.ini
[[ ! -e /var/local/emhttp/connectStatus.json && ! -e /boot/config/ssl/certs/certificate_bundle.pem ]]
if cli plan network.tls_certificate.provision --input '{}' >"$root/provision" 2>"$root/provision-error"; then exit 1; fi
grep -q 'agent returned HTTP 502' "$root/provision-error"
php_args=(-d short_open_tag=1 -d display_errors=0 -d log_errors=0)
if php "${php_args[@]}" /usr/local/emhttp/plugins/dynamix/include/ProvisionCert.php >"$root/official-out" 2>"$root/official-error"; then exit 1; fi
grep -qi 'License key required' "$root/official-error"
[[ ! -e /boot/config/ssl/certs/certificate_bundle.pem ]]
echo 'PASS official provisioning refused missing local prerequisites; release helper required a license and created no bundle'
stage=second-migration
stage_change 18445 '{"PORTSSL":"18445"}'
[[ $(ss -Hlt 'sport = :18444') == '' && $(web 18445 -o /dev/null -w '%{http_code}' "$origin/") == 302 ]]
# Simulate an actual loss of the client and its Agent. Only the independent
# watchdog is allowed to restore the endpoint before the next Agent starts.
rm -f "$root/cookies" "$root/password"
kill -KILL "$agentpid"
wait "$agentpid" 2>/dev/null || true
[[ $(ss -Hlt 'sport = :19447') == '' ]]
[[ $(pgrep -fx "/usr/local/sbin/unraid-agent management-watch $id" | wc -l) == 1 ]]
echo 'PASS proposed second TLS endpoint reachable before loss; Agent stopped and independent matching watchdog running'
stage=unattended-expiry
for ((i=0; i<155; i++)); do
    if [[ ! -e /boot/config/plugins/unraid-cli/recovery/management/active ]]; then break; fi
    sleep 1
done
[[ ! -e /boot/config/plugins/unraid-cli/recovery/management/active ]]
[[ $(ss -Hlt 'sport = :19447') == '' && $(ss -Hlt 'sport = :18445') == '' ]]
[[ $(web 18444 -o /dev/null -w '%{http_code}' https://mgmt-private.local:18444/) == 302 ]]
[[ ! -e /run/unraid-cli-management-proof.json && ! -e /usr/local/emhttp/plugins/unraid-cli/management-confirm/$id.php ]]
grep -qx 'PORTSSL="18444"' /boot/config/ident.cfg
grep -qx 'NGINX_PORTSSL="18444"' /var/local/emhttp/nginx.ini
stage=restarted-agent-lookup
start_agent
cli run lookup "$request" | jq -e --arg id "$id" '.id==$id and .status=="failed" and (.results[0].evidence.client_confirmed==false)' >/dev/null
echo 'PASS native 120-second watchdog restored previous TLS listener before Agent restart; new port closed, private configuration restored, original receipt failed'
if [[ ${NETWORK_TEST_SAVED_HOSTNAME:-0} == 1 ]]; then
    stage=saved-hostname
    for name in mgmt-next mgmt-private; do
        request=$(cat /proc/sys/kernel/random/uuid)
        cli call network.settings.update --apply --request-id "$request" --input "$(jq -cn --arg name "$name" '{hostname:$name}')" >"$root/name-run" 2>"$root/name-error"
        jq -e '.status=="succeeded"' "$root/name-run" >/dev/null
        cli run lookup "$request" >"$root/name-lookup"
        jq -es '.[0]==.[1]' "$root/name-run" "$root/name-lookup" >/dev/null
        grep -qx "NAME=\"$name\"" /boot/config/ident.cfg
    done
    echo 'PASS saved hostname configuration changed and restored through the CLI, both original receipts retained'
fi
echo 'SCOPE guest emcmd, rc.nginx renew, nginx, php-fpm, login, auth-request, CLI, Agent and detached watchdog; restricted Unix form receiver stands in for emhttpd'
