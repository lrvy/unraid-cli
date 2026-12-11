#!/bin/bash
# Installed-guest acceptance. Requires an exclusive CLOCK_REALTIME/emcmd window,
# the scoped HTTPS Agent used by system-timezone.sh, and the Linux test binary
# built from testdata/clock-ntp-peer.go. Both peers use a disposable veth.
set -Eeuo pipefail
umask 077
export LC_ALL=C
: "${UNRAID_NATIVE_CLI:?}" "${UNRAID_NATIVE_TOKEN_FILE:?}" "${SSL_CERT_FILE:?}" "${UNRAID_NATIVE_NTP_PEER:?}"
[[ ${UNRAID_NATIVE_SYSTEM_E2E:-} == 1 && ${UNRAID_NATIVE_SYNC_WINDOW:-} == granted && $EUID == 0 ]]
[[ ${UNRAID_NATIVE_URL:-} == https://127.0.0.1:19445 ]]
[[ $(cat /etc/unraid-version) == 'version="7.4.1"' && $(findmnt -no SOURCE -T /boot) == flash/boot ]]
[[ $(lsblk -dnro SERIAL /dev/nvme0n1) == DEVBOOT1 && $(lsblk -dnro SERIAL /dev/sda) == DEVDATA1 ]]
var=/var/local/emhttp/var.ini
cfg=/boot/config/plugins/dynamix/dynamix.cfg
ident=/boot/config/ident.cfg
grep -qx 'mdState="STOPPED"' "$var"
grep -qx 'fsState="Stopped"' "$var"
grep -qx 'USE_NTP="yes"' "$var"
[[ -f $ident && ! -L $ident && -f $cfg && ! -L $cfg ]]
[[ -x $UNRAID_NATIVE_CLI && -x $UNRAID_NATIVE_NTP_PEER ]]
# rc.library.source recognizes eth<digits>. Both interfaces here are test-owned.
client=eth9741
master=ptp9741
ns=unraid-cli-clock-9741
host=198.18.245.1
peer=198.18.245.2
for dev in "$client" "$master"; do [[ ! -e /sys/class/net/$dev ]]; done
[[ ! -e /run/netns/$ns && -z $(ip -4 route show match "$peer/32" | awk '$1!="default"') ]]
/etc/rc.d/rc.ntpd status | grep -q 'is currently running'
if pgrep -x ptp4l >/dev/null || pgrep -x phc2sys >/dev/null; then echo 'An existing PTP clock owner is active' >&2; exit 1; fi
[[ "$(findmnt -no SOURCE -T /var/tmp/unraid-cli-build)" == flash/cli-test-build ]]
d=$(mktemp -d /var/tmp/unraid-cli-build/clock-peers.XXXXXXXX)
cd "$d"
trap 'cd /; rm -rf -- "$d"' EXIT
action=system.time.settings.update
cli=("$UNRAID_NATIVE_CLI" --server "$UNRAID_NATIVE_URL" --token-file "$UNRAID_NATIVE_TOKEN_FILE" --json)
boot=$(cat /proc/sys/kernel/random/boot_id)
"$UNRAID_NATIVE_NTP_PEER" inspect > kernel-before.json
cat kernel-before.json
stamp() { "$UNRAID_NATIVE_NTP_PEER" inspect | jq -er '.utc_minus_raw_ns/1000000|floor'; }
baseline=$(jq -er '.utc_minus_raw_ns/1000000|floor' kernel-before.json)
trajectory() {
    [[ $(cat /proc/sys/kernel/random/boot_id) == "$boot" ]] || return 1
    local delta=$(( $(stamp) - baseline ))
    (( delta >= -250 && delta <= 250 ))
}
setting() { php -r '$a=parse_ini_file($argv[1],true,INI_SCANNER_RAW);echo $a[$argv[2]][$argv[3]]??"";' -- "$cfg" "$1" "$2"; }
[[ $(setting PTP SYNC) != yes ]]
config_files=("$ident" "$cfg" /etc/ptp4l.conf /etc/ntp.conf /etc/ntp.conf.orig /boot/config/drift /var/lib/ntp/drift)
# rc.ntpd appends the requested server to the distribution template. Reject an
# independently configured source or local time broadcast in that template.
[[ -f /etc/ntp.conf.orig ]]
awk '$1 ~ /^(server|pool|peer|manycastclient|broadcastclient|multicastclient|broadcast)$/ && !($1=="server"&&$2=="127.127.1.0"){bad=1}END{exit bad}' /etc/ntp.conf.orig
for i in "${!config_files[@]}"; do
    path=${config_files[i]}
    [[ ! -L $path ]]
    if [[ -e $path ]]; then [[ -f $path ]]; cp -p -- "$path" "original.$i"; fi
done
# Complete the native DateTime form with original values when returning ownership.
php -r '
$v=parse_ini_file($argv[1],false,INI_SCANNER_RAW); $d=parse_ini_file($argv[2],true,INI_SCANNER_RAW);
if(($v["USE_NTP"]??"")!=="yes")exit(1);
$a=["USE_NTP"=>"yes","NTP_POLL"=>$d["NTP"]["POLL"]??"","PTP_SYNC"=>"no"];
foreach (range(1,4) as $i)$a["NTP_SERVER".$i]=$v["NTP_SERVER".$i]??"";
echo json_encode($a,JSON_THROW_ON_ERROR);' -- "$var" "$cfg" > restore.json
# Reject preexisting disagreement between persistent and active server selection.
php -r '$r=json_decode(file_get_contents("restore.json"),true);$s=parse_ini_file($argv[1],false,INI_SCANNER_RAW);foreach($r as $k=>$v)if(($k==="USE_NTP"||str_starts_with($k,"NTP_SERVER"))&&($s[$k]??"")!==$v)exit(1);' -- "$ident"
apply() {
    local input=$1 file=$2 req
    req=$(cat /proc/sys/kernel/random/uuid) || return 1
    "${cli[@]}" call "$action" --request-id "$req" --input "$input" --apply > "$file" 2>cli.err || return 1
    jq -e --arg r "$req" --arg a "$action" '.action==$a and .request_id==$r and .targets==["host"] and .status=="succeeded" and (.results|length)==1 and .results[0].status=="succeeded" and (.results[0].evidence.ref|length>0)' "$file" >/dev/null || return 1
    "${cli[@]}" run lookup "$req" > looked-up && cmp -s looked-up "$file" || return 1
    echo "settings receipt $(jq -r .id "$file")"
}
# emhttpd and Dynamix can materialize previously absent NTP/PTP keys. Restore
# their original representation only after confirming every unrelated value.
unchanged_outside_time() {
    php -r '
    function filtered($p,$which) {
        $a=parse_ini_file($p,$which==="dynamix",INI_SCANNER_RAW); if(!is_array($a))exit(1);
        if ($which==="dynamix") {
            foreach(["NTP"=>["POLL"],"PTP"=>["SYNC","CLOCK","MODE","TRANSPORT","PORT","SERVER1","SERVER2","SERVER3","SERVER4"]] as $s=>$ks) {
                foreach($ks as $k)unset($a[$s][$k]); if(empty($a[$s]))unset($a[$s]);
            }
        } else {foreach(["USE_NTP","NTP_SERVER1","NTP_SERVER2","NTP_SERVER3","NTP_SERVER4"] as $k)unset($a[$k]);}
        return $a;
    }
    exit(filtered($argv[1],$argv[3])==filtered($argv[2],$argv[3])?0:1);' -- "$1" "$2" "$3"
}
restore_file() {
    local index=$1 path=${config_files[$1]} tmp
    [[ ! -L $path ]] || return 1
    if [[ -f original.$index ]]; then
        if ! cmp -s "original.$index" "$path" || [[ $(stat -c '%a:%u:%g' "original.$index") != "$(stat -c '%a:%u:%g' "$path")" ]]; then
            tmp=$(mktemp "${path}.cli-time.XXXXXXXX") || return 1
            cp -p -- "original.$index" "$tmp" && mv -f -- "$tmp" "$path" || return 1
        fi
    elif [[ -e $path ]]; then
        rm -- "$path" || return 1
    fi
}
dirty=0; hasns=0; haslink=0; ntp_pid=''; ptp_pid=''
remove_peers() {
    if [[ -n $ntp_pid ]]; then kill "$ntp_pid" 2>/dev/null || :; wait "$ntp_pid" 2>/dev/null || :; ntp_pid=''; fi
    if [[ -n $ptp_pid ]]; then kill "$ptp_pid" 2>/dev/null || :; wait "$ptp_pid" 2>/dev/null || :; ptp_pid=''; fi
    if ((haslink)); then
        [[ $(cat "/sys/class/net/$client/address") == 02:74:51:00:00:01 ]] || return 1
        ip link del "$client" || return 1
        haslink=0
    fi
    if ((hasns)); then ip netns del "$ns" || return 1; hasns=0; fi
}
finish_restore() {
    ! pgrep --ns $$ -x ptp4l >/dev/null || return 1
    ! pgrep --ns $$ -x phc2sys >/dev/null || return 1
    unchanged_outside_time original.0 "$ident" ident && unchanged_outside_time original.1 "$cfg" dynamix || return 1
    restore_file 0 && restore_file 1 && restore_file 2 || return 1
    remove_peers || return 1
    # The generated NTP configuration includes the live list of interface names.
    # Rebuild it after removing the private interface, then compare it to baseline.
    /etc/rc.d/rc.ntpd stop >restart.log 2>&1 || return 1
    restore_file 5 && restore_file 6 || return 1
    "$UNRAID_NATIVE_NTP_PEER" restore-frequency "$d/kernel-before.json" || return 1
    /etc/rc.d/rc.ntpd start >>restart.log 2>&1 || return 1
    /etc/rc.d/rc.ntpd status | grep -q 'is currently running' || return 1
    # Starting the stock daemon can recreate a drift file or initialize its rate.
    restore_file 5 && restore_file 6 || return 1
    "$UNRAID_NATIVE_NTP_PEER" restore-frequency "$d/kernel-before.json" || return 1
    "$UNRAID_NATIVE_NTP_PEER" inspect >kernel-after.json || return 1
    cat kernel-after.json
    jq -es '.[0].boot==.[1].boot and .[0].frequency_scaled_ppm==.[1].frequency_scaled_ppm and .[0].tick_us==.[1].tick_us and .[0].tai==.[1].tai' kernel-before.json kernel-after.json >/dev/null || return 1
    for i in 0 1 2 3 4 5 6; do
        path=${config_files[i]}
        if [[ -e original.$i ]]; then
            cmp -s "original.$i" "$path" && [[ $(stat -c '%a:%u:%g' "$path") == "$(stat -c '%a:%u:%g' "original.$i")" ]] || return 1
        else [[ ! -e $path ]] || return 1; fi
    done
    trajectory
}
restore() {
    [[ $(cat /proc/sys/kernel/random/boot_id) == "$boot" ]] || return 1
    apply "$(cat restore.json)" restored || return 1
    finish_restore
}
emergency_restore() {
    # A lost Agent or session must leave a native recovery path. Only recover
    # the expected test-owned configuration on this same boot.
    [[ $(cat /proc/sys/kernel/random/boot_id) == "$boot" ]] || return 1
    unchanged_outside_time original.0 "$ident" ident && unchanged_outside_time original.1 "$cfg" dynamix || return 1
    if pgrep --ns $$ -x ptp4l >/dev/null; then
        grep -Fxq "[$client]" /etc/ptp4l.conf && grep -Fxq "UDPv4 $peer" /etc/ptp4l.conf || return 1
        /etc/rc.d/rc.ptpd stop >ptp-recovery.log 2>&1 || return 1
    fi
    restore_file 1 || return 1
    local form
    form=$(php -r '$a=json_decode(file_get_contents("restore.json"),true,flags:JSON_THROW_ON_ERROR);$v=parse_ini_file($argv[1],false,INI_SCANNER_RAW);$keep=array_flip(["USE_NTP","NTP_SERVER1","NTP_SERVER2","NTP_SERVER3","NTP_SERVER4"]);$p=array_intersect_key($a,$keep);$p["timeZone"]=$v["timeZone"];$p["setDateTime"]="apply";echo http_build_query($p);' -- "$var") || return 1
    /usr/local/sbin/emcmd "$form" >/dev/null || return 1
    php -r '$a=json_decode(file_get_contents("restore.json"),true);$v=parse_ini_file($argv[1],false,INI_SCANNER_RAW);foreach($a as $k=>$want)if(($k==="USE_NTP"||str_starts_with($k,"NTP_SERVER"))&&($v[$k]??"")!==$want)exit(1);' -- "$var" || return 1
    finish_restore
}
cleanup() {
    local status=$?
    trap - ERR EXIT HUP TERM INT
    set +e
    if ((status)); then
        if [[ -f peers.txt ]]; then awk -v p="$peer" 'index($1,p){print "observed peer", $0}' peers.txt; fi
        if [[ -f ntp-peer.log ]]; then tail -n 3 ntp-peer.log; fi
        if [[ -f ntp-state ]]; then cat ntp-state; fi
        if [[ -f ptp-peer.log ]]; then tail -n 6 ptp-peer.log; fi
        if [[ -f client.state ]]; then awk '$1~/^(portState|grandmasterIdentity|gmPresent|stepsRemoved|offsetFromMaster)$/' client.state; fi
    fi
    if ((dirty)); then
        if restore; then dirty=0
        elif emergency_restore; then dirty=0; echo "Native emergency recovery restored original settings" >&2
        fi
        status=1
    fi
    if ((!dirty)) && remove_peers; then cd /; rm -rf -- "$d"; else echo "Time recovery material retained at $d" >&2; status=1; fi
    exit "$status"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM
trap 'echo "Time peer acceptance failed at line $LINENO" >&2' ERR

ip netns add "$ns"; hasns=1
ip link add name "$client" address 02:74:51:00:00:01 type veth peer name "$master" address 02:74:51:00:00:02
haslink=1
ip link set "$master" netns "$ns"
ip -n "$ns" link set lo up
ip -n "$ns" addr add "$peer/30" dev "$master"
ip -n "$ns" link set "$master" up
ip addr add "$host/30" dev "$client"
ip link set "$client" up
[[ -z $(ip -n "$ns" route show default) && -z $(ip -n "$ns" -6 route show default) ]]
ip -n "$ns" -j link show up | jq -ce 'if all(.[]; .=={} or (.ifname|type)=="string") then [ .[] | select(.!={}) | .ifname ]|sort else error("unidentified interface") end' >peer-links
echo "Active peer interfaces $(cat peer-links)"
jq -e --arg p "$master" '.==(["lo",$p]|sort)' peer-links >/dev/null
ip -j -4 route get "$peer" >out-route
ip -n "$ns" -j -4 route get "$host" >return-route
jq -c '.[0]|{dst,dev,prefsrc,gateway}' out-route return-route
jq -e --arg d "$client" --arg src "$host" 'length==1 and .[0].dev==$d and .[0].prefsrc==$src and (.[0].gateway==null)' out-route >/dev/null
jq -e --arg d "$master" --arg src "$peer" 'length==1 and .[0].dev==$d and .[0].prefsrc==$src and (.[0].gateway==null)' return-route >/dev/null
ip netns exec "$ns" setpriv --bounding-set=-sys_time --inh-caps=-sys_time --ambient-caps=-sys_time "$UNRAID_NATIVE_NTP_PEER" >ntp-peer.log 2>&1 &
ntp_pid=$!
for _ in {1..30}; do grep -q 'READY NTP' ntp-peer.log && break; sleep .1; done
grep -q 'READY NTP' ntp-peer.log
trajectory
dirty=1
apply "$(jq -nc --arg peer "$peer" '{USE_NTP:"yes",NTP_SERVER1:$peer,NTP_SERVER2:"",NTP_SERVER3:"",NTP_SERVER4:"",NTP_POLL:"3",PTP_SYNC:"no"}')" ntp
grep -F "server $peer iburst minpoll 3 maxpoll 3" /etc/ntp.conf >/dev/null
selected() {
    timeout 3 ntpq -pn > peers.txt || return 1
    awk -v p="*$peer" '$1==p&&$2~/LAB1/&&$3==1&&$7~/^[0-7]+$/&&$7+0>0{ok=1}END{exit !ok}' peers.txt
}
for _ in {1..100}; do trajectory; selected && break; sleep 1; done
selected
[[ $(grep -c 'NTP peer replied' ntp-peer.log) -ge 3 ]]
ntpq -nc 'rv 0 leap,stratum,refid' > ntp-state
grep -q 'leap=00' ntp-state && grep -q 'stratum=2' ntp-state && grep -Fq "refid=$peer" ntp-state
awk -v p="*$peer" '$1==p {print}' peers.txt
echo "PASS authenticated NTP settings, identified LAB1 reference, selected stratum-1 peer, reach and answered datagrams"
# Start the PTP grandmaster only after NTP has been independently verified.
cat > master.conf <<MASTER
[global]
network_transport UDPv4
time_stamping software
free_running 1
priority1 1
priority2 1
unicast_listen 1
uds_address $d/master.sock
uds_ro_address $d/master-ro.sock
[$master]
MASTER
ip netns exec "$ns" setpriv --bounding-set=-sys_time --inh-caps=-sys_time --ambient-caps=-sys_time /usr/sbin/ptp4l -f "$d/master.conf" -m >ptp-peer.log 2>&1 &
ptp_pid=$!
for _ in {1..40}; do [[ -S $d/master.sock ]] && break; sleep .1; done
[[ -S $d/master.sock ]]
ip netns exec "$ns" pmc -u -b 0 -s "$d/master.sock" 'GET DEFAULT_DATA_SET' > master.state
gm=$(awk '$1=="clockIdentity" {print $2;exit}' master.state)
[[ $gm =~ ^[0-9a-fA-F]{6}\.[0-9a-fA-F]{4}\.[0-9a-fA-F]{6}$ ]]
apply "$(jq -nc --arg p "$peer" --arg dev "$client" '{PTP_SYNC:"yes",PTP_MODE:"unicast",PTP_CLOCK:"software",PTP_TRANSPORT:"UDPv4",PTP_PORT:$dev,PTP_SERVER1:$p,PTP_SERVER2:"",PTP_SERVER3:"",PTP_SERVER4:""}')" ptp
grep -Fxq "[$client]" /etc/ptp4l.conf && grep -Fxq 'time_stamping software' /etc/ptp4l.conf
grep -Fxq "UDPv4 $peer" /etc/ptp4l.conf
ptp_locked() {
    timeout 4 pmc -u -b 0 'GET PORT_DATA_SET' 'GET PARENT_DATA_SET' 'GET TIME_STATUS_NP' 'GET CURRENT_DATA_SET' > client.state || return 1
    awk -v gm="$gm" '
    $1=="portState" && ($2=="SLAVE"||$2=="TIME_RECEIVER"){slave=1}
    $1=="grandmasterIdentity" && $2==gm{parent=1}
    $1=="gmPresent" && $2=="true"{present=1}
    $1=="stepsRemoved" && $2==1{steps=1}
    $1=="offsetFromMaster" && $2~/^-?[0-9]+(\.[0-9]+)?$/ && $2>-5000000 && $2<5000000{offset=1}
    END{exit !(slave&&parent&&present&&steps&&offset)}' client.state
}
for _ in {1..50}; do trajectory; ptp_locked && break; sleep 1; done
ptp_locked
sleep 2
ptp_locked
awk '$1~/^(portState|grandmasterIdentity|gmPresent|stepsRemoved|offsetFromMaster)$/' client.state
echo "PASS authenticated software PTP, client slave of identified local unicast grandmaster with successive offset readings"
restore
dirty=0
echo "PASS original NTP configuration, drift files, frequency, tick and TAI, absence of PTP and private link, clock trajectory within 250 ms"
