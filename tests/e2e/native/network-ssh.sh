#!/bin/bash
# Run with TEST_AGENT and TEST_CLI in the designated 7.4.1 guest. The
# proprietary changePorts receiver is replaced only inside this namespace.
set +x
set -Eeuo pipefail
umask 077
stage=identity
trap 'printf "FAIL SSH acceptance at %s, line %s\n" "$stage" "$LINENO" >&2' ERR
if [[ $# == 0 ]]; then
    : "${TEST_AGENT:?}" "${TEST_CLI:?}"
    [[ $EUID == 0 && -x $TEST_AGENT && -x $TEST_CLI && $(uname -r) == *-Unraid ]]
    grep -qx 'version="7.4.1"' /etc/unraid-version
    for s in DEVBOOT1 DEVDATA1; do lsblk -nd -o SERIAL | awk -v s="$s" '$1==s{n++}END{exit !(n==1)}'; done
    baseline() {
        sha256sum /boot/config/ident.cfg /etc/{services,inetd.conf,ssh/sshd_config}
        stat -c '%d:%i %a %s %Y' /etc/shadow
        if [[ -f /usr/bin/upnpc ]]; then stat -c '%a %s %Y' /usr/bin/upnpc; fi
        ss -H -ltnp | awk '/\("sshd",pid=/ {print $4,$NF}' | sort
    }
    before=$(baseline)
    exec 7</proc/self/ns/net 8</proc/self/ns/mnt
    rc=0
    unshare --mount --uts --net --pid --ipc --fork --mount-proc --kill-child=KILL --propagation private \
        -- /bin/bash "$(readlink -f "$0")" --inside || rc=$?
    [[ $(baseline) == "$before" ]]
    echo 'PASS guest sshd listeners and PIDs, SSH and inetd configuration, shadow metadata and UPnP permissions retained'
    ((rc == 0)) || exit "$rc"
    echo 'NETWORK_SSH_ACCEPTANCE_PASS'
    exit
fi

stage=isolation
[[ $# == 1 && $1 == --inside && $$ == 1 ]]
[[ $(readlink /proc/self/fd/7) == net:* && $(readlink /proc/self/fd/8) == mnt:* ]]
[[ $(readlink /proc/self/fd/7) != "$(readlink /proc/self/ns/net)" && $(readlink /proc/self/fd/8) != "$(readlink /proc/self/ns/mnt)" ]]
exec 7<&- 8<&-
[[ $(findmnt -n -o PROPAGATION --target /boot) == private ]]
mount -t tmpfs -o mode=0755,nosuid,nodev tmpfs /run
if [[ ! /var/run -ef /run ]]; then mount -t tmpfs -o mode=0755,nosuid,nodev tmpfs /var/run; fi
root=/run/ssh-acceptance
mkdir -m 0700 "$root"
install -m 0700 "$TEST_AGENT" "$root/agent"
install -m 0700 "$TEST_CLI" "$root/cli"
for dir in /tmp /var/tmp /var/log /var/local/emhttp /boot /mnt /root /etc/ssh; do
    mount -t tmpfs -o mode=0755,nosuid,nodev tmpfs "$dir"
done
[[ ! -S /var/run/emhttpd.socket && ! -e /etc/ssh/ssh_host_ed25519_key && ! -e /root/.ssh ]]
for dir in /etc/ssh /var/local/emhttp /boot /root /run; do [[ $(stat -f -c %t "$dir") == 1021994 ]]; done
mount -t sysfs -o ro,nosuid,nodev,noexec sysfs /sys
chmod 1777 /tmp /var/tmp
chmod 0700 /root
# update_access also reconciles the inetd TELNET settings and UPnP file mode.
# Give those branches their own files, even though this test requests only SSH.
printf '#telnet stream tcp nowait root /usr/sbin/tcpd telnetd\n' >"$root/inetd"
printf 'telnet 23/tcp\nssh 22/tcp\n' >"$root/services"
mount --bind "$root/inetd" /etc/inetd.conf
mount --bind "$root/services" /etc/services
if [[ -f /usr/bin/upnpc ]]; then cp -p /usr/bin/upnpc "$root/upnpc"; mount --bind "$root/upnpc" /usr/bin/upnpc; fi
touch "$root/log-sink"
if [[ -S /dev/log ]]; then mount --bind "$root/log-sink" /dev/log; fi
# A synthetic, unlocked root shadow entry is required by the stock PAM-less
# OpenSSH account check; password authentication is disabled.
{ printf 'root:'; openssl rand -hex 20 | openssl passwd -6 -stdin | tr -d '\n'; printf ':20000:0:99999:7:::\n'; } >"$root/shadow"
mount --bind "$root/shadow" /etc/shadow
hostname ssh-private
unset HTTP_PROXY HTTPS_PROXY ALL_PROXY http_proxy https_proxy all_proxy
export NO_PROXY=127.0.0.1 no_proxy=127.0.0.1 HOME=/root
ip -j link show | jq -e 'all(.[]; (.flags | index("UP")) == null)' >/dev/null
ip link set lo up
stage=ephemeral-ssh
mkdir -p /root/.ssh /boot/config/{plugins/unraid-cli,ssh}
chmod 0700 /root/.ssh
ssh-keygen -q -t ed25519 -N '' -f /etc/ssh/ssh_host_ed25519_key
ssh-keygen -q -t ed25519 -N '' -f "$root/client"
install -m 0600 "$root/client.pub" /root/.ssh/authorized_keys
awk '{print "private-fixture-host",$1,$2}' /etc/ssh/ssh_host_ed25519_key.pub >"$root/known_hosts"
cat >/etc/ssh/sshd_config <<'CONFIG'
#Port 22
ListenAddress 127.0.0.1
HostKey /etc/ssh/ssh_host_ed25519_key
PubkeyAuthentication yes
PasswordAuthentication no
KbdInteractiveAuthentication no
UsePAM no
PermitRootLogin prohibit-password
AllowUsers root
AuthorizedKeysFile /root/.ssh/authorized_keys
AllowTcpForwarding no
X11Forwarding no
PermitTunnel no
PidFile /var/run/sshd.pid
CONFIG
cat >/boot/config/ident.cfg <<'CONFIG'
USE_SSH="no"
PORTSSH="18222"
USE_TELNET="no"
PORTTELNET="23"
USE_UPNP="no"
CONFIG
cp /boot/config/ident.cfg /var/local/emhttp/var.ini
php -n -r 'echo "csrf_token=\"",bin2hex(random_bytes(24)),"\"\n";' >>/var/local/emhttp/var.ini

stage=private-emhttp-receiver
# Keep the acceptance fixture's allowed operations finite. emcmd, update_access,
# rc.sshd, sshd and the client all come from the unmodified guest release.
cat >"$root/receiver.php" <<'PHP'
<?php
umask(0077);
$socket = stream_socket_server('unix:///var/run/emhttpd.socket', $number, $error);
if (!$socket) exit(1);
function acceptSSH($body) {
    parse_str($body, $form);
    $state = parse_ini_file('/var/local/emhttp/var.ini', false, INI_SCANNER_RAW);
    if (count($form) !== 6 || ($form['changePorts'] ?? null) !== 'Apply' ||
        ($form['server_name'] ?? null) !== 'localhost' || ($form['server_addr'] ?? null) !== '127.0.0.1' ||
        !in_array($form['USE_SSH'] ?? null, ['no','yes'], true) ||
        !in_array($form['PORTSSH'] ?? null, ['18222','18223'], true) ||
        !is_string($form['csrf_token'] ?? null) || !hash_equals($state['csrf_token'], $form['csrf_token'])) return false;
    $cfg = "USE_SSH=\"".$form['USE_SSH']."\"\nPORTSSH=\"".$form['PORTSSH']."\"\n".
           "USE_TELNET=\"no\"\nPORTTELNET=\"23\"\nUSE_UPNP=\"no\"\n";
    foreach (['/boot/config/ident.cfg' => $cfg, '/var/local/emhttp/var.ini' => $cfg.'csrf_token="'.$state['csrf_token']."\"\n"] as $f => $v) {
        if (file_put_contents($f.'.new',$v) !== strlen($v) || !rename($f.'.new',$f)) return false;
    }
    exec('/usr/local/emhttp/webGui/scripts/update_access >/run/ssh-acceptance/native.log 2>&1', $out, $rc);
    return $rc === 0;
}
while ($conn = stream_socket_accept($socket, -1)) {
    stream_set_timeout($conn, 4);
    $valid = trim((string)fgets($conn,256)) === 'POST /update HTTP/1.1';
    $len = 0;
    for ($i=0;$i<24 && ($line=fgets($conn,1024))!==false;++$i) {
        if ($line==="\r\n") break;
        if (preg_match('/^Content-Length: ([0-9]{1,4})\r\n$/i',$line,$m)) $len=(int)$m[1];
    }
    $body = '';
    while ($valid && $len>0 && $len<=1024 && strlen($body)<$len) {
        $chunk = fread($conn,$len-strlen($body));
        if ($chunk===false || $chunk==='') break;
        $body .= $chunk;
    }
    $ok = $valid && $len>0 && strlen($body)===$len && acceptSSH($body);
    $message = $ok ? '' : 'Private SSH fixture rejected request';
    fwrite($conn,'HTTP/1.1 '.($ok?'200 OK':'400 Bad Request')."\r\nConnection: close\r\n".
        'Content-Length: '.strlen($message)."\r\n\r\n".$message);
    fclose($conn);
}
PHP
php -n "$root/receiver.php" >"$root/receiver.log" 2>&1 &
receiver=$!
for ((n=0; n<50; n++)); do [[ ! -S /var/run/emhttpd.socket ]] || break; sleep .1; done
[[ -S /var/run/emhttpd.socket ]]
stage=agent
state=$root/state
admin() { "$root/agent" --state-dir "$state" "$@"; }
admin token init >/dev/null
admin policy set --only-write-domain network >/dev/null
admin token issue --actions network.ssh.update --targets host --out "$root/operator" >/dev/null
export SSL_CERT_FILE=$root/cert
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj '/CN=private-ssh-test' \
    -addext 'subjectAltName=IP:127.0.0.1' -keyout "$root/tls.key" -out "$SSL_CERT_FILE" >/dev/null 2>&1
endpoint=https://127.0.0.1:19447
start_agent() {
    "$root/agent" --state-dir "$state" --adapters native --listen 127.0.0.1:19447 --tls-cert "$SSL_CERT_FILE" --tls-key "$root/tls.key" >"$root/agent.log" 2>&1 &
    agent_pid=$!
    for ((i=0; i<60; i++)); do
        kill -0 "$agent_pid" "$receiver"
        if [[ $(curl -s --max-time 1 --cacert "$SSL_CERT_FILE" -o /dev/null -w '%{http_code}' "$endpoint/api/v2/openapi.json") == 401 ]]; then return; fi
        sleep 0.5
    done
    return 1
}
cli() { "$root/cli" --json --server "$endpoint" --token-file "$root/operator" "$@"; }
change() {
    local enabled=$1 port=$2
    request=$(cat /proc/sys/kernel/random/uuid)
    cli call network.ssh.update --input "{\"enabled\":$enabled,\"port\":$port}" --request-id "$request" --apply >"$root/receipt" 2>"$root/cli.log"
    jq -e --arg req "$request" '.status=="succeeded" and .request_id==$req and .action=="network.ssh.update" and
        .targets==["host"] and .results[0].status=="succeeded" and (.results[0].evidence.ref|test("^[a-f0-9]{64}$"))' "$root/receipt" >/dev/null
    cli run lookup "$request" >"$root/lookup"
    jq -es '.[0]==.[1]' "$root/lookup" "$root/receipt" >/dev/null
}
absent() { [[ -z $(ss -H -ltnp "sport = :$1") ]]; }
login() {
    local port=$1
    ss -H -ltnp "sport = :$port" | grep -Fq '("sshd",pid='
    [[ $(ssh -F /dev/null -T -p "$port" -i "$root/client" -o IdentitiesOnly=yes -o BatchMode=yes \
        -o UserKnownHostsFile="$root/known_hosts" -o GlobalKnownHostsFile=/dev/null -o HostKeyAlias=private-fixture-host \
        -o StrictHostKeyChecking=yes -o HostKeyAlgorithms=ssh-ed25519 -o ConnectTimeout=4 \
        root@127.0.0.1 'printf ssh-private-authenticated' 2>"$root/login-error") == ssh-private-authenticated ]]
}
config() {
    local mode=$1 port=$2 f
    for f in /var/local/emhttp/var.ini /boot/config/ident.cfg; do
        grep -Fxq "USE_SSH=\"$mode\"" "$f"
        grep -Fxq "PORTSSH=\"$port\"" "$f"
    done
}
start_agent
stage=enable
absent 18222
change true 18222
login 18222
config yes 18222
echo 'PASS non-idempotent enable, sshd-owned listener, pinned host key, successful private key login and durable receipt'
stage=migrate
change true 18223
absent 18222
login 18223
config yes 18223
echo 'PASS port migration, previous socket closed and authenticated command on the new port'
stage=console-recovery
kill "$agent_pid"
wait "$agent_pid" 2>/dev/null || true
absent 19447
restore=/boot/config/plugins/unraid-cli/recovery/restore-ssh.sh
[[ -f $restore && $(stat -f -c %t "$restore") == 1021994 ]]
sh "$restore"
login 18222
absent 18223
config yes 18222
start_agent
cli run lookup "$request" >"$root/recovered-lookup"
jq -es '.[0]==.[1]' "$root/recovered-lookup" "$root/receipt" >/dev/null
echo 'PASS console recovery while Agent was stopped restored both settings, original SSH login and original receipt'
stage=disable
change false 18222
absent 18222
config no 18222
sh "$restore"
login 18222
config yes 18222
change false 18222
absent 18222
echo 'PASS disable closed the listener; on-console recovery re-enabled authenticated SSH'
echo 'SCOPE release emcmd, update_access, rc.sshd, sshd and client; private two-port changePorts receiver replaces proprietary emhttpd'
