#!/bin/bash
# Run only on the installed disposable 7.4.1 guest. After READY the coordinator
# may deliver exactly one short ACPI power-button event using the guest's QMP.
# This script never sends an event. After an interrupted run use "restore UUID"
# once the coordinator has stopped sending events.
set -Eeuo pipefail
umask 077

phase=${1:?run or restore}
id=${2:?session UUID}
[[ $phase == run || $phase == restore ]]
[[ $id =~ ^[a-f0-9]{8}-[a-f0-9]{4}-4[a-f0-9]{3}-[89ab][a-f0-9]{3}-[a-f0-9]{12}$ ]]
[[ $EUID == 0 && ${UNRAID_ACPI_BUTTON_E2E:-} == 1 ]]
grep -Fxq 'version="7.4.1"' /etc/unraid-version
[[ $(uname -r) == 6.18.64-Unraid ]]
[[ $(lsblk -ndo SERIAL /dev/nvme0n1 | xargs) == DEVBOOT1 && $(lsblk -ndo SERIAL /dev/sda | xargs) == DEVDATA1 ]]
grep -Fxq 'mdState="STOPPED"' /var/local/emhttp/var.ini
[[ $(findmnt -no SOURCE -T /boot) == flash/boot ]]
base=/var/tmp/unraid-cli-build
[[ $(findmnt -no SOURCE -T "$base") == flash/cli-test-build ]]
work=$base/button-$id
cfg=/boot/config/plugins/dynamix/dynamix.cfg
[[ -d ${cfg%/*} && $(realpath "${cfg%/*}") == "${cfg%/*}" && ! -L $cfg ]]
if [[ $phase == run ]]; then
    : "${TEST_AGENT:?}" "${TEST_CLI:?}"
    [[ -x $TEST_AGENT && -x $TEST_CLI ]]
    mkdir -m 0700 -- "$work"
fi
[[ -d $work && ! -L $work && $(stat -c '%u:%a' "$work") == 0:700 ]]
exec 8<"$work"
flock -n 8
cd "$work"

effective() {
    local v
    v=$(grep -Pom1 '^powerbutton="\K[^"]+' "$cfg" 2>/dev/null) || v=
    printf '%s\n' "${v:-shutdown}"
}
meta() { stat -c '%u:%g:%a:%y' -- "$1"; }
original() {
    if [[ -f existed ]]; then
        [[ -f $cfg ]] && cmp -s backup "$cfg" && [[ $(meta backup) == "$(meta "$cfg")" ]]
    else
        [[ ! -e $cfg && ! -L $cfg ]]
    fi
}
restore() {
    original && return 0
    [[ -f $cfg && ! -L $cfg ]] || return 1
    # Independently projected entire files prevent overwriting intervening edits.
    cmp -s "$cfg" ignore.cfg || cmp -s "$cfg" shutdown.cfg || return 1
    if [[ -f existed ]]; then
        local tmp
        tmp=$(mktemp "${cfg%/*}/.unraid-button-restore.XXXXXXXX") || return 1
        cp -p -- backup "$tmp" && mv -fT -- "$tmp" "$cfg" || { rm -f -- "$tmp"; return 1; }
    else
        rm -- "$cfg" || return 1
    fi
    original && [[ $(effective) == shutdown ]]
}
if [[ $phase == restore ]]; then
    [[ -f prepared && ${UNRAID_ACPI_BUTTON_DISARMED:-} == 1 ]]
    restore
    cd /
    rm -rf -- "$work"
    echo 'PASS recovered original configuration after controller disarm'
    exit
fi

agent= listener= armed=0 dirty=0
finish() {
    local rc=$?
    trap - EXIT HUP INT TERM ERR
    if [[ -n $listener ]]; then kill "$listener" 2>/dev/null || :; wait "$listener" 2>/dev/null || :; fi
    if [[ -n $agent ]]; then kill "$agent" 2>/dev/null || :; wait "$agent" 2>/dev/null || :; fi
    if ((dirty && !armed)); then restore || rc=1; fi
    if ((!armed)) && { ((!dirty)) || original; }; then cd /; rm -rf -- "$work"
    else echo "Controller must disarm and run restore $id; private recovery copy retained" >&2; rc=1; fi
    exit "$rc"
}
trap finish EXIT
trap 'exit 1' HUP INT TERM
trap 'echo "ACPI ignore assertion failed at line $LINENO" >&2' ERR
sha_check() { printf '%s  %s\n' "$1" "$2" | sha256sum --status -c -; }
sha_check ec62ca769e3ab07445cafac8f4f7ae3626da986c82aed55282892f2aa933a839 /etc/acpi/events/default
for handler in /etc/acpi/acpi_handler.sh /etc/acpi/unraid_power_handler.sh; do
    sha_check e240452e4cb1cd74a6548960706b5419326b489f644857969b1ecace44ca1a91 "$handler"
done
sha_check 1636a448c027990650284e49b7cc3f291cda35bdb810ec60a93a145eafd1f7f5 /etc/rc.d/rc.acpid
sha_check c9a0cf1d60c3bfc3d2ab31c7ab95442420126652eed4a10db101f2425962beaa /usr/local/emhttp/plugins/dynamix/PowerModeButton.page
sha_check f22f6e6b277e4a49209b1f568412bac4ceee436dfe65639a7999e84a78e53bc7 /usr/bin/acpi_listen
[[ $(find /etc/acpi/events -mindepth 1 -maxdepth 1 -printf '%f\n') == default ]]
acpid=$(pgrep -x acpid)
[[ $acpid =~ ^[0-9]+$ && /proc/$acpid/exe -ef /usr/sbin/acpid ]]
mapfile -d '' acpi_args </proc/"$acpid"/cmdline
[[ ${#acpi_args[@]} == 1 ]]
boot=$(cat /proc/sys/kernel/random/boot_id)
pid_start=$(awk '{print $22}' /proc/"$acpid"/stat)
power_handler_alive() {
    [[ $(cat /proc/sys/kernel/random/boot_id) == "$boot" && /proc/$acpid/exe -ef /usr/sbin/acpid &&
        $(awk '{print $22}' /proc/"$acpid"/stat) == "$pid_start" ]]
    grep -Fxq 'mdState="STOPPED"' /var/local/emhttp/var.ini
    [[ $(curl --noproxy '*' --max-time 4 -s -o /dev/null -w '%{http_code}' http://127.0.0.1/) == 302 ]]
}
power_handler_alive
[[ $(effective) == shutdown ]]
if [[ -e $cfg ]]; then [[ -f $cfg ]]; cp -p -- "$cfg" backup; touch existed; else : >backup; fi
original
# Restrict this test to canonical INI layouts and predict the only two
# complete configurations it may need to restore from.
project() {
    perl -0777 -e '
        my ($which,$file)=@ARGV;
        open(my $in,"<",$file) or die; local $/; my $s=<$in> // "";
        $s !~ /\x00|\r/ or die "unsupported config bytes";
        my @headers=$s =~ /^\[powermode\]$/mg; @headers<=1 or die "duplicate section";
        my $set="powerbutton=\"$which\"\n";
        if (!@headers) { $s =~ s/\n*\z//; print $s,"\n[powermode]\n",$set; exit; }
        $s =~ /\A(.*?^\[powermode\]\n)(.*?)(^\[|\z)(.*)\z/ms or die "unsupported section";
        my ($head,$section,$sep,$tail)=($1,$2,$3,$4);
        my @keys=$section =~ /^powerbutton=/mg; @keys<=1 or die "duplicate setting";
        if (@keys) { $section =~ s/^powerbutton=[^\n]*(?:\n|\z)/$set/m; }
        else { $head.=$section; $head =~ s/\n*\z//; $head.="\n"; $section=$set; }
        print $head,$section,$sep,$tail;
    ' "$1" "$2"
}
project ignore backup >ignore.cfg
project shutdown ignore.cfg >shutdown.cfg
[[ $(grep -Pom1 '^powerbutton="\K[^"]+' ignore.cfg) == ignore ]]
touch prepared

openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj /CN=localhost -addext subjectAltName=IP:127.0.0.1 -keyout key -out cert >/dev/null 2>&1
admin() { "$TEST_AGENT" --state-dir "$work/state" "$@"; }
action=hardware.power.button.update
admin token init >/dev/null
admin policy set --only-write-domain hardware >/dev/null
admin token issue --actions "$action" --targets host --out "$work/operator" >/dev/null
port=19473
[[ -z $(ss -Hln "sport = :$port") ]]
"$TEST_AGENT" --state-dir "$work/state" --adapters native --listen "127.0.0.1:$port" --tls-cert cert --tls-key key >agent.log 2>&1 &
agent=$!
for i in {1..80}; do ss -Hlnpt "sport = :$port" | grep -F "pid=$agent," >/dev/null && break; kill -0 "$agent"; sleep .1; done
ss -Hlnpt "sport = :$port" | grep -F "pid=$agent," >/dev/null
cli() { SSL_CERT_FILE="$work/cert" "$TEST_CLI" --server "https://127.0.0.1:$port" --token-file "$work/operator" --json "$@"; }
apply() {
    local behavior=$1 request
    request=$(cat /proc/sys/kernel/random/uuid)
    cli call "$action" --input "$(jq -cn --arg b "$behavior" '{target:"host",behavior:$b}')" --request-id "$request" --apply >"$behavior.json"
    jq -e --arg id "$request" --arg b "$behavior" --arg a "$action" '
        .action==$a and .request_id==$id and .status=="succeeded" and .targets==["host"] and
        (.results|length)==1 and .results[0].target=="host" and .results[0].status=="succeeded" and .results[0].evidence.saved==$b
    ' "$behavior.json" >/dev/null
    cli run lookup "$request" >lookup.json
    jq -es '.[0]==.[1]' "$behavior.json" lookup.json >/dev/null
    cmp "$behavior.cfg" "$cfg" >/dev/null
    [[ $(effective) == "$behavior" ]]
}
dirty=1
apply ignore
log=/var/log/syslog
[[ -f $log ]]
inode=$(stat -Lc '%d:%i' "$log")
offset=$(stat -Lc %s "$log")
stamp=/run/unraid_powerbutton.stamp
prior=$(cat "$stamp" 2>/dev/null || :)
if [[ -n $prior ]]; then [[ $prior =~ ^[0-9]{18,19}$ && $(($(date +%s%N)-prior)) -gt 2000000000 ]]; fi
stdbuf -oL /usr/bin/acpi_listen >acpi.events 2>listen.err &
listener=$!
for i in {1..50}; do ss -Hxp state established | grep -F "pid=$listener," >/dev/null && break; kill -0 "$listener"; sleep .1; done
ss -Hxp state established | grep -F "pid=$listener," >/dev/null
power_handler_alive
[[ $(effective) == ignore && ! -s acpi.events ]]
armed=1
echo "READY_ACPI_IGNORE $id $boot"
# Once READY has been announced, leave ignore in place on timeout or any
# uncertain outcome. A late controller pulse must never hit the default.
acpi_log_counts() {
    tail -c "+$((offset+1))" "$log" | awk '
        /acpid(\[[0-9]+\])?: Power button: ignored \(Power Options setting\)$/ {ignored++}
        /acpid(\[[0-9]+\])?: Power button: (rebooting|initiating clean shutdown)$/ {power++}
        END {print ignored+0, power+0}'
}
for i in {1..600}; do
    [[ $(stat -Lc '%d:%i' "$log") == "$inode" && $(stat -Lc %s "$log") -ge $offset ]]
    grep -q '^button/power ' acpi.events && [[ $(acpi_log_counts) == '1 0' ]] && break
    kill -0 "$listener"
    sleep .2
done
sleep 2
[[ $(stat -Lc '%d:%i' "$log") == "$inode" && $(stat -Lc %s "$log") -ge $offset ]]
[[ $(grep -c '^button/power ' acpi.events) == 1 && $(acpi_log_counts) == '1 0' ]]
now_stamp=$(cat "$stamp")
[[ $now_stamp =~ ^[0-9]{18,19}$ && $now_stamp != "$prior" ]]
power_handler_alive
[[ $(effective) == ignore ]]
armed=0
echo 'PASS one native ACPI button/power event, one stock ignored-handler message, updated debounce stamp, same boot and live acpid'
apply shutdown
restore
dirty=0
power_handler_alive
echo 'HARDWARE_ACPI_BUTTON_IGNORE_PASS original file bytes, owner, mode, mtime and default behavior restored'
