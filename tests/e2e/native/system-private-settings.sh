#!/bin/bash
# Exercise settings that write to different services using the installed guest
# binaries and private config mounts. No host crontab or SMTP config is used.
set -eEuo pipefail
trap 'echo "private system settings failed at line $LINENO" >&2' ERR
umask 077
test "${UNRAID_NATIVE_SYSTEM_E2E:-}" = 1
grep -qx 'version="7.4.1"' /etc/unraid-version
grep -q -- '-Unraid$' /proc/sys/kernel/osrelease
lsblk -dno SERIAL | grep -qx DEVBOOT1
lsblk -dno SERIAL | grep -qx DEVDATA1
test -x "$UNRAID_NATIVE_AGENT"
test -x "$UNRAID_NATIVE_CLI"
if [[ ${1:-} != inside ]]; then
  scratch=$(mktemp -d /tmp/unraid-system-settings.XXXXXXXX)
  trap 'rm -rf -- "$scratch"' EXIT
  # Detect any accidental write through the private config mounts.
  inputs=(/boot/config/plugins/dynamix/dynamix.cfg /etc/cron.d/root /etc/ssmtp/ssmtp.conf /etc/php.d/errors-php.ini /etc/rsyslog.conf /boot/config/rsyslog.cfg /boot/config/rsyslog.conf)
  fingerprint() {
    for file in "${inputs[@]}"; do
      if [[ -f $file ]]; then sha256sum "$file"; else echo "absent $file"; fi
    done
  }
  fingerprint >"$scratch/original"
  export outer_mount=$(readlink /proc/self/ns/mnt) outer_net=$(readlink /proc/self/ns/net) scratch
  /usr/bin/unshare --mount --net --pid --fork --mount-proc --propagation private /bin/bash "$0" inside
  fingerprint | cmp -s - "$scratch/original"
  echo 'PASS guest configuration and installed host crontab preserved'
  exit 0
fi
test "$(readlink /proc/self/ns/mnt)" != "$outer_mount"
test "$(readlink /proc/self/ns/net)" != "$outer_net"
test "$$" = 1
test ! -e /boot/config/plugins/unraid-cli/recovery/management/active
ip link set lo up
cd "$scratch"
# rsyslog_config renames /etc/rsyslog.conf and its rc script signals rsyslogd.
# Keep its edits, logs, sockets and PID table inside the test namespace.
mkdir etc-upper etc-work
mount -t overlay overlay -o "lowerdir=/etc,upperdir=$scratch/etc-upper,workdir=$scratch/etc-work" /etc
for dir in /boot/config /root /run /var/log /etc/ssmtp /etc/cron.d; do
  mount -t tmpfs -o mode=0700 tmpfs "$dir"
done
mount -t tmpfs -o mode=0755 tmpfs /dev
mknod -m 0666 /dev/null c 1 3
mknod -m 0666 /dev/zero c 1 5
mknod -m 0666 /dev/random c 1 8
mknod -m 0666 /dev/urandom c 1 9
ln -s /proc/self/fd /dev/fd
mount --bind /dev/null /proc/kmsg
mkdir -p /boot/config/plugins/dynamix
# The guest's syslog helper otherwise loads the kernel log module; this test
# checks local socket ingestion and forwarding, with kernel collection disabled.
sed -i '/^[[:space:]]*\$ModLoad imklog/d' /etc/rsyslog.conf
cfg=/boot/config/plugins/dynamix/dynamix.cfg
cat > "$cfg" <<'CONFIG'
[display]
unit="C"
locale="de_DE"
[notify]
path="/boot/config/plugins/dynamix/notifications"
[ssmtp]
AuthMethod="none"
[unrelated]
keep="present"
CONFIG
agentName="UnraidCliPrivateAgent"
base=/boot/config/plugins/dynamix/notifications
mkdir -p "$base/agents-disabled"
printf '#!/bin/sh\nexit 0\n' > "$base/agents-disabled/$agentName.sh"
actions=system.info.get,system.display.settings.update,system.language.update,system.notifications.agents.update,system.notifications.settings.update,system.smtp.update,system.php.settings.update,system.syslog.settings.update,system.console.settings.update,system.time.settings.update
"$UNRAID_NATIVE_AGENT" --state-dir "$scratch/state" policy set --only-write-domain system >/dev/null
"$UNRAID_NATIVE_AGENT" --state-dir "$scratch/state" token issue --out "$scratch/operator" --actions "$actions" >/dev/null
openssl req -x509 -nodes -newkey rsa:2048 -days 1 -keyout key.pem -out cert.pem -subj /CN=localhost -addext subjectAltName=IP:127.0.0.1 >/dev/null 2>&1
"$UNRAID_NATIVE_AGENT" --adapters native --state-dir "$scratch/state" --tls-cert "$scratch/cert.pem" --tls-key "$scratch/key.pem" --listen 127.0.0.1:19445 >agent.log 2>&1 &
pid=$!
trap 'kill "$pid" 2>/dev/null || true; wait "$pid" 2>/dev/null || true' EXIT
for i in {1..50}; do ss -Hlnpt sport = :19445 | grep -qF "pid=$pid," && break; sleep .1; done
ss -Hlnpt sport = :19445 | grep '127.0.0.1:19445' | grep -qF "pid=$pid,"
export SSL_CERT_FILE="$scratch/cert.pem"
cli=("$UNRAID_NATIVE_CLI" --json --server https://127.0.0.1:19445 --token-file "$scratch/operator")
apply() {
  local action=$1 input=$2
  "${cli[@]}" call "$action" --input "$input" --apply >receipt 2>request
  php -r '$r=json_decode(file_get_contents("receipt"),true); exit(($r["status"]??"")==="succeeded" && ($r["id"]??"")!=="" && ($r["action"]??"")===$argv[1] && ($r["targets"]??[])===["host"] && ($r["results"][0]["evidence"]["ref"]??"")!=="" && trim(file_get_contents("request"))===$r["request_id"] ? 0:1);' -- "$action"
}
setting() { php -r '$cfg=parse_ini_file($argv[1],true,INI_SCANNER_RAW); exit(($cfg[$argv[2]][$argv[3]]??null)===$argv[4]?0:1);' -- "$cfg" "$@"; }

"${cli[@]}" call system.info.get --input '{"target":"host"}' >hostinfo
php -r '$r=json_decode(file_get_contents("hostinfo"),true); exit($r["hostname"]===gethostname() && $r["unraid_version"]==="7.4.1" && $r["uptime_seconds"]>=0 ? 0:1);'
echo 'PASS local system.info.get with the official API unreachable in the private network'
apply system.display.settings.update '{"unit":"F"}'
setting display unit F
apply system.language.update '{"locale":""}'
setting display locale ''
echo 'PASS display and default language in the guest configuration'
apply system.notifications.agents.update "{\"agent\":\"$agentName\",\"enabled\":\"yes\"}"
test -f "$base/agents/$agentName.sh"
test ! -e "$base/agents-disabled/$agentName.sh"
apply system.notifications.agents.update "{\"agent\":\"$agentName\",\"enabled\":\"no\"}"
test -f "$base/agents-disabled/$agentName.sh"
test ! -e "$base/agents/$agentName.sh"
echo 'PASS native enable and disable of a test-owned notification agent'
apply system.notifications.settings.update '{"status":"20 0 * * *"}'
setting notify status '20 0 * * *'
cron='20 0 * * * /usr/local/emhttp/plugins/dynamix/scripts/statuscheck'
grep -Fq "$cron" /boot/config/plugins/dynamix/status-check.cron
grep -Fq "$cron" /etc/cron.d/root
apply system.notifications.settings.update '{"status":""}'
test ! -f /boot/config/plugins/dynamix/status-check.cron
if [[ -f /etc/cron.d/root ]] && grep -Fq "$cron" /etc/cron.d/root; then exit 1; fi
echo 'PASS notification schedule installed and removed by native cron helper'
apply system.smtp.update '{"server":"localhost","port":"2626","AuthMethod":"none","UseTLS":"NO"}'
grep -Fxq 'Mailhub=localhost:2626' /etc/ssmtp/ssmtp.conf
grep -Fxq 'UseTLS=NO' /etc/ssmtp/ssmtp.conf
setting ssmtp port 2626
setting unrelated keep present
echo 'PASS generated SMTP settings and unrelated value preserved'

# The clock remains under the guest's own management. Only the private PTP
# settings and the service's disabled state are exercised here.
apply system.time.settings.update '{"PTP_SYNC":"no","PTP_MODE":"unicast","PTP_CLOCK":"software"}'
setting PTP SYNC no
setting PTP MODE unicast
if /etc/rc.d/rc.ptpd status >ptp-status; then exit 1; fi
grep -Fq 'is not running' ptp-status
echo 'PASS private PTP configuration and disabled service state'
apply system.console.settings.update '{"persist_bash_history":"1"}'
test "$(readlink /root/.bash_history)" = /boot/config/history/bash_history
test -f /boot/config/history/bash_history
apply system.console.settings.update '{"persist_bash_history":"0"}'
test -f /root/.bash_history
test ! -L /root/.bash_history
test ! -e /boot/config/history/bash_history
echo 'PASS private console history enable and disable'
apply system.syslog.settings.update '{"remote_server":"127.0.0.1","remote_port":"13514","remote_protocol":"udp"}'
grep -Fxq '*.* @127.0.0.1:13514' /etc/rsyslog.conf
/etc/rc.d/rc.rsyslogd status | grep -q 'currently running'
marker="system-acceptance-$$-$(date +%s)"
php -r '$s=stream_socket_server("udp://127.0.0.1:13514",$errno,$error,STREAM_SERVER_BIND); if (!$s) exit(1); touch("receiver-ready"); stream_set_timeout($s,4); while (($line=stream_socket_recvfrom($s,65535))!==false && $line!=="") if (str_contains($line,$argv[1])) exit(0); exit(1);' -- "$marker" &
receiver=$!
for i in {1..50}; do [[ -f receiver-ready ]] && break; sleep .1; done
test -f receiver-ready
logger -t unraid-cli-acceptance -- "$marker"
wait "$receiver"
echo 'PASS private rsyslogd forwarded the probe over loopback UDP'
# A real FPM worker serves a one-line test file before and after its reload.
# The socket, pidfile and PHP configuration belong to this namespace.
mkdir web-upper web-work
mount -t overlay overlay -o "lowerdir=/usr/local/emhttp,upperdir=$scratch/web-upper,workdir=$scratch/web-work" /usr/local/emhttp
mkdir -p /etc/php.d
echo 'display_errors=0' > /etc/php.d/errors-php.ini
/etc/rc.d/rc.php-fpm start >/dev/null
test -S /run/php-fpm.sock
printf '%s\n' '<?php echo "fixture-setting=".((int)ini_get("display_errors"));' > /usr/local/emhttp/unraid-cli-acceptance-probe.php
cat > fcgi.php <<'PHP'
<?php
$s=stream_socket_client("unix:///run/php-fpm.sock",$errno,$error,2);
if (!$s) exit(1);
stream_set_timeout($s,2);
function send_record($s,$type,$data) {
  fwrite($s,pack("CCnnCC",1,$type,1,strlen($data),0,0).$data);
}
send_record($s,1,pack("nCxxxxx",1,0));
$params="";
foreach (["SCRIPT_FILENAME"=>$argv[1],"REQUEST_METHOD"=>"GET","SCRIPT_NAME"=>"/unraid-cli-acceptance-probe.php","DOCUMENT_ROOT"=>"/usr/local/emhttp","SERVER_PROTOCOL"=>"HTTP/1.1"] as $k=>$v) {
  if(strlen($k)>127 || strlen($v)>127) exit(1);
  $params.=chr(strlen($k)).chr(strlen($v)).$k.$v;
}
send_record($s,4,$params); send_record($s,4,""); send_record($s,5,"");
while (!feof($s)) {
  $header=fread($s,8); if(strlen($header)!==8) break;
  $r=unpack("Cversion/Ctype/nrequest/nlength/Cpad/Creserved",$header);
  $remaining=$r["length"]+$r["pad"]; $data="";
  while(strlen($data)<$remaining) {
    $b=fread($s,$remaining-strlen($data)); if($b==="" || $b===false) exit(1);
    $data.=$b;
  }
  if($r["type"]===6 && str_contains(substr($data,0,$r["length"]),"fixture-setting=".$argv[2])) exit(0);
  if($r["type"]===6 && preg_match("/(Status: [0-9]{3}|File not found|Access denied|fixture-setting=[0-9]+)/",$data,$m)) fwrite(STDERR,$m[1]."\n");
  if($r["type"]===3) break;
}
exit(1);
PHP
php fcgi.php /usr/local/emhttp/unraid-cli-acceptance-probe.php 0
apply system.php.settings.update '{"display_errors":"1"}'
for i in {1..60}; do php fcgi.php /usr/local/emhttp/unraid-cli-acceptance-probe.php 1 2>/dev/null && break; sleep .1; done
php fcgi.php /usr/local/emhttp/unraid-cli-acceptance-probe.php 1
echo 'PASS private PHP-FPM worker served the changed setting after reload'
