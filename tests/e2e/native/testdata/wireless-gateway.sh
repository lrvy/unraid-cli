#!/bin/bash
# A child of the isolated 7.4.1 hwsim fixture. Run once with an independently
# associated WPA2 station, then with a live open AP and a disconnected station.
set +x
set -Eeuo pipefail
umask 077
phase=${1:-missing}
stage=prerequisites
trap 'printf "FAIL wireless gateway phase=%s stage=%s line=%d\n" "$phase" "$stage" "$LINENO" >&2' ERR
[[ $phase == open || $phase == protected-associated || $phase == protected-refusal ]]
if [[ $# == 1 ]]; then
    exec unshare --mount --propagation private -- /bin/bash "$(readlink -f "$0")" "$phase" --private-mount
fi
[[ $# == 2 && $2 == --private-mount && $EUID == 0 && $(uname -r) == *-Unraid ]]
grep -Fqx 'version="7.4.1"' /etc/unraid-version
[[ $(findmnt -n -o PROPAGATION --target /) == private ]]
[[ $(readlink -f /sys/class/net/wlan0/phy80211/device) == */mac80211_hwsim/* ]]
# bonding_masters is a sysfs control file. Enumerate registered netdevs;
# only inactive stock fallback tunnels or this virtual radio monitor may
# accompany the station and loopback.
links=$(ip -j address show)
jq -e 'type=="array" and any(.[]; .ifname=="lo") and any(.[]; .ifname=="wlan0")' <<<"$links" >/dev/null
while IFS= read -r dev; do
    case "$dev" in
    lo|wlan0) continue ;;
    tunl0|ip6tnl0|sit0) ;;
    *)
        [[ $dev =~ ^hwsim[0-9]+$ && $(cat "/sys/class/net/$dev/type") == 803 ]]
        [[ $(readlink -f "/sys/class/net/$dev") == /sys/devices/virtual/* && ! -e /sys/class/net/$dev/phy80211 ]]
        ;;
    esac
    jq -e --arg dev "$dev" '.[] | select(.ifname==$dev) | (.flags|index("UP")==null) and (.addr_info|length)==0' <<<"$links" >/dev/null
done < <(jq -r '.[].ifname' <<<"$links")
[[ -z $(ip -4 route show default) && -z $(ip -6 route show default) ]]
phys=(/sys/class/ieee80211/phy*)
[[ ${#phys[@]} == 1 && -d ${phys[0]} ]]
[[ $HWSIM_SSID =~ ^[a-zA-Z0-9_\ -]{1,32}$ && $HWSIM_BSSID =~ ^([[:xdigit:]]{2}:){5}[[:xdigit:]]{2}$ ]]
if [[ $phase == protected-associated ]]; then
    [[ -f $HWSIM_PASSPHRASE_FILE && ! -L $HWSIM_PASSPHRASE_FILE ]]
    [[ $(stat -c '%u %a' "$HWSIM_PASSPHRASE_FILE") =~ ^0\ (400|600)$ ]]
fi

stage=stock-files
printf '%s  %s\n' \
  408da29af54e9f76ec15432c5c08245d6bd7431558cdcc27ed0f188a3e6c05ff /usr/local/etc/rc.d/rc.wireless \
  f0e2180058f07943452adf37dccbcaaf5c1e00004255b5a8098d7db00dae6612 /usr/local/emhttp/webGui/scripts/wireless \
  124cde1c6d256ec2ae62c4de6e00d5a4aa5f7ae9cce67e79ffb74882fc9fe458 /usr/local/emhttp/webGui/scripts/open_ssl \
  | sha256sum -c --status
agent=${TEST_AGENT:-/opt/unraid-cli/agent}
client=${TEST_CLI:-/opt/unraid-cli/cli}
[[ -x $agent && -x $client ]]
tmp=$(mktemp -d /tmp/wireless-gateway.XXXXXXXX)
pid=
cleanup() {
    local rc=$?
    trap - EXIT ERR
    set +e
    if [[ -n $pid ]]; then kill "$pid" 2>/dev/null; wait "$pid" 2>/dev/null; fi
    if [[ $phase == open ]]; then
        if [[ -S /run/wpa_supplicant/wlan0 ]]; then
            wpa_cli -p /run/wpa_supplicant -i wlan0 terminate >/dev/null 2>&1
        fi
        if ip link show dev shim-wlan0 >/dev/null 2>&1; then ip link del dev shim-wlan0; fi
        ip link set dev wlan0 down
    fi
    rm -rf -- "$tmp"
    exit "$rc"
}
trap cleanup EXIT
stage=private-config
# rc.wireless regenerates /etc/wpa_supplicant.conf, rc.ssl.input and resolver
# settings. Copy the packaged /etc tree before mounting it in this process.
cp -a /etc "$tmp/etc"
# Stock rc.S links /etc/rc.d to /usr/local/etc/rc.d. The appliance uses a
# minimal init and read-only /usr. Give the unmodified release scripts a
# private writable directory for open_ssl's rc.ssl.input.
if [[ -e $tmp/etc/rc.d || -L $tmp/etc/rc.d ]]; then mv "$tmp/etc/rc.d" "$tmp/original-rc.d"; fi
cp -a /usr/local/etc/rc.d "$tmp/etc/rc.d"
mount --bind "$tmp/etc" /etc
cmp -s /usr/local/etc/rc.d/rc.wireless /etc/rc.d/rc.wireless
for dir in /boot /var/local/emhttp /var/spool; do
    mkdir -p "$dir"
    mount -t tmpfs -o mode=0755,nosuid,nodev tmpfs "$dir"
done
mkdir -p /boot/config/plugins /var/spool/atjobs /var/spool/atspool
mkdir -p /var/local/emhttp
[[ $(stat -f -c %t /boot/config) == 1021994 && $(stat -f -c %t /var/local/emhttp) == 1021994 ]]
cfg=/boot/config/wireless.cfg
ini=/var/local/emhttp/wireless.ini
recovery=/boot/config/plugins/unraid-cli/recovery/restore-wireless.sh
iw=/usr/sbin/iw
wpa=/usr/sbin/wpa_cli

stage=agent
admin() { "$agent" --state-dir "$tmp/state" "$@"; }
admin token init >/dev/null
admin policy set --only-write-domain network >/dev/null
admin token issue --actions network.wireless.update --targets interface:wlan0 --out "$tmp/operator" >/dev/null
export SSL_CERT_FILE=$tmp/ca.pem
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj '/CN=wireless-test' \
    -addext 'subjectAltName=IP:127.0.0.1' -keyout "$tmp/key.pem" -out "$SSL_CERT_FILE" >/dev/null 2>&1
endpoint=https://127.0.0.1:19479
unset HTTP_PROXY HTTPS_PROXY ALL_PROXY http_proxy https_proxy all_proxy
export NO_PROXY=127.0.0.1 no_proxy=127.0.0.1
ip link set lo up
"$agent" --adapters native --state-dir "$tmp/state" --listen 127.0.0.1:19479 \
    --tls-cert "$SSL_CERT_FILE" --tls-key "$tmp/key.pem" >"$tmp/agent.log" 2>&1 &
pid=$!
cli() { "$client" --json --server "$endpoint" --token-file "$tmp/operator" "$@"; }
for n in {1..100}; do
    if [[ $(curl -s --cacert "$SSL_CERT_FILE" -o /dev/null -w '%{http_code}' "$endpoint/api/v2/openapi.json") == 401 ]]; then break; fi
    kill -0 "$pid"; sleep .1
done

# Prepare a boot profile in native INI format. In the already-connected case,
# seed the native runtime record with the same encrypted profile, then prove
# kernel and supplicant state separately. PHP reads the fixture passphrase from
# its owner-only file. Cleartext is never placed in command args or output.
seed() {
    local kind=$1 mode=$2
    if [[ $kind == protected ]]; then
        /usr/local/emhttp/webGui/scripts/open_ssl load >"$tmp/ssl.log" 2>&1
    fi
    php -r 'exit(extension_loaded("openssl") ? 0 : 1);'
    HWSIM_PROFILE_KIND=$kind HWSIM_PROFILE_MODE=$mode php -d display_errors=0 -d log_errors=0 \
        >"$tmp/seed.log" 2>&1 <<'PHP'
<?php
umask(0077);
$ssid = getenv("HWSIM_SSID");
$mode = getenv("HWSIM_PROFILE_MODE");
$block = "SECURITY=\"open\"\n";
if (getenv("HWSIM_PROFILE_KIND") === "protected") {
    $ssl = parse_ini_file("/etc/rc.d/rc.ssl.input", false, INI_SCANNER_RAW);
    $secret = ($mode === "yes") ? file_get_contents(getenv("HWSIM_PASSPHRASE_FILE")) : bin2hex(random_bytes(16));
    if (!is_string($secret) || strlen($secret) < 8 || strlen($secret) > 63 || $ssl["cipher"] !== "aes-256-cbc") exit(1);
    $encrypted = openssl_encrypt($secret, $ssl["cipher"], $ssl["key"], 0, $ssl["iv"]);
    if ($encrypted === false || openssl_decrypt($encrypted, $ssl["cipher"], $ssl["key"], 0, $ssl["iv"]) !== $secret) exit(1);
    unset($secret);
    $block = "SECURITY=\"PSK\"\nPASSWORD=\"$encrypted\"\n";
}
$block .= "DHCP4=\"no\"\nDNS4=\"no\"\nIP4=\"192.0.2.2\"\nMASK4=\"30\"\n";
$boot = "[wlan0]\nWIFI=\"$mode\"\nREGION=\"\"\nREGION_XX=\"\"\n[$ssid]\nGROUP=\"active\"\n$block";
if (file_put_contents("/boot/config/wireless.cfg", $boot) !== strlen($boot)) exit(1);
if ($mode === "yes") {
    $runtime = "PORT=\"wlan0\"\nSSID=\"$ssid\"\n$block";
    if (file_put_contents("/var/local/emhttp/wireless.ini", $runtime) !== strlen($runtime)) exit(1);
}
PHP
}
associated() {
    "$iw" dev wlan0 link >"$tmp/link"
    awk -v b="$HWSIM_BSSID" -v s="$HWSIM_SSID" '
      $1=="Connected" && $2=="to" && tolower($3)==tolower(b) {ap=1}
      /^[ \t]*SSID: / {sub(/^[ \t]*SSID: /,""); if($0==s) ssid=1}
      END {exit !(ap && ssid)}' "$tmp/link"
}
disconnected() { [[ $("$iw" dev wlan0 link) == 'Not connected.' ]]; }
apply() {
    local enabled=$1 expected=$2 req plan input action=network.wireless.update
    req=$(cat /proc/sys/kernel/random/uuid)
    input=$(jq -cn --argjson en "$enabled" --arg ssid "$HWSIM_SSID" \
        '{target:"wlan0",enabled:$en,region:"keep"} + (if $en then {ssid:$ssid} else {} end)')
    cli plan "$action" --input "$input" >"$tmp/plan" 2>"$tmp/cli.log"
    plan=$(jq -er --arg a "$action" 'select(.action==$a and .targets==["interface:wlan0"] and .backend=="local" and (.native_version|length)>0) | .id' "$tmp/plan")
    cli call "$action" --input "$input" --apply --plan "$plan" --request-id "$req" >"$tmp/receipt" 2>"$tmp/cli.log" || [[ $expected == failed ]]
    jq -e --arg status "$expected" --arg req "$req" --arg a "$action" \
        '.status==$status and .request_id==$req and .action==$a and .targets==["interface:wlan0"] and
         (.results|length)==1 and .results[0].target=="interface:wlan0" and .results[0].status==$status' "$tmp/receipt" >/dev/null
    if [[ $expected == succeeded ]]; then
        local saved ref enabled_value
        saved=$(sha256sum "$cfg" | cut -d' ' -f1)
        enabled_value=no; [[ $enabled == false ]] || enabled_value=yes
        ref=$(jq -er '.results[0].evidence.ref' "$tmp/receipt")
        [[ $ref =~ ^wifi:$saved:enabled=$enabled_value:region=(00|[A-Z]{2}):associated=$enabled$ ]]
    fi
    cli run lookup "$req" >"$tmp/lookup" 2>"$tmp/cli.log"
    cli call "$action" --input "$input" --apply --plan "$plan" --request-id "$req" >"$tmp/replay" 2>"$tmp/cli.log" || [[ $expected == failed ]]
    jq -es '.[0]==.[1] and .[1]==.[2]' "$tmp/receipt" "$tmp/lookup" "$tmp/replay" >/dev/null
    printf 'PASS wireless %s %s request=%s lookup-and-replay\n' "$stage" "$expected" "$req"
}
refusal() {
    stage=protected-refusal
    disconnected
    [[ ! -e $ini ]]
    seed protected no
    local saved restore=absent
    saved=$(sha256sum "$cfg")
    [[ ! -e $recovery ]] || restore=$(sha256sum "$recovery")
    apply true failed
    disconnected
    [[ ! -e $ini && $(sha256sum "$cfg") == "$saved" ]]
    if [[ $restore == absent ]]; then [[ ! -e $recovery ]]; else [[ $(sha256sum "$recovery") == "$restore" ]]; fi
}

case $phase in
protected-associated)
    stage=protected-associated
    associated
    [[ -S /run/wpa_supplicant/wlan0 ]]
    "$wpa" -p /run/wpa_supplicant -i wlan0 status >"$tmp/status"
    grep -Fqx 'wpa_state=COMPLETED' "$tmp/status"
    grep -Fqx 'key_mgmt=WPA2-PSK' "$tmp/status"
    grep -Fixq "bssid=$HWSIM_BSSID" "$tmp/status"
    seed protected yes
    before=$(sha256sum "$cfg" "$ini")
    apply true succeeded
    associated
    [[ $(sha256sum "$cfg" "$ini") == "$before" && ! -e $recovery ]]
    ;;
open)
    stage=open-enable
    disconnected
    [[ ! -e /run/wpa_supplicant/wlan0 ]]
    seed open no
    apply true succeeded
    associated
    grep -Fqx 'WIFI="yes"' "$cfg"
    grep -Fqx "SSID=\"$HWSIM_SSID\"" "$ini"
    # Association can complete before the stock asynchronous join script has
    # applied its static IPv4 address. Allow its carrier polling to finish.
    for n in {1..60}; do
        if ip -4 -o addr show dev wlan0 | grep -Fq '192.0.2.2/30'; then break; fi
        sleep .25
    done
    ip -4 -o addr show dev wlan0 | grep -Fq '192.0.2.2/30'
    ping -I wlan0 -c 2 -W 2 192.0.2.1 >/dev/null
    [[ -s $recovery ]]
    stage=open-disable
    apply false succeeded
    disconnected
    grep -Fqx 'WIFI="no"' "$cfg"
    [[ ! -e $ini ]]
    refusal
    ;;
protected-refusal) refusal ;;
esac
printf 'WIRELESS_GATEWAY_PASS phase=%s\n' "$phase"
