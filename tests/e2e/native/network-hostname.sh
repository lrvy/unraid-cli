#!/bin/bash
# Real saved-NAME round trip on the designated 7.4.1 guest, during an
# exclusive ident.cfg write window. Supply absolute TEST_AGENT and TEST_CLI.
set +x
set -Eeuo pipefail
umask 077
export LC_ALL=C
action=network.settings.update
cfg=/boot/config/ident.cfg
live=/var/local/emhttp/var.ini
stage=identity
trap 'printf "FAIL saved hostname at %s, line %d\n" "$stage" "$LINENO" >&2' ERR
[[ ${UNRAID_NATIVE_HOSTNAME_E2E:-} == 1 && $EUID == 0 && $# == 0 ]]
[[ ${TEST_AGENT:-} == /* && -x $TEST_AGENT && ${TEST_CLI:-} == /* && -x $TEST_CLI ]]
grep -Fxq 'version="7.4.1"' /etc/unraid-version
[[ $(uname -r) == *-Unraid && $(lsblk -dnro SERIAL /dev/nvme0n1) == DEVBOOT1 && $(lsblk -dnro SERIAL /dev/sda) == DEVDATA1 ]]
[[ $(findmnt -no SOURCE,FSTYPE -T "$cfg" | xargs) == 'flash/boot zfs' ]]
[[ $(zpool status -LP flash | awk '$1 ~ /^\/dev\// {print $1}' | xargs -r lsblk -snro TYPE,SERIAL | awk '$1=="disk"{print $2}') == DEVBOOT1 ]]
for ns in mnt uts net pid; do [[ $(readlink "/proc/1/ns/$ns") == "$(readlink "/proc/self/ns/$ns")" ]]; done
[[ $(readlink -e "$cfg") == "$cfg" && -f $cfg && -f $live && ! -L $live ]]
exec 9</boot/config
flock -n 9
stopped() { grep -Fxq 'mdState="STOPPED"' "$live" && grep -Fxq 'fsState="Stopped"' "$live"; }
stopped
[[ ! -e /boot/config/plugins/unraid-cli/recovery/management/active && ! -L /boot/config/plugins/unraid-cli/recovery/management/active ]]
spool=/var/tmp/.unraid-cli-search
if [[ -e $spool || -L $spool ]]; then
    [[ -d $spool && ! -L $spool ]]
    exec 8<"$spool"
    flock -n 8
fi
work=$(mktemp -d /run/unraid-network-hostname.XXXXXXXX)
cd "$work"
agentpid= dirty=0 recovery_dir= restore_signature=
boot=$(cat /proc/sys/kernel/random/boot_id)
meta() { stat -Lc '%u:%g:%a' -- "$1"; }
signature() { stat -Lc '%d:%i:%u:%g:%a:%y' -- "$1"; }
modified() { stat -Lc '%y' -- "$1"; }
sha() { sha256sum -- "$1" | cut -d' ' -f1; }
read_name() {
    perl -0777 -ne 'my @v = /^NAME="([A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?)"\r?$/mg;
        @v == 1 or exit 1; print $v[0]' -- "$1"
}
probe_web() { [[ $(curl --noproxy '*' -sS --connect-timeout 2 --max-time 5 -o /dev/null -w '%{http_code}' http://127.0.0.1/) == 302 ]]; }
health() {
    stopped && [[ $(cat /proc/sys/kernel/random/boot_id) == "$boot" &&
        $(cat /proc/sys/kernel/hostname) == "$kernel_name" && $(read_name "$live") == "$live_name" ]] && probe_web
}
test_bytes() {
    cmp -s "$1" changed.cfg || cmp -s "$1" legacy-change.cfg ||
        { cmp -s "$1" original.cfg && [[ $(modified "$1") == "$orig_mtime" ||
            ( -n $restore_signature && $(signature "$1") == "$restore_signature" ) ]]; }
}
owned() {
    [[ -f $cfg && ! -L $cfg && $(meta "$cfg") == "$orig_meta" ]] &&
        test_bytes "$cfg"
}
# Only the current, independently predicted bytes may be reclaimed. Claim the
# pathname first, recheck that inode, and publish with a no-clobber hard link.
# A writer racing publication keeps its file and both witnesses are retained.
recover() {
    [[ $(cat /proc/sys/kernel/random/boot_id) == "$boot" && $(findmnt -no SOURCE -T "$cfg") == flash/boot ]] && owned || return 1
    if cmp -s original.cfg "$cfg" && [[ $(modified "$cfg") == "$orig_mtime" ]]; then return 0; fi
    recovery_dir=$(mktemp -d /boot/config/.unraid-hostname-restore.XXXXXXXX) || return 1
    cp --preserve=all -- original.cfg "$recovery_dir/original" || return 1
    mv -T -- "$cfg" "$recovery_dir/displaced" || return 1
    local held=$recovery_dir/displaced
    if [[ -L $held || ! -f $held || $(meta "$held") != "$orig_meta" ]] ||
       ! test_bytes "$held"; then
        ln -P -- "$held" "$cfg" || return 1
        return 1
    fi
    ln -- "$recovery_dir/original" "$cfg" && sync -f "$cfg" &&
        cmp -s original.cfg "$cfg" && [[ $(meta "$cfg") == "$orig_meta" && $(modified "$cfg") == "$orig_mtime" ]]
}
cleanup() {
    local rc=$?
    trap - EXIT ERR
    trap '' HUP INT TERM
    set +e
    if [[ -n $agentpid ]]; then kill "$agentpid" 2>/dev/null; wait "$agentpid" 2>/dev/null; fi
    if ((dirty)); then
        if recover; then dirty=0; else echo "Saved-name recovery needs inspection. Protected baseline at $work/original.cfg" >&2; fi
        rc=1
    fi
    if ((dirty)); then
        rm -rf -- state operator tls.key agent.log cli.log
        [[ -z $recovery_dir ]] || printf 'Protected displaced file directory: %s\n' "$recovery_dir" >&2
    else
        [[ -z $recovery_dir ]] || rm -rf -- "$recovery_dir"
        cd / && rm -rf -- "$work"
    fi
    exit "$rc"
}
trap cleanup EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

stage=baseline
orig_meta=$(meta "$cfg")
orig_mtime=$(modified "$cfg")
cp --preserve=all -- "$cfg" original.cfg
old=$(read_name original.cfg)
kernel_name=$(cat /proc/sys/kernel/hostname)
live_name=$(read_name "$live")
[[ $old == "$kernel_name" && $old == "$live_name" ]]
new=cli-e2e-$(cut -c1-12 /proc/sys/kernel/random/uuid)
[[ $new != "$old" ]]
health
# Preserve the original NAME spelling, quotes, line endings and final newline.
OLD_NAME="$old" NEW_NAME="$new" perl -0777 -pe '
    my $from = $ENV{OLD_NAME}; my $to = $ENV{NEW_NAME};
    s/^NAME="\Q$from\E"(?=\r?$)/NAME="$to"/mg == 1 or exit 1;
' -- original.cfg >changed.cfg
# Recognize an older Agent’s newline normalization only during recovery.
NEW_NAME="$new" perl -0777 -pe '
    my $to = $ENV{NEW_NAME}; s/^(NAME="\Q$to\E")\r$/$1/m; s/(?<!\n)\z/\n/;
' -- changed.cfg >legacy-change.cfg
[[ $(meta original.cfg) == "$orig_meta" && $(modified original.cfg) == "$orig_mtime" ]]
cmp -s original.cfg "$cfg"

stage=private-agent
unset HTTP_PROXY HTTPS_PROXY ALL_PROXY http_proxy https_proxy all_proxy
export NO_PROXY=127.0.0.1 no_proxy=127.0.0.1 SSL_CERT_FILE=$work/tls.crt
admin() { "$TEST_AGENT" --state-dir "$work/state" "$@"; }
admin policy set --only-write-domain network >/dev/null
admin token issue --actions "$action" --targets host --out "$work/operator" >/dev/null
openssl req -x509 -nodes -newkey rsa:2048 -days 1 -subj '/CN=hostname-test' -addext 'subjectAltName=IP:127.0.0.1' -keyout tls.key -out tls.crt >/dev/null 2>&1
[[ $(stat -c %a operator) == 600 && $(stat -c %a tls.key) == 600 ]]
listen() { ss -H -lnpt 'sport = :19447'; }
ready() { listen | awk -v pid="$agentpid" '$4=="127.0.0.1:19447"&&index($0,"pid="pid","){ok++} END{exit !(NR==1&&ok==1)}'; }
[[ -z $(listen) ]]
"$TEST_AGENT" --state-dir "$work/state" --adapters native --listen 127.0.0.1:19447 --tls-cert "$work/tls.crt" --tls-key "$work/tls.key" >agent.log 2>&1 &
agentpid=$!
for _ in {1..80}; do ready && break; kill -0 "$agentpid"; sleep .1; done
ready
cli() { "$TEST_CLI" --json --server https://127.0.0.1:19447 --token-file "$work/operator" "$@"; }
apply() {
    local phase=$1 name=$2 before=$3 after=$4 req input digest
    health && ready && cmp -s "$cfg" "$before" && [[ $(meta "$cfg") == "$orig_meta" ]] || return 1
    req=$(cat /proc/sys/kernel/random/uuid) || return 1
    input=$(jq -cn --arg name "$name" '{hostname:$name}') || return 1
    cli call "$action" --apply --request-id "$req" --input "$input" >"$phase.receipt" 2>cli.log || return 1
    cmp -s "$after" "$cfg" && [[ $(read_name "$cfg") == "$name" && $(meta "$cfg") == "$orig_meta" ]] || return 1
    if [[ $phase == restore ]]; then restore_signature=$(signature "$cfg") || return 1; fi
    cli run lookup "$req" >"$phase.lookup" 2>cli.log || return 1
    digest=$(sha "$after") || return 1
    jq -es --arg a "$action" --arg req "$req" --arg hash "$digest" '
        length==2 and .[0]==.[1] and (.[0]|.action==$a and .request_id==$req and .targets==["host"] and
        .status=="succeeded" and (.results|length)==1 and .results[0].target=="host" and
        .results[0].status=="succeeded" and .results[0].evidence.ref==$hash)' "$phase.receipt" "$phase.lookup" >/dev/null || return 1
    health || return 1
    printf '%s saved SHA-256 %s confirmed by receipt and lookup; live NAME, kernel hostname and HTTP 302 verified\n' "$phase" "$digest"
}
stage=change
dirty=1
apply change "$new" original.cfg changed.cfg
stage=restore
apply restore "$old" changed.cfg original.cfg
# An atomic Agent save naturally has a new mtime. Restore that metadata on
# the checked inode, then confirm the pathname still refers to that inode.
exec 7<"$cfg"
held=/proc/$$/fd/7
[[ -f $cfg && ! -L $cfg && $cfg -ef $held && $(signature "$held") == "$restore_signature" ]]
cmp -s "$held" original.cfg
touch -m -r original.cfg "$held"
sync -f "$held"
[[ $cfg -ef $held && $(modified "$cfg") == "$orig_mtime" && $(meta "$cfg") == "$orig_meta" ]]
cmp -s "$cfg" original.cfg
health
dirty=0
echo 'NETWORK_HOSTNAME_ACCEPTANCE_PASS original bytes, owner, group, mode and mtime restored; saved-name behavior verified'
