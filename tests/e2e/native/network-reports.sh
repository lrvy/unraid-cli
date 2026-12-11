#!/bin/bash
# Observe the installed guest's network and running services. Run from /tmp.
# The Agent shares the real network namespace. All settings writers exercised
# by the no-change service checks are blocked inside a private mount namespace.
set +x
set -euo pipefail
umask 077
trap 'echo "network report assertion failed at line $LINENO" >&2' ERR
: "${TEST_BOOT_DISK:?}" "${TEST_BOOT_SERIAL:?}" "${TEST_AGENT:?}" "${TEST_CLI:?}"
[[ $EUID = 0 && -b $TEST_BOOT_DISK && $(uname -r) = *-Unraid ]]
[[ $(lsblk -dno SERIAL "$TEST_BOOT_DISK" | xargs) = "$TEST_BOOT_SERIAL" && "$TEST_BOOT_SERIAL" = DEVBOOT1 ]]
lsblk -dno SERIAL | grep -qx DEVDATA1
grep -qx 'version="7.4.1"' /etc/unraid-version

if [[ ${1:-} != inner ]]; then
    export TEST_PARENT_MNT="$(readlink /proc/self/ns/mnt)"
    exec unshare --mount --propagation private bash "$0" inner
fi
[[ $(readlink /proc/self/ns/mnt) != "${TEST_PARENT_MNT:?}" ]]
mount --bind /boot /boot
mount -o remount,bind,ro /boot
# Stacked mounts can make findmnt print both the original and the top view.
[[ $(awk '$5=="/boot"{top=$6} END{print top}' /proc/self/mountinfo) == ro,* ]]
[[ ! -e /boot/config/plugins/unraid-cli/recovery/management/active ]]
[[ -z $(ss -H -ltn 'sport = :19447') ]]
work=$(mktemp -d /tmp/unraid-network-reports.XXXXXX)
pid=
cleanup() {
    if [[ -n $pid ]]; then kill "$pid" 2>/dev/null || :; wait "$pid" 2>/dev/null || :; fi
    rm -rf -- "$work"
}
trap cleanup EXIT
cat > "$work/blocked" <<GATE
#!/bin/sh
touch "$work/attempted"
exit 91
GATE
chmod 700 "$work/blocked"
for f in /usr/local/sbin/emcmd /usr/local/emhttp/webGui/scripts/ftpusers /usr/local/emhttp/plugins/dynamix/scripts/nfsSettings; do
    mount --bind "$work/blocked" "$(readlink -f "$f")"
done
grant=network.interfaces.get,network.routes.get,network.settings.get,network.interface_rules.get,network.routing_rule.add,network.smb.service.update,network.nfs.service.update,network.ftp.service.update,network.management_access.update,network.ssh.update,network.wireless.update,network.wireguard.tunnel.create,network.network_extra.update,network.outgoing_proxy.update,network.interface.update,network.smb.ad.join
state="$work/state"
"$TEST_AGENT" --state-dir "$state" token init >/dev/null
"$TEST_AGENT" --state-dir "$state" policy set --only-write-domain network >/dev/null
"$TEST_AGENT" --state-dir "$state" token issue --actions "$grant" --out "$work/token" >/dev/null
"$TEST_AGENT" --adapters native --state-dir "$state" --listen 127.0.0.1:19447 >"$work/agent.log" 2>&1 &
pid=$!
for i in {1..60}; do
    if ss -H -ltnp 'sport = :19447' | grep -Fq "pid=$pid,"; then break; fi
    sleep .1
done
ss -H -ltnp 'sport = :19447' | grep -Fq "pid=$pid,"
cli() { "$TEST_CLI" --server http://127.0.0.1:19447 --token-file "$work/token" --json "$@"; }
printf 'Authorization: Bearer %s\n' "$(<"$work/token")" >"$work/header"
post() {
    curl --noproxy '*' -sS -o "$work/response" -w '%{http_code}' -H "@$work/header" -H 'Content-Type: application/json' -d "$2" "http://127.0.0.1:19447/api/v2/workflows/$1"
}
cli call network.interfaces.get >"$work/interfaces"
shape='map({ifindex,ifname,mtu,addresses: ([.addr_info[]?|{family,local,prefixlen}]|sort_by(.family,.local))})|sort_by(.ifindex)'
diff <(jq -S ".items|$shape" "$work/interfaces") <(ip -j address | jq -S "$shape")
cli call network.routes.get >"$work/routes"
shape='map({dst,dev,gateway,metric,table,protocol,type})|sort_by(tostring)'
diff <(jq -S ".items|$shape" "$work/routes") <({ ip -j -4 route show table all; ip -j -6 route show table all; } | jq -sS "add|$shape")
cli call network.settings.get >"$work/settings"
php -r '
$s = json_decode(file_get_contents($argv[1]),true)["values"];
$c = parse_ini_file("/boot/config/ident.cfg", false, INI_SCANNER_RAW);
if (($s["hostname"]??null)!==$c["NAME"] || ($s["domain"]??null)!==($c["LOCAL_TLD"]??null)) exit(1);
$r=[];foreach (file("/etc/resolv.conf") as $line) if (preg_match("/^\\s*nameserver\\s+(\\S+)/",$line,$m)) $r[]=$m[1];
$v=[];foreach($s as $k=>$val) if (str_starts_with($k,"resolver.")) $v[(int)substr($k,9)]=$val;
ksort($v);if (array_values($v)!==$r) exit(1);
' "$work/settings"
printf 'network reads match kernel and settings: interfaces=%s routes=%s fields=%s\n' "$(jq '.items|length' "$work/interfaces")" "$(jq '.items|length' "$work/routes")" "$(jq '.values|length' "$work/settings")"

# These are observations and unchanged requests for the stock lab profile.
# Refuse a different fixture to avoid an unexpected attempt to change service state.
php -r '$v=parse_ini_file("/var/local/emhttp/var.ini",false,INI_SCANNER_RAW); exit(($v["fsState"]??"")==="Stopped" && ($v["shareSMBEnabled"]??"")==="yes" && ($v["shareNFSEnabled"]??"")==="no" ? 0:1);'
ss -H -ltnp 'sport = :445' | grep -q '"smbd",'
[[ -z $(ss -H -ltn 'sport = :2049') && -z $(ss -H -ltn 'sport = :21') ]]
for spec in 'smb {"shareSMBEnabled":"yes"}' 'nfs {"shareNFSEnabled":"no"}' 'ftp {"enabled":"no"}'; do
    service=${spec%% *}
    input=${spec#* }
    cli call "network.$service.service.update" --apply --input "$input" >"$work/result" 2>"$work/request"
    jq -e '.status == "succeeded" and (.results[0].evidence.ref|startswith("service-config:"))' "$work/result" >/dev/null
    [[ ! -e $work/attempted ]]
    printf '%s unchanged native configuration and service observation verified\n' "$service"
done
http=$(curl --noproxy '*' -s -o /dev/null -w '%{http_code}' --max-time 3 http://127.0.0.1/)
[[ $http = 302 ]]
ss -H -ltnp 'sport = :80' | grep -q '"nginx",'
ss -H -ltnp 'sport = :22' | grep -q '"sshd",'
cli plan network.management_access.update --input '{"PORT":"80","public_origin":"http://127.0.0.1:38080"}' | jq -e '.id and .versions.host' >/dev/null
cli plan network.ssh.update --input '{"enabled":true,"port":22}' | jq -e '.id and .versions.host' >/dev/null
cli call network.ssh.update --apply --input '{"enabled":true,"port":22}' >"$work/result" 2>"$work/request"
jq -e '.status=="succeeded" and (.results[0].evidence.ref|length>0)' "$work/result" >/dev/null
[[ ! -e $work/attempted ]]
printf 'WebUI HTTP %s, nginx and sshd sockets, management plan and unchanged SSH banner checked\n' "$http"
[[ $(post network.routing_rule/plans '{"action":"network.routing_rule.add","input":{"target":"127.0.0.1/32","interface":"lo","metric":18}}') = 409 ]]
jq -e '.code=="management_route"' "$work/response" >/dev/null
if [[ ! -d /sys/class/net/wlan0/wireless ]]; then
    [[ $(post network.wireless/plans '{"action":"network.wireless.update","input":{"target":"wlan0","enabled":true}}') = 422 ]]
    jq -e '.code=="capability_unavailable" and (.missing|index("wlan0")!=null)' "$work/response" >/dev/null
    echo 'absent physical Wi-Fi rejected'
fi
if [[ ! -f /boot/config/network-rules.cfg ]]; then
    [[ $(post network.interface_rules/actions/get '{"input":{}}') = 422 ]]
    jq -e '.code=="capability_unavailable" and (.missing|index("network_rules")!=null)' "$work/response" >/dev/null
    echo 'absent NIC rule file rejected'
fi
cli plan network.network_extra.update --input '{"include":[],"exclude":[]}' | jq -e '.id and .versions.host' >/dev/null
cli plan network.outgoing_proxy.update --input '{"slot":0,"active":"0"}' | jq -e '.id and .versions.host' >/dev/null
[[ ! -e /sys/class/net/eth9999 ]]
[[ $(post network.interface/plans '{"action":"network.interface.update","input":{"target":"eth9999","mtu":1500,"confirm":true}}') = 502 ]]
jq -e '.code=="backend"' "$work/response" >/dev/null
if grep -qx 'joinStatus="Not joined"' /var/local/emhttp/var.ini; then
    [[ $(post network.smb.ad/plans '{"action":"network.smb.ad.join","input":{"realm":"example.invalid","account":"fixture","credential_ref":"11111111-2222-4333-8444-555555555555"}}') = 502 ]]
    jq -e '.code=="backend"' "$work/response" >/dev/null
    echo 'unconfigured AD realm refused during preflight'
fi
echo 'service binding and outgoing proxy plans inspected; absent Ethernet device rejected'
printf 'active management route denied; no native service writer invoked\n'
