# Sourced only by the guarded clock / clock-restore phase in system-power-guest.sh.
# Both the original epoch and its monotonic reference are durable across SSH loss.
mkdir -p clock
cd clock
exec 9>lock
flock -n 9
clock_cli() {
    SSL_CERT_FILE="$dir/cert.pem" "$dir/cli" --json --server https://127.0.0.1:19445 --token-file "$dir/clock-operator" "$@"
}
ntp() { sed -n 's/^USE_NTP="\(yes\|no\)"$/\1/p' /var/local/emhttp/var.ini; }
persisted_ntp() { tr -d '\r' </boot/config/ident.cfg | sed -n 's/^USE_NTP="\(yes\|no\)"$/\1/p'; }
peers() { awk -F= '$1 ~ /^(timeZone|NTP_SERVER[1-4])$/ {print}' /var/local/emhttp/var.ini | LC_ALL=C sort | sha256sum | cut -d' ' -f1; }
daemon_running() { pgrep -x ntpd >/dev/null; }
check_service() {
    if [[ $1 == yes ]]; then daemon_running; else ! daemon_running; fi
}
clock_input() {
    php -r '
        $a=json_decode(file_get_contents("baseline.json"),true,flags:JSON_THROW_ON_ERROR);
        $t=$a["epoch"]+(hrtime(true)-$a["monotonic_ns"])/1e9+(int)$argv[1];
        echo gmdate("Y-m-d\\TH:i:s", (int)$t),sprintf(".%06dZ", (int)(($t-floor($t))*1e6));
    ' -- "$1"
}
clock_offset() {
    php -r '
        $a=json_decode(file_get_contents("baseline.json"),true,flags:JSON_THROW_ON_ERROR);
        echo round((microtime(true)-$a["epoch"]-(hrtime(true)-$a["monotonic_ns"])/1e9)*1000);
    '
}
record() {
    local action=$1 input=$2 output=$3
    clock_cli call "$action" --apply --input "$input" >"$output"
    php -r '
        $r=json_decode(file_get_contents($argv[1]),true,flags:JSON_THROW_ON_ERROR);
        if (($r["action"]??"")!==$argv[2] || ($r["targets"]??[])!==["host"] ||
            ($r["status"]??"")!=="succeeded" || ($r["results"][0]["status"]??"")!=="succeeded" ||
            empty($r["results"][0]["evidence"]["ref"]) || empty($r["id"]) || empty($r["request_id"])) exit(1);
    ' -- "$output" "$action"
}
set_ntp() {
    record system.time.settings.update "{\"USE_NTP\":\"$1\"}" "$2" && [[ $(ntp) == "$1" && $(persisted_ntp) == "$1" ]] && check_service "$1"
}
set_clock() {
    local stamp
    stamp=$(clock_input "$1") || return 1
    record system.time.set "{\"time\":\"$stamp\"}" "$2"
}
restore() {
    [[ -s baseline.json && $(cat boot) == "$(cat /proc/sys/kernel/random/boot_id)" ]] || return 1
    local original actual deviation
    original=$(cat original-ntp) || return 1
    if [[ -e clock-attempt && ! -e clock-restored ]]; then
        actual=$(clock_offset) || return 1
        # Reapply the original trajectory even if validation of the jump failed.
        if [[ $(ntp) == no ]]; then
            if ! set_clock 0 restore-receipt; then
                # Restore the owned change if the private Agent is interrupted.
                # This fallback is recorded and makes the acceptance test fail.
                actual=$(clock_offset) || return 1
                if ((actual < -3000 || actual > 3000)); then
                    /bin/date -u -s "$(clock_input 0)" >/dev/null || return 1
                fi
                touch emergency-recovery
            fi
        fi
        deviation=$(clock_offset) || return 1
        printf '%s\n' "$deviation" > restored-offset-ms
        ((deviation >= -3000 && deviation <= 3000)) || return 1
        touch clock-restored
    fi
    if [[ -e ntp-attempt ]] && { [[ $(ntp) != "$original" || $(persisted_ntp) != "$original" ]] || ! check_service "$original"; }; then
        if ! pgrep --ns $$ -x emhttpd >/dev/null || ! set_ntp "$original" restored-ntp-receipt; then
            # Re-submit exactly the original native form if the private Agent
            # is unavailable. Recheck the daemon and peer digest afterward.
            [[ $(peers) == "$(cat original-peers)" ]] || return 1
            touch emergency-recovery
            if pgrep --ns $$ -x emhttpd >/dev/null; then
                local params
                params=$(php -r '
                    $v=parse_ini_file("/var/local/emhttp/var.ini",false,INI_SCANNER_RAW);
                    if (!is_array($v)) exit(1);
                    $keys=["timeZone","NTP_SERVER1","NTP_SERVER2","NTP_SERVER3","NTP_SERVER4"];
                    $p=array_intersect_key($v,array_flip($keys));
                    $p["USE_NTP"]="yes"; $p["setDateTime"]="apply";
                    echo http_build_query($p);
                ') || return 1
                [[ $original == yes ]] || return 1
                timeout 15 /usr/local/sbin/emcmd "$params" >/dev/null || return 1
            elif [[ $(persisted_ntp) != "$original" ]]; then
                # An interrupted emhttpd may already have written the setting.
                # Recover just this attempt's field, preserving all other bytes.
                [[ $original == yes && $(persisted_ntp) == no ]] || return 1
                php -r '
                    $path="/boot/config/ident.cfg";
                    if (!is_file($path) || is_link($path)) exit(1);
                    $lines=file($path); $count=0;
                    foreach ($lines as &$line) {
                        if (rtrim($line,"\r\n")==="USE_NTP=\"no\"") {
                            $line=str_replace("\"no\"","\"yes\"",$line);
                            ++$count;
                        }
                    }
                    if ($count!==1) exit(1);
                    $st=stat($path); $tmp=tempnam(dirname($path),".ntp-restore-");
                    $data=implode("",$lines);
                    try {
                        if (file_put_contents($tmp,$data)!==strlen($data) || !chown($tmp,$st["uid"]) ||
                            !chgrp($tmp,$st["gid"]) || !chmod($tmp,$st["mode"]&07777) ||
                            !rename($tmp,$path)) exit(1);
                    } finally { if (file_exists($tmp)) unlink($tmp); }
                ' || return 1
                sync -f /boot/config/ident.cfg || return 1
            fi
            [[ $(persisted_ntp) == "$original" ]] || return 1
            if ! check_service "$original"; then
                if [[ $original == yes ]]; then /etc/rc.d/rc.ntpd start >/dev/null || return 1
                else /etc/rc.d/rc.ntpd stop >/dev/null || return 1; fi
            fi
        fi
    fi
    pgrep --ns $$ -x emhttpd >/dev/null || return 1
    [[ $(ntp) == "$original" && $(persisted_ntp) == "$original" && $(peers) == "$(cat original-peers)" ]] && check_service "$original"
}
report() {
    php -r '
        function receipt($name) {
            if (!is_file($name)) return null;
            $r=json_decode(file_get_contents($name),true);
            return $r ? array_intersect_key($r,array_flip(["id","request_id","action","status","results"])) : null;
        }
        $safe=file_exists("restored");
        echo json_encode(["boot"=>trim(file_get_contents("boot")),"restored"=>$safe,
            "verified"=>$safe && file_exists("jump-verified") && !file_exists("emergency-recovery") && receipt("restore-receipt")!==null,
            "original_ntp"=>trim(file_get_contents("original-ntp")),
            "jump_offset_ms"=>file_exists("jump-offset-ms")?(int)file_get_contents("jump-offset-ms"):null,
            "restored_offset_ms"=>file_exists("restored-offset-ms")?(int)file_get_contents("restored-offset-ms"):null,
            "jump"=>receipt("jump-receipt"),"restore"=>receipt("restore-receipt"),
            "manual_mode"=>receipt("manual-ntp-receipt"),"restored_mode"=>receipt("restored-ntp-receipt")]),"\n";
    '
}
if [[ $verb == clock-restore ]]; then
    if [[ -f restored ]]; then
        [[ $(ntp) == "$(cat original-ntp)" && $(persisted_ntp) == "$(cat original-ntp)" ]]
        check_service "$(cat original-ntp)"
        report
        exit 0
    fi
    if [[ ! -e baseline.json ]]; then
        # No time or settings command can have been issued before this baseline.
        [[ ! -e ntp-attempt && ! -e clock-attempt ]]
        printf '{"boot":"%s","restored":true,"verified":false}\n' "$(cat /proc/sys/kernel/random/boot_id)"
        exit 0
    fi
    restore
    touch restored
    report
    exit 0
fi
[[ ! -e baseline.json ]]
pgrep --ns $$ -x emhttpd >/dev/null
original=$(ntp)
[[ $(persisted_ntp) == "$original" ]]
[[ $original == yes || $original == no ]]
check_service "$original"
! pgrep -x ptpd2 >/dev/null || exit 1
php -r '$v=parse_ini_file("/boot/config/plugins/dynamix/dynamix.cfg",true,INI_SCANNER_RAW); exit(is_array($v) && ($v["PTP"]["SYNC"]??"no")!=="yes"?0:1);'
cat /proc/sys/kernel/random/boot_id >boot
printf '%s\n' "$original" >original-ntp
peers >original-peers
php -r 'echo json_encode(["epoch"=>microtime(true),"monotonic_ns"=>hrtime(true)]);' >baseline.tmp
mv baseline.tmp baseline.json
finish_clock() {
    trap - EXIT HUP INT TERM
    if restore; then
        touch restored
        report || exit 1
    else
        echo 'Clock or NTP restoration unverified. Resume clock-restore on this boot.' >&2
        exit 1
    fi
    # The coordinator distinguishes a restored but failed attempt from a pass.
    # A lost SSH connection can retrieve the same evidence with clock-restore.
    exit 0
}
trap finish_clock EXIT
trap 'exit 1' HUP INT TERM
if [[ $original == yes ]]; then
    touch ntp-attempt
    set_ntp no manual-ntp-receipt
fi
touch clock-attempt
set_clock 60 jump-receipt
deviation=$(clock_offset)
printf '%s\n' "$deviation" >jump-offset-ms
((deviation >= 57000 && deviation <= 63000))
touch jump-verified
