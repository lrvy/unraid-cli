#!/bin/bash
# Run one action family per exclusive emhttpd/SMB/NFS maintenance window.
# The unchanged management SSH connection reaches only the dedicated 7.4.1 VM.
set +x
set -Eeuo pipefail
umask 077
export LC_ALL=C
[[ ${UNRAID_SERVICE_TOGGLE_E2E:-} == 1 && $EUID == 0 && $# == 1 && ( $1 == smb || $1 == nfs ) ]]
[[ ${TEST_AGENT:-} == /* && -x $TEST_AGENT && ${TEST_CLI:-} == /* && -x $TEST_CLI ]]
kind=$1
action=network.$kind.service.update
if [[ $kind == smb ]]; then field=shareSMBEnabled; initial=yes; changed=no
else field=shareNFSEnabled; initial=no; changed=yes; fi
stage=identity
trap 'echo "FAIL $kind service acceptance at $stage, line $LINENO" >&2' ERR
grep -Fxq 'version="7.4.1"' /etc/unraid-version
[[ $(lsblk -dnro SERIAL /dev/nvme0n1) == DEVBOOT1 && $(lsblk -dnro SERIAL /dev/sda) == DEVDATA1 ]]
[[ $(findmnt -no SOURCE,FSTYPE -T /boot/config | xargs) == 'flash/boot zfs' ]]
for ns in mnt uts net pid; do [[ $(readlink "/proc/self/ns/$ns") == "$(readlink "/proc/1/ns/$ns")" ]]; done
stopped() {
    grep -Fxq 'mdState="STOPPED"' /var/local/emhttp/var.ini &&
        grep -Fxq 'fsState="Stopped"' /var/local/emhttp/var.ini
}
health() {
    stopped && [[ $(cat /sys/class/net/bond0/bonding/active_slave) == eth0 &&
        $(curl --noproxy '*' -s --max-time 4 -o /dev/null -w '%{http_code}' http://127.0.0.1/) == 302 ]]
}
runtime() { php -n -r '$v=parse_ini_file("/var/local/emhttp/var.ini",false,INI_SCANNER_RAW); echo $v[$argv[1]]??"?";' "$field"; }
listening() {
    if [[ $kind == smb ]]; then ss -H -ltnp 'sport = :445' | grep -Fq '("smbd",pid='
    else
        local f count
        for f in /proc/fs/nfsd/threads /proc/fs/nfs/threads; do
            if [[ -r $f ]]; then read -r count <"$f"; [[ $count =~ ^[1-9][0-9]*$ ]]; return; fi
        done
        return 1
    fi
}
socket_port() { ss -H -ltn "sport = :$1"; }
health
[[ $(runtime) == "$initial" && -z $(socket_port 19447) ]]
[[ ! -e /boot/config/plugins/unraid-cli/recovery/management/active ]]
[[ -z $(ss -Htn state established '( sport = :445 or sport = :2049 )') ]]
if [[ $kind == smb ]]; then listening; else ! listening; [[ -z $(socket_port 2049) && -z $(exportfs -s) ]]; fi
work=$(mktemp -d /run/unraid-network-service.XXXXXXXX)
cd "$work"
pid= dirty=0 exported=0 mounted=0 made_export=0
exportdir=/run/unraid-nfs-e2e-${work##*.}
files=(ident.cfg share.cfg)
meta() { stat -Lc '%u:%g:%a' "$1"; }
# Compare native INI semantics as well as file identities, without emitting
# unrelated settings. Only the one field being toggled may differ.
compatible() {
    local name
    for name in "${files[@]}"; do
        [[ -f /boot/config/$name && ! -L /boot/config/$name && $(meta "/boot/config/$name") == "$(meta "$name.original")" ]] || return 1
        php -n -r '$a=parse_ini_file($argv[1],true,INI_SCANNER_RAW); $b=parse_ini_file($argv[2],true,INI_SCANNER_RAW);
            if(!is_array($a)||!is_array($b)) exit(1);
            unset($a[$argv[3]],$b[$argv[3]]); ksort($a); ksort($b); exit($a===$b?0:1);' "$name.original" "/boot/config/$name" "$field" || return 1
    done
}
restore_files() {
    local name dst tmp observed
    compatible && [[ $(runtime) == "$initial" ]] || return 1
    for name in "${files[@]}"; do
        dst=/boot/config/$name
        if ! cmp -s "$name.original" "$dst"; then
            observed=$(sha256sum <"$dst") || return 1
            tmp=$(mktemp /boot/config/.cli-service-original.XXXXXXXX) || return 1
            cp --preserve=all "$name.original" "$tmp" && [[ $(sha256sum <"$dst") == "$observed" ]] &&
                mv -fT "$tmp" "$dst" || { rm -f -- "$tmp"; return 1; }
        elif [[ $(stat -Lc %y "$dst") != "$(stat -Lc %y "$name.original")" ]]; then touch -m -r "$name.original" "$dst" || return 1; fi
        cmp -s "$name.original" "$dst" && [[ $(meta "$dst") == "$(meta "$name.original")" &&
            $(stat -Lc %y "$dst") == "$(stat -Lc %y "$name.original")" ]] || return 1
    done
    sync -f /boot/config
}
unexport_ours() {
    if ((exported)); then exportfs -u "127.0.0.1:$exportdir" >/dev/null 2>&1 || return 1; exported=0; fi
}
release_mount() {
    if ((mounted)); then
        # Linux can retain export references until the kernel server stops.
        local attempt
        for attempt in {1..25}; do
            if umount "$exportdir" 2>/dev/null; then mounted=0; break; fi
            sleep .2
        done
        ((mounted==0)) || return 1
    fi
    if ((made_export)); then rmdir "$exportdir" || return 1; made_export=0; fi
}
clean() {
    local rc=$?
    trap - EXIT ERR
    set +e
    unexport_ours || rc=1
    if ((dirty)); then
        if stopped && compatible; then
            if [[ $(runtime) != "$initial" ]] || { if [[ $initial == yes ]]; then ! listening; else listening; fi; }; then
                /usr/local/sbin/emcmd "changeShare=Apply&$field=$initial" >rescue.log 2>&1
            fi
            for _ in {1..60}; do
                [[ $(runtime) == "$initial" ]] && { if [[ $initial == yes ]]; then listening; else ! listening; fi; } && break
                sleep .25
            done
            if [[ $(runtime) == "$initial" ]] && { if [[ $initial == yes ]]; then listening; else ! listening; fi; } && restore_files; then dirty=0; fi
        fi
    fi
    release_mount || rc=1
    if [[ -n $pid ]]; then kill "$pid" 2>/dev/null; wait "$pid" 2>/dev/null; fi
    if ((dirty||mounted||exported)); then
        rm -rf -- state operator cli.log agent.log
        printf 'Retained protected baseline at %s; exclusive recovery required\n' "$work" >&2
        exit 1
    fi
    cd /; rm -rf -- "$work"
    exit "$rc"
}
trap clean EXIT
trap 'exit 130' HUP INT TERM
for name in "${files[@]}"; do
    [[ -f /boot/config/$name && ! -L /boot/config/$name ]]
    cp --preserve=all "/boot/config/$name" "$name.original"
done
compatible
smb_probe() {
    local log=$1
    if smbclient -L 127.0.0.1 -N -U '%' --option='client min protocol=SMB3' -m SMB3 -g >"$log" 2>&1; then
        echo 'SMB3 client connected and received the listing response'
    else
        grep -Eq 'session setup failed: NT_STATUS_(ACCESS_DENIED|LOGON_FAILURE)' "$log" || return 1
        echo 'SMB3 server negotiated and denied the anonymous client'
    fi
}
if [[ $kind == smb ]]; then smb_probe smb-before; fi
stage=private-agent
unset HTTP_PROXY HTTPS_PROXY ALL_PROXY http_proxy https_proxy all_proxy
export NO_PROXY=127.0.0.1 no_proxy=127.0.0.1 SSL_CERT_FILE=$work/cert
admin() { "$TEST_AGENT" --state-dir "$work/state" "$@"; }
admin policy set --only-write-domain network >/dev/null
admin token issue --actions "$action" --targets host --out "$work/operator" >/dev/null
openssl req -x509 -nodes -newkey rsa:2048 -days 1 -subj /CN=service-test -addext subjectAltName=IP:127.0.0.1 -keyout key -out cert >/dev/null 2>&1
"$TEST_AGENT" --adapters native --state-dir "$work/state" --listen 127.0.0.1:19447 --tls-cert "$work/cert" --tls-key "$work/key" >agent.log 2>&1 &
pid=$!
ready() { ss -H -ltnp 'sport = :19447' | grep -Fq "pid=$pid,"; }
for _ in {1..60}; do ready && break; kill -0 "$pid"; sleep .2; done
ready
cli() { "$TEST_CLI" --json --server https://127.0.0.1:19447 --token-file "$work/operator" "$@"; }
apply() {
    local value=$1 req wanted=$2 input
    req=$(cat /proc/sys/kernel/random/uuid)
    input=$(jq -cn --arg key "$field" --arg val "$value" '{($key):$val}')
    if ! cli call "$action" --apply --request-id "$req" --input "$input" >"$value.receipt" 2>cli.log; then
        grep -Eo 'agent returned HTTP [0-9]+' cli.log >&2 || true
        return 1
    fi
    cli run lookup "$req" >lookup 2>cli.log
    jq -es 'length==2 and .[0]==.[1]' "$value.receipt" lookup >/dev/null
    result=$(jq -r .status "$value.receipt")
    printf 'request %s run %s; authenticated lookup identical\n' "$req" "$(jq -er '.id|select(test("^[0-9a-f]{64}$"))' "$value.receipt")"
    printf '%s requested %s, receipt=%s, emhttpd flag=%s, kernel/listener=%s\n' "$action" "$value" "$result" "$(runtime)" "$(if listening; then echo on; else echo off; fi)"
    if [[ $result == succeeded ]]; then
        jq -e --arg req "$req" --arg suffix ":listening=$wanted" '.request_id==$req and .results[0].status=="succeeded" and (.results[0].evidence.ref|endswith($suffix))' "$value.receipt" >/dev/null
        [[ $(runtime) == "$value" ]]
    fi
    compatible && health
}
stage=change
dirty=1
want=true
[[ $changed == yes ]] || want=false
apply "$changed" "$want"
if [[ $result == succeeded && $kind == smb ]]; then
    [[ -z $(socket_port 445) ]]
    if smbclient -L 127.0.0.1 -N -U '%' -m SMB3 -g >smb-off 2>&1; then exit 1; fi
    echo 'PASS SMB3 client lost its connection endpoint while disabled'
elif [[ $result == succeeded ]]; then
    stage=client-mount
    listening
    [[ -n $(socket_port 2049) && -z $(exportfs -s) && ! -e $exportdir ]]
    mkdir -m 0755 "$exportdir"; made_export=1
    mount -t tmpfs -o size=1m,mode=0755,nodev,nosuid tmpfs "$exportdir"; mounted=1
    cat /proc/sys/kernel/random/uuid >"$exportdir/proof"; chmod 0444 "$exportdir/proof"
    if exportfs -o ro,root_squash,sync,no_subtree_check,fsid=0 "127.0.0.1:$exportdir"; then exported=1
    else
        if exportfs -s | awk -v dir="$exportdir" '$1==dir{found=1} END{exit !found}'; then exported=1; fi
        exit 1
    fi
    mkdir client
    unshare --mount --propagation private -- /bin/bash -ceu '
        timeout 20 mount -t nfs -o ro,vers=4.1,proto=tcp,soft,timeo=15,retrans=2,retry=0 127.0.0.1:/ "$1/client"
        trap '\''umount "$1/client"'\'' EXIT
        test "$(findmnt -no FSTYPE -T "$1/client/proof")" = nfs4
        cmp -s "$1/client/proof" "$2/proof"
    ' bash "$work" "$exportdir"
    unexport_ours
    [[ -z $(exportfs -s) ]]
    echo 'PASS kernel nfsd served the read-only test file to an independently mounted loopback NFSv4 client'
else
    echo 'OBSERVED requested transition did not produce a successful native listener receipt while the array remained stopped'
fi
forward=$result
stage=restore
want=false
[[ $initial == yes ]] && want=true
apply "$initial" "$want"
[[ $result == succeeded ]]
if [[ $kind == smb ]]; then listening; smb_probe smb-restored
else ! listening; [[ -z $(socket_port 2049) && -z $(exportfs -s) ]]; fi
release_mount
restore_files
dirty=0
health
printf 'RESTORED %s original service, saved configuration bytes, owner, group, mode and mtime; guest HTTP 302 and STOPPED verified\n' "$kind"
if [[ $forward != succeeded ]]; then echo 'SERVICE_TOGGLE_RESTRICTED'; exit 3; fi
echo 'NETWORK_SERVICE_TOGGLE_PASS'
