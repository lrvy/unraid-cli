#!/bin/bash
# Run each phase in the real development guest through local-ssh. Keep this
# file next to hardware-pci-inventory.sh; pass the same UUID and the exact same
# Agent/CLI builds after each boot. The Mac coordinator owns guest power, the
# two dedicated ports on isolated QEMU hub 73, and its forwarded HTTP/SSH probes.
# Sequence: prepare, verify-console, swap, external reboot, restore, external reboot, verify,
# cleanup. Each mutation uses a durable request UUID. Its receipt can be
# recovered on retry. Save the verify transcript on the Mac before cleanup.
# A failed observation leaves the private state for review.
set +x
set -Eeuo pipefail
umask 077
export LC_ALL=C
[[ ${UNRAID_RULE_BOOT_E2E:-} == 1 && $EUID == 0 ]]
phase=${1:-}
case $phase in
    prepare|verify-console|swap|restore|verify|cleanup) [[ $# == 2 ]] ;;
    console-private) [[ $# == 3 && $$ == 1 ]] ;;
    *) exit 2 ;;
esac
nonce=$2
[[ $nonce =~ ^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$ ]]
[[ ${TEST_AGENT:-} == /* && -x $TEST_AGENT && ${TEST_CLI:-} == /* && -x $TEST_CLI ]]
script=$(readlink -e "$0")
source "$(dirname "$script")/hardware-pci-inventory.sh"
stage=identity
trap 'printf "FAIL interface-rule boot test at %s/%s, line %d\n" "$phase" "$stage" "$LINENO" >&2' ERR
mgmt=52:54:00:12:34:56
mac_a=00:00:5e:00:53:e1
mac_b=00:00:5e:00:53:e2
cfg=/boot/config/network-rules.cfg
ram=/etc/udev/rules.d/70-persistent-net.rules
marker=/tmp/network-rules.tmp
recovery=/boot/config/plugins/unraid-cli/recovery/interface-rules
latest=$recovery/latest
gen=/lib/udev/rules.d/75-persistent-net-generator.rules
state=/boot/config/.unraid-cli-rule-boot-$nonce
sha() { sha256sum -- "$1" | cut -d' ' -f1; }
meta() { stat -Lc '%u:%g:%a' -- "$1"; }
[[ $(uname -r) == *-Unraid && $(cat /etc/unraid-version) == 'version="7.4.1"' ]]
[[ $(lsblk -dnro SERIAL /dev/nvme0n1) == DEVBOOT1 && $(lsblk -dnro SERIAL /dev/sda) == DEVDATA1 ]]
[[ $(findmnt -no SOURCE,FSTYPE -T /boot/config | xargs) == 'flash/boot zfs' ]]
mapfile -t leaves < <(zpool status -LP flash | awk '$1 ~ /^\/dev\// {print $1}')
[[ ${#leaves[@]} == 1 && -b ${leaves[0]} ]]
[[ $(lsblk -snro TYPE,SERIAL,TRAN "${leaves[0]}" | awk '$1=="disk"{print $2,$3}') == 'DEVBOOT1 nvme' ]]
for ns in mnt pid uts net; do [[ $(readlink "/proc/self/ns/$ns") == "$(readlink "/proc/1/ns/$ns")" ]]; done
[[ $(sha "$gen") == ce2e0c18a350f629fb000ae93f095122ea0cb001b7460f6ab232e00873345d8d ]]
[[ $(sha /lib/udev/write_net_rules) == c83775da022d11cdb0a80a778fab1112646aa02f5817454b353355e1a4159952 ]]
for f in "$cfg" "$ram"; do [[ -f $f && $(readlink -e "$f") == "$f" ]]; done
base_boot=$(cat /proc/sys/kernel/random/boot_id)
# Only the two assigned e1000 ports may have generated Ethernet naming rules.
# Reject management or unrelated Ethernet names before constructing the full input.
pairs() {
    perl -ne '
        next if !/^SUBSYSTEM=="net",/;
        my @n=/(?:^|,)[ \t]*NAME="([^"]+)"/g;
        @n==1 or die "ambiguous name\n"; next unless $n[0] =~ /^eth/;
        $n[0]=~/^eth[1-9][0-9]*$/ or die "unexpected name\n";
        my @m=/(?:^|,)[ \t]*ATTR\{address\}=="([^"]+)"/g;
        @m==1 && ($m[0] eq $ENV{MAC_A} || $m[0] eq $ENV{MAC_B})
            && /(?:^|,)[ \t]*ACTION=="add"/ && /(?:^|,)[ \t]*KERNEL=="eth\*"/
            && /(?:^|,)[ \t]*DRIVERS=="\?\*"/ or die "unexpected PCI rule\n";
        $name{$n[0]}++ && die "duplicate name\n"; $mac{$m[0]}++ && die "duplicate MAC\n";
        print "$n[0] $m[0]\n";
        END { exit 1 unless keys(%name)==2 && keys(%mac)==2 }
    ' -- "$1" | sort
}
export MAC_A=$mac_a MAC_B=$mac_b
health() {
    grep -Fxq 'mdState="STOPPED"' /var/local/emhttp/var.ini
    grep -Fxq 'fsState="Stopped"' /var/local/emhttp/var.ini
    [[ $(basename "$(readlink -e /sys/class/net/eth0/device)") == 0000:00:02.0 &&
       $(basename "$(readlink -e /sys/class/net/eth0/device/driver)") == e1000 &&
       $(ethtool -P eth0) == "Permanent address: $mgmt" &&
       $(cat /sys/class/net/eth0/address) == "$mgmt" &&
       /sys/class/net/eth0/master -ef /sys/class/net/bond0 &&
       /sys/class/net/bond0/master -ef /sys/class/net/br0 &&
       $(cat /sys/class/net/bond0/bonding/slaves) == eth0 &&
       $(cat /sys/class/net/bond0/bonding/active_slave) == eth0 ]]
    php -n -r '$v=parse_ini_file("/var/local/emhttp/network.ini",true,INI_SCANNER_RAW);
        $k=$v["eth0"]??[]; exit(($k["BONDNICS"]??null)==="eth0" && ($k["BRNICS"]??null)==="bond0" ? 0:1);'
    perl -ne 's/\r?\n$//;
        if (/^(IFNAME|BONDNICS|BONDNAME|BRNAME|BRNICS|BONDING|BRIDGING|SYSNICS)(\[\d+\])?="([^"]*)"$/) {
            my $k=$1.($2//""); die "duplicate setting\n" if exists $f{$k}; $f{$k}=$3;
        }
        END { if (exists $f{SYSNICS}) {
            exit 1 unless $f{"IFNAME[0]"} eq "br0" && $f{"BONDNAME[0]"} eq "bond0" &&
                $f{"BRNICS[0]"} eq "bond0" && $f{"BONDNICS[0]"} eq "eth0";
        } else { exit 1 unless $f{BONDING} eq "yes" && $f{BRIDGING} eq "yes" && $f{BONDNICS} eq "eth0"; } }
    ' /boot/config/network.cfg
    local peer remote_port ip port extra
    read -r peer remote_port ip port extra <<<"${SSH_CONNECTION:?dedicated guest SSH session required}"
    [[ -z $extra && $peer == 10.0.2.2 && $port == 22 && $remote_port =~ ^[0-9]+$ ]]
    ip -j -4 address show dev br0 | jq -e --arg ip "$ip" 'any(.[0].addr_info[];.local==$ip)' >/dev/null
    ip -j -4 route get "$peer" from "$ip" | jq -e 'length==1 and .[0].dev=="br0"' >/dev/null
    # The outer invocation checks its original sshd ancestry both sides of the
    # private PID namespace. The child sees the same route and live WebUI.
    if [[ $phase != console-private ]]; then pci_ssh_socket "$ip:$port" "$peer:$remote_port"; fi
    [[ $(curl --noproxy '*' -sS --connect-timeout 2 --max-time 4 -o /dev/null -w '%{http_code}' http://127.0.0.1/) == 302 ]]
    [[ ! -e /boot/config/plugins/unraid-cli/recovery/management/active && ! -L /boot/config/plugins/unraid-cli/recovery/management/active ]]
}
health
if [[ $phase == console-private ]]; then
    private=$3
    [[ $private =~ ^/run/unraid-rule-boot\.[[:alnum:]]{8}/console$ &&
       $(readlink -e "$private") == "$private" && $(meta "$private") == 0:0:700 ]]
    for spec in 4:mnt 5:pid 6:net; do
        fd=${spec%:*}; ns=${spec#*:}
        origin=$(readlink "/proc/self/fd/$fd")
        [[ $origin == "$ns:"* ]]
        if [[ $ns == net ]]; then [[ $origin == "$(readlink "/proc/self/ns/$ns")" ]]
        else [[ $origin != "$(readlink "/proc/self/ns/$ns")" ]]; fi
    done
    exec 4<&- 5<&- 6<&-
    [[ $(findmnt -no PROPAGATION -T /boot) == private ]]
    # Snapshot only the two native files that this private /boot needs. The
    # executable copies and all staged inputs already live on tmpfs in /run.
    cp -p -- "$cfg" "$private/rules.seed"
    cp -- /boot/config/network.cfg "$private/network.seed"
    for point in /boot /tmp /var/tmp; do
        mount -t tmpfs -o mode=0700,nosuid,nodev tmpfs "$point"
        # The release can report both the covered ZFS boot mount and the
        # new tmpfs at the same target. statfs identifies the visible mount.
        [[ $(stat -fc %t "$point") == 1021994 &&
           $(findmnt -no FSTYPE,PROPAGATION -T "$point" | tail -n 1 | xargs) == 'tmpfs private' ]]
    done
    mount --bind /sys /sys
    mount -o remount,bind,ro /sys
    [[ ,$(findmnt -no VFS-OPTIONS -T /sys/class/net/eth0/address | tail -n 1), == *,ro,* ]]
    mkdir -m 0700 /boot/config
    cp -p -- "$private/rules.seed" "$cfg"
    cp -- "$private/network.seed" /boot/config/network.cfg
    state=$private/state
    # The release mounts /run noexec. The authenticated bytes remain
    # readable there after the child installs its private executable tmpfs.
    mkdir -m 0700 /tmp/rules-programs
    TEST_AGENT=/tmp/rules-programs/agent
    TEST_CLI=/tmp/rules-programs/cli
    install -m 0700 "$private/agent" "$TEST_AGENT"
    install -m 0700 "$private/cli" "$TEST_CLI"
    cmp -s "$private/agent" "$TEST_AGENT" && cmp -s "$private/cli" "$TEST_CLI"
    [[ -x $TEST_AGENT && -x $TEST_CLI ]]
    [[ ! -e $marker && ! -L $marker ]]
fi
if [[ $phase == prepare && ! -e $state && ! -L $state ]]; then mkdir -m 0700 -- "$state"; fi
[[ $(readlink -e "$state") == "$state" && -d $state && $(meta "$state") == 0:0:700 ]]
exec 8<"$state"
flock -n 8
# Agent startup resumes searches in its native spool. Hold the spool lock if
# another test has created one; this fixture only needs its network adapters.
spool=/var/tmp/.unraid-cli-search
if [[ -e $spool || -L $spool ]]; then
    [[ -d $spool && ! -L $spool ]]
    exec 9<"$spool"
    flock -n 9
fi
work=$(mktemp -d /run/unraid-rule-boot.XXXXXXXX)
pid=
finish() {
    local rc=$?
    trap - EXIT ERR
    if [[ -n $pid ]]; then kill "$pid" 2>/dev/null || :; wait "$pid" 2>/dev/null || :; fi
    rm -rf -- "$work"
    exit "$rc"
}
trap finish EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM
cd "$state"
stage=fixture
# Output fixed stable identity ordered by permanent MAC, independent of ethN.
# Save BDF + physical devpath; udev reports the current net name separately.
inventory() {
    local mac dev name bdf syspath bridge child found
    for mac in "$mac_a" "$mac_b"; do
        found=0
        for dev in /sys/class/net/eth*; do
            [[ -e $dev/device && $(cat "$dev/address") == "$mac" ]] || continue
            name=${dev##*/}
            [[ $name =~ ^eth[1-9][0-9]*$ && $(ethtool -P "$name") == "Permanent address: $mac" ]]
            syspath=$(readlink -e "$dev/device")
            bdf=${syspath##*/}
            bridge=${syspath%/*}
            [[ $bdf =~ ^0000:[0-9a-f]{2}:[0-9a-f]{2}\.[0-7]$ && $bdf != 0000:00:02.0 &&
               -f $bridge/class && $(cat "$bridge/class") == 0x060400 &&
               $(cat "$syspath/class") == 0x020000 && $(cat "$syspath/vendor") == 0x8086 &&
               $(basename "$(readlink -e "$syspath/driver")") == e1000 && ! -e $syspath/physfn ]]
            ethtool -i "$name" | grep -Fxq "bus-info: $bdf"
            [[ $(udevadm info --query=path --path="$dev") == "${syspath#/sys}/net/$name" ]]
            pci_idle_link "$name"
            printf '%s %s %s %s\n' "$mac" "$name" "$bdf" "$syspath"
            ((found+=1))
        done
        [[ $found == 1 ]]
    done
}
inventory >"$work/links"
awk '{print $1,$3,$4}' "$work/links" >"$work/identity"
awk '{print $2,$1}' "$work/links" | sort >"$work/kernel"
pairs "$ram" >"$work/ram"
cmp -s "$work/ram" "$work/kernel"
builds() { sha "$TEST_AGENT"; sha "$TEST_CLI"; }
present() { [[ -e $1 || -L $1 ]]; }
# Per-boot st_dev can change. Compare inodes on the verified flash/boot
# dataset, ownership, mode, link count, size, mtime and every regular byte.
stamp() { stat -Lc '%i|%u:%g:%a|%h|%s|%y' -- "$1"; }
pointer() {
    local p=$1
    [[ -f $p && $(readlink -e "$p") == "$p" && $(wc -c <"$p") == 36 && $(stat -c %h "$p") == 1 ]]
    [[ $(<"$p") =~ ^[a-f0-9]{8}-[a-f0-9]{4}-4[a-f0-9]{3}-[89ab][a-f0-9]{3}-[a-f0-9]{12}$ ]]
    stamp "$p"; sha "$p"
}
entry_names() (
    shopt -s nullglob dotglob
    local item name
    for item in "$1"/*; do
        name=${item##*/}
        if [[ $name != "${2:-.}" && $name != "${3:-.}" && $name != "${4:-.}" ]]; then printf '%s\0' "$name"; fi
    done | sort -z
)
foreign_names() {
    if present "$recovery"; then
        [[ -d $recovery && $(readlink -e "$recovery") == "$recovery" ]]
        entry_names "$recovery" latest "${1:-.}" "${2:-.}"
    fi
}
baseline_pointer() {
    if present "$latest"; then pointer "$latest"; else echo absent; fi
}
checkpoint_tree() {
    local dir=$1 before=$2 after=$3 journal=$1/checkpoint.json held=$1/apply.previous
    [[ -d $dir && $(readlink -e "$dir") == "$dir" && $(meta "$dir") == 0:0:700 ]]
    entry_names "$dir" | cmp -s - <(printf '%s\0' apply.previous checkpoint.json)
    [[ -f $journal && ! -L $journal && $(meta "$journal") == 0:0:600 && $(stat -c %h "$journal") == 1 &&
       -f $held && ! -L $held && $(meta "$held") == "$(<original.meta)" && $(stat -c %h "$held") == 1 ]]
    cmp -s "$held" "$before.cfg"
    local uid gid mode
    IFS=: read -r uid gid mode <original.meta
    jq -e --arg before "$(sha "$before.cfg")" --arg after "$(sha "$after.cfg")" \
        --argjson uid "$uid" --argjson gid "$gid" --argjson mode "$((8#$mode))"         '.Before.Hash==$before and .Before.UID==$uid and .Before.GID==$gid and .Before.Mode==$mode and .After==$after' "$journal" >/dev/null
    jq -er .Before.Data "$journal" | base64 -d | cmp -s "$before.cfg" -
    stamp "$dir"; stamp "$journal"; sha "$journal"; stamp "$held"; sha "$held"
}

if [[ $phase == prepare && ! -f baseline.ok ]]; then
    [[ ! -e swap.receipt && ! -e restore.receipt && ! -e $marker && ! -L $marker ]]
    exec 7</boot/config
    flock -n 7
    foreign_names >baseline.entries
    baseline_pointer >baseline.pointer
    if present "$latest"; then
        stat -Lc '%u:%g:%a|%s|%y' "$latest" >baseline.latest.attrs
        cp --preserve=all -- "$latest" baseline.latest
        cmp -s baseline.latest "$latest"
        [[ $(meta baseline.latest) == "$(meta "$latest")" && $(stat -Lc %y baseline.latest) == "$(stat -Lc %y "$latest")" ]]
    else
        [[ ! -e baseline.latest && ! -L baseline.latest ]]
    fi
    baseline_pointer >"$work/before.pointer"
    cmp -s "$work/before.pointer" baseline.pointer
    exec 7<&-
    pairs "$cfg" >"$work/saved"
    cmp -s "$work/kernel" "$work/saved"
    cp -- "$cfg" original.cfg
    chmod 0600 original.cfg
    touch -m -r "$cfg" original.cfg
    meta "$cfg" >original.meta
    cp "$work/identity" identity
    cp "$work/kernel" original.map
    a=$(awk -v m="$mac_a" '$2==m{print $1}' original.map)
    b=$(awk -v m="$mac_b" '$2==m{print $1}' original.map)
    NAME_A=$a NAME_B=$b perl -pe '
        if (/^SUBSYSTEM=="net",/ && /ATTR\{address\}=="\Q$ENV{MAC_A}\E"/) {
            s/(,\s*NAME=")\Q$ENV{NAME_A}\E"/${1}$ENV{NAME_B}"/ == 1 or die "first NAME missing\n";
        } elsif (/^SUBSYSTEM=="net",/ && /ATTR\{address\}=="\Q$ENV{MAC_B}\E"/) {
            s/(,\s*NAME=")\Q$ENV{NAME_B}\E"/${1}$ENV{NAME_A}"/ == 1 or die "second NAME missing\n";
        }
    ' original.cfg >swapped.cfg
    pairs swapped.cfg >swapped.map
    [[ $(sha original.cfg) != "$(sha swapped.cfg)" ]]
    printf '%s\n' "$base_boot" >boot0
    cat /proc/sys/kernel/random/uuid >swap.request
    cat /proc/sys/kernel/random/uuid >restore.request
    builds >builds.sha
    touch baseline.ok
    sync -f baseline.ok
fi
[[ -f baseline.ok && ! -L baseline.ok ]]
cmp -s "$work/identity" identity
builds >"$work/builds"
cmp -s "$work/builds" builds.sha
[[ $(meta "$cfg") == "$(<original.meta)" ]]
if [[ $phase == verify-console ]]; then
    stage=private-console
    [[ ! -e $marker && ! -L $marker ]]
    cmp -s original.cfg "$cfg"
    cmp -s original.map "$work/kernel"
    # State and CLI binaries held in /run survive the child's mount of private
    # /boot and /tmp. Never pass the persistent outer token to the child.
    private=$work/console
    mkdir -m 0700 "$private" "$private/state"
    cp -- original.cfg swapped.cfg original.map swapped.map original.meta identity builds.sha baseline.ok "$private/state/"
    cat /proc/sys/kernel/random/uuid >"$private/state/swap.request"
    install -m 0700 "$TEST_AGENT" "$private/agent"
    install -m 0700 "$TEST_CLI" "$private/cli"
    rule_signature() { stat -Lc '%d:%i:%u:%g:%a:%s:%y:%z' "$cfg"; sha "$cfg"; }
    checkpoint_signature() {
        local latest=/boot/config/plugins/unraid-cli/recovery/interface-rules/latest
        if [[ -e $latest || -L $latest ]]; then
            [[ -f $latest && $(readlink -e "$latest") == "$latest" ]]
            stat -Lc '%d:%i:%u:%g:%a:%s:%y:%z' "$latest"
            sha "$latest"
        else echo absent; fi
    }
    rule_signature >"$work/outer.cfg"
    checkpoint_signature >"$work/outer.latest"
    exec 4</proc/self/ns/mnt 5</proc/self/ns/pid 6</proc/self/ns/net
    rc=0
    unshare --mount --pid --fork --mount-proc --kill-child=KILL --propagation private \
        /bin/bash "$script" console-private "$nonce" "$private" || rc=$?
    exec 4<&- 5<&- 6<&-
    stage=outer-console-readback
    [[ ! -e $marker && ! -L $marker && $(cat /proc/sys/kernel/random/boot_id) == "$base_boot" ]]
    rule_signature >"$work/after.cfg"
    checkpoint_signature >"$work/after.latest"
    cmp -s "$work/outer.cfg" "$work/after.cfg"
    cmp -s "$work/outer.latest" "$work/after.latest"
    inventory >"$work/after.links"
    cmp -s "$work/links" "$work/after.links"
    pairs "$ram" >"$work/after.ram"
    cmp -s original.map "$work/after.ram"
    health
    ((rc==0)) || exit "$rc"
    printf 'NETWORK_RULES_CONSOLE_PASS boot=%s outer rules=%s, metadata, absent marker, recovery pointer, PCI names, SSH and HTTP 302 preserved\n' "$base_boot" "$(sha "$cfg")"
    exit 0
fi
stage=agent
unset HTTP_PROXY HTTPS_PROXY ALL_PROXY http_proxy https_proxy all_proxy
export NO_PROXY=127.0.0.1 no_proxy=127.0.0.1 SSL_CERT_FILE=$work/cert
if [[ ( $phase == prepare || $phase == console-private ) && ! -e operator ]]; then
    "$TEST_AGENT" --state-dir "$state/agent-state" policy set --only-write-domain network >/dev/null
    "$TEST_AGENT" --state-dir "$state/agent-state" token issue --out "$state/operator" \
        --actions network.interface_rules.get,network.interface_rules.update --targets host >/dev/null
fi
[[ -f operator && ! -L operator && $(meta operator) == 0:0:600 ]]
openssl req -x509 -nodes -newkey rsa:2048 -days 1 -subj /CN=rules-boot -addext 'subjectAltName=IP:127.0.0.1' -keyout "$work/key" -out "$SSL_CERT_FILE" >/dev/null 2>&1
listen() { ss -H -lnpt 'sport = :19447'; }
ready() { listen | awk -v pid="$pid" '$4=="127.0.0.1:19447"&&index($0,"pid="pid","){ok++} END{exit !(NR==1&&ok==1)}'; }
[[ -z $(listen) ]]
"$TEST_AGENT" --adapters native --state-dir "$state/agent-state" --listen 127.0.0.1:19447 --tls-cert "$SSL_CERT_FILE" --tls-key "$work/key" >"$work/agent.log" 2>&1 &
pid=$!
for _ in {1..100}; do ready && break; kill -0 "$pid"; sleep .1; done
ready
cli() { "$TEST_CLI" --json --server https://127.0.0.1:19447 --token-file "$state/operator" "$@"; }
map_json() { jq -Rn '[inputs|split(" ")|{interface:.[0],mac:.[1]}]|{rules:.}' <"$1"; }
status_check() {
    local saved=$1 live=$2 pending=$3
    cmp -s "$saved.cfg" "$cfg"
    if [[ $pending == true ]]; then [[ -f $marker && ! -L $marker && ! -s $marker ]]; else [[ ! -e $marker && ! -L $marker ]]; fi
    inventory >"$work/live"
    awk '{print $1,$3,$4}' "$work/live" >"$work/observed-identity"
    cmp -s "$work/observed-identity" identity
    awk '{print $2,$1}' "$work/live" | sort >"$work/current"
    cmp -s "$live.map" "$work/current"
    pairs "$ram" >"$work/current"
    cmp -s "$live.map" "$work/current"
    cli call network.interface_rules.get >"$work/status"
    jq -e --arg boot "$base_boot" --arg digest "$(sha "$cfg")" --arg pending "$pending" \
        --argjson saved "$(map_json "$saved.map")" --argjson live "$(map_json "$live.map")" '
        .values as $v | $v.boot_id==$boot and $v["saved.sha256"]==$digest and $v.reboot_required==$pending
        and all($saved.rules[]; $v["saved."+.interface]==.mac) and all($live.rules[]; $v["running."+.interface]==.mac)' "$work/status" >/dev/null
    [[ $(meta "$cfg") == "$(<original.meta)" ]]
    health
    printf 'boot=%s pending=%s saved=%s kernel-and-udev=%s checksum=%s\n' "$base_boot" "$pending" "$saved" "$live" "$(sha "$cfg")"
    cat "$work/live"
}
receipt() {
    local move=$1 after=$2 req
    req=$(<"$move.request")
    cli run lookup "$req" >"$work/lookup"
    jq -es --arg req "$req" --arg digest "$(sha "$after.cfg")" 'length==2 and .[0]==.[1] and (.[0]|
        .request_id==$req and .action=="network.interface_rules.update" and .targets==["host"] and .status=="succeeded" and
        (.results|length)==1 and .results[0].target=="host" and .results[0].status=="succeeded" and .results[0].evidence.ref==$digest)' \
        "$move.receipt" "$work/lookup" >/dev/null
    printf 'receipt %s %s %s\n' "$move" "$req" "$(sha "$after.cfg")"
}
apply() {
    local move=$1 before=$2 after=$3 req
    req=$(<"$move.request")
    if cmp -s "$cfg" "$before.cfg"; then
        status_check "$before" "$before" false
        if [[ $phase != console-private ]]; then
            if [[ $move == swap ]]; then
                baseline_pointer >"$work/prior.pointer"
                cmp -s "$work/prior.pointer" baseline.pointer
                foreign_names >"$work/prior.entries"
            else
                pointer "$latest" >"$work/prior.pointer"
                cmp -s "$work/prior.pointer" swap.pointer
                foreign_names "$(<swap.checkpoint)" >"$work/prior.entries"
            fi
            cmp -s "$work/prior.entries" baseline.entries
        fi
        cli call network.interface_rules.update --apply --request-id "$req" --input "$(map_json "$after.map")" \
            >"$work/receipt" 2>"$work/request.log"
    else
        # A previous SSH invocation may have lost its response after dispatch.
        status_check "$after" "$before" true
        cli run lookup "$req" >"$work/receipt"
    fi
    cp "$work/receipt" "$move.receipt"
    receipt "$move" "$after"
    status_check "$after" "$before" true
    local id
    exec 7</boot/config
    flock -n 7
    pointer "$latest" >"$work/seen.pointer"
    id=$(<"$latest")
    checkpoint_tree "$recovery/$id" "$before" "$after" >"$work/seen.tree"
    if [[ -e $move.checkpoint ]]; then
        [[ $(<"$move.checkpoint") == "$id" ]]
        cmp -s "$move.pointer" "$work/seen.pointer"
        cmp -s "$move.tree" "$work/seen.tree"
    else
        cp -- "$work/seen.pointer" "$move.pointer"; cp -- "$work/seen.tree" "$move.tree"
        printf '%s\n' "$id" >"$move.checkpoint"
    fi
    if [[ $phase != console-private ]]; then
        if [[ $move == swap ]]; then foreign_names "$id" >"$work/seen.entries"
        else [[ $id != "$(<swap.checkpoint)" ]]; foreign_names "$id" "$(<swap.checkpoint)" >"$work/seen.entries"; fi
        cmp -s "$work/seen.entries" baseline.entries
    fi
    exec 7<&-
    printf 'checkpoint %s %s verified, source=%s tree=%s\n' "$move" "$id" "$(sha "$before.cfg")" "$(sha "$move.tree")"
    if [[ $move == swap ]]; then
        echo 'Console rollback before next boot: verify latest still equals the swap checkpoint above and current rules match its target hash, then run unraid-agent interface-rules-restore.'
    else
        # The real network action creates a new inode and timestamp. Guard the final
        # fixture timestamp adjustment by the precise restored inode and mtime.
        stat -Lc '%i|%u:%g:%a|%y' "$cfg" >restore.signature
    fi
    sync -f "$move.receipt"
}
# A cleanup approval is durable only after the shared pointer and directory
# set have returned to baseline and both quarantined trees were checked whole.
# On retry an absent private member is allowed; a changed survivor never is.
approval_digest() {
    printf '%s\n' "$nonce" "$(<swap.checkpoint)" "$(<restore.checkpoint)" \
        "$(sha swap.tree)" "$(sha restore.tree)" "$(sha restore.pointer)" \
        "$(sha baseline.pointer)" "$(sha baseline.entries)" "$(<retired.inode)" | sha256sum | cut -d' ' -f1
}
finish_retirement() {
    local q=$1 a=$2 b=$3 move id dir child line held name
    [[ -f cleanup.approved && ! -L cleanup.approved && $(<cleanup.approved) == "$(approval_digest)" ]]
    foreign_names >"$work/remaining"
    cmp -s "$work/remaining" baseline.entries
    [[ ! -e $recovery/$a && ! -L $recovery/$a && ! -e $recovery/$b && ! -L $recovery/$b ]]
    if [[ $(<baseline.pointer) == absent ]]; then
        [[ ! -e $latest && ! -L $latest ]]
    else
        [[ ! -L $latest && $latest -ef baseline.latest &&
           $(sha "$latest") == "$(tail -n1 baseline.pointer)" &&
           $(stat -Lc '%u:%g:%a|%s|%y' "$latest") == "$(<baseline.latest.attrs)" ]]
    fi
    if ! present "$q"; then return 0; fi
    [[ $(readlink -e "$q") == "$q" && $(meta "$q") == 0:0:700 && $(stat -c %i "$q") == "$(<retired.inode)" ]]
    entry_names "$q" latest "$a" "$b" | cmp -s - /dev/null
    if present "$q/latest"; then
        pointer "$q/latest" >"$work/held.pointer"
        cmp -s "$work/held.pointer" restore.pointer
    fi
    for move in swap restore; do
        dir=$q/$(<"$move.checkpoint")
        if ! present "$dir"; then continue; fi
        [[ -d $dir && ! -L $dir && $(stamp "$dir" | cut -d'|' -f1-2) == "$(head -n1 "$move.tree" | cut -d'|' -f1-2)" ]]
        entry_names "$dir" apply.previous checkpoint.json | cmp -s - /dev/null
        for child in checkpoint.json apply.previous; do
            if ! present "$dir/$child"; then continue; fi
            if [[ $child == checkpoint.json ]]; then line=2; else line=4; fi
            [[ -f $dir/$child && ! -L $dir/$child && $(stamp "$dir/$child") == "$(sed -n "${line}p" "$move.tree")" &&
               $(sha "$dir/$child") == "$(sed -n "$((line+1))p" "$move.tree")" ]]
        done
    done
    for id in "$a" "$b"; do
        dir=$q/$id
        if [[ -d $dir ]]; then
            rm -f -- "$dir/apply.previous" "$dir/checkpoint.json"
            rmdir -- "$dir"
        fi
    done
    rm -f -- "$q/latest"
    rmdir -- "$q"
    sync -f "$state"
}
# Restore the pre-test recovery pointer and remove only this test's two UUID
# directories. Quarantine is on the same filesystem; no-clobber publication
# preserves a racing writer. An interrupted move can be resumed with cleanup.
cleanup_checkpoints() {
    local a b quarantine=$state/retired move id dir before after
    a=$(<swap.checkpoint); b=$(<restore.checkpoint)
    [[ $a != "$b" ]]
    for id in "$a" "$b"; do
        [[ $id =~ ^[a-f0-9]{8}-[a-f0-9]{4}-4[a-f0-9]{3}-[89ab][a-f0-9]{3}-[a-f0-9]{12}$ ]]
    done
    exec 7</boot/config
    flock -n 7
    foreign_names "$a" "$b" >"$work/remaining"
    cmp -s "$work/remaining" baseline.entries
    if present cleanup.approved; then
        finish_retirement "$quarantine" "$a" "$b"
        exec 7<&-
        echo 'completed previously verified checkpoint retirement'
        return
    fi
    if ! present "$quarantine"; then mkdir -m 0700 -- "$quarantine"; fi
    [[ $(readlink -e "$quarantine") == "$quarantine" && $(meta "$quarantine") == 0:0:700 ]]
    for move in swap restore; do
        id=$(<"$move.checkpoint")
        if [[ $move == swap ]]; then before=original; after=swapped; else before=swapped; after=original; fi
        dir=$recovery/$id
        if present "$quarantine/$id"; then
            ! present "$dir" || return 1
            dir=$quarantine/$id
        fi
        checkpoint_tree "$dir" "$before" "$after" >"$work/observed.tree"
        cmp -s "$work/observed.tree" "$move.tree"
    done
    if [[ $(<baseline.pointer) == absent ]]; then
        [[ ! -e baseline.latest && ! -L baseline.latest ]]
    else
        [[ -f baseline.latest && ! -L baseline.latest && $(sha baseline.latest) == "$(tail -n1 baseline.pointer)" &&
           $(stat -Lc '%u:%g:%a|%s|%y' baseline.latest) == "$(<baseline.latest.attrs)" ]]
    fi
    if ! present "$quarantine/latest"; then
        pointer "$latest" >"$work/observed.pointer"
        cmp -s "$work/observed.pointer" restore.pointer
        mv -nT -- "$latest" "$quarantine/latest"
    fi
    pointer "$quarantine/latest" >"$work/observed.pointer"
    cmp -s "$work/observed.pointer" restore.pointer
    if [[ -f baseline.latest ]]; then
        [[ ! -L baseline.latest && $(sha baseline.latest) == "$(tail -n1 baseline.pointer)" &&
           $(stat -Lc '%u:%g:%a|%s|%y' baseline.latest) == "$(<baseline.latest.attrs)" ]]
        # The parent directory is locked for cooperating native/console calls.
        # link(2) publishes the saved bytes/owner/mode/mtime without replacement.
        if ! present "$latest"; then ln -- baseline.latest "$latest"; fi
        [[ ! -L $latest && $latest -ef baseline.latest ]]
        cmp -s "$latest" baseline.latest
        [[ $(sha "$latest") == "$(tail -n1 baseline.pointer)" &&
           $(stat -Lc '%u:%g:%a|%s|%y' "$latest") == "$(<baseline.latest.attrs)" ]]
    else
        [[ $(<baseline.pointer) == absent && ! -e $latest && ! -L $latest ]]
    fi
    for move in swap restore; do
        id=$(<"$move.checkpoint")
        if [[ $move == swap ]]; then before=original; after=swapped; else before=swapped; after=original; fi
        if ! present "$quarantine/$id"; then mv -nT -- "$recovery/$id" "$quarantine/$id"; fi
        [[ ! -e $recovery/$id && ! -L $recovery/$id ]]
        checkpoint_tree "$quarantine/$id" "$before" "$after" >"$work/observed.tree"
        cmp -s "$work/observed.tree" "$move.tree"
    done
    foreign_names >"$work/remaining"
    cmp -s "$work/remaining" baseline.entries
    if [[ -f baseline.latest ]]; then [[ $latest -ef baseline.latest && ! -L $latest ]]
    else [[ ! -e $latest && ! -L $latest ]]; fi
    sync -f "$recovery"
    stat -c %i "$quarantine" >retired.inode
    approval_digest >cleanup.approval.tmp
    sync -f cleanup.approval.tmp
    mv -nT -- cleanup.approval.tmp cleanup.approved
    sync -f cleanup.approved
    finish_retirement "$quarantine" "$a" "$b"
    exec 7<&-
    printf 'reclaimed only checkpoints %s and %s; original latest state restored\n' "$a" "$b"
}
stage=$phase
case $phase in
console-private)
    status_check original original false
    apply swap original swapped
    "$TEST_AGENT" interface-rules-restore >"$work/local-result"
    jq -e --arg hash "$(sha original.cfg)" '.ref==$hash' "$work/local-result" >/dev/null
    status_check original original true
    printf 'PRIVATE_CONSOLE restored digest=%s metadata=%s pending=true; PCI names and permanent MACs remained live\n' "$(sha "$cfg")" "$(meta "$cfg")"
    ;;
prepare)
    [[ $base_boot == "$(<boot0)" ]]
    status_check original original false
    printf 'PREPARED %s boot=%s rules=%s metadata=%s\n' "$nonce" "$base_boot" "$(sha "$cfg")" "$(<original.meta)"
    cat identity
    printf 'private state=%s owner:group:mode=%s operator=%s\n' "$state" "$(meta "$state")" "$(meta operator)"
    ;;
swap)
    [[ $base_boot == "$(<boot0)" ]]
    apply swap original swapped
    echo 'SWAP_STAGED live names unchanged; coordinator may now perform first normal reboot'
    ;;
restore)
    [[ -f swap.receipt && $base_boot != "$(<boot0)" ]]
    receipt swap swapped
    if [[ -f boot1 ]]; then [[ $base_boot == "$(<boot1)" ]]; else printf '%s\n' "$base_boot" >boot1; fi
    apply restore swapped original
    printf 'RESTORE_STAGED boot=%s live names swapped; coordinator may now perform second normal reboot\n' "$base_boot"
    ;;
verify|cleanup)
    [[ -f restore.receipt && $base_boot != "$(<boot0)" && $base_boot != "$(<boot1)" ]]
    receipt swap swapped
    receipt restore original
    status_check original original false
    # The HTTP receipts above certify what the native Agent saved; restoring the
    # original mtime is fixture cleanup after two observed boots. Lock out other
    # CLI writers and pin the verified inode so this touch cannot hit a new path.
    exec 7</boot/config
    flock -n 7
    exec 6<"$cfg"
    held=/proc/$$/fd/6
    [[ ! -L $cfg && $cfg -ef $held && $(meta "$held") == "$(<original.meta)" ]]
    cmp -s original.cfg "$held"
    if [[ $(stat -Lc %y "$held") != "$(stat -Lc %y original.cfg)" ]]; then
        [[ $phase == verify && $(stat -Lc '%i|%u:%g:%a|%y' "$held") == "$(<restore.signature)" ]]
        touch -m -r original.cfg "$held"
        sync -f "$held"
    fi
    [[ $cfg -ef $held && $(stat -Lc %y "$cfg") == "$(stat -Lc %y original.cfg)" ]]
    cmp -s original.cfg "$cfg"
    exec 6<&- 7<&-
    printf 'fixture restored original rules mtime %s after native boot observations\n' "$(stat -Lc %y "$cfg")"
    if [[ $phase == verify ]]; then
        printf '%s\n' "$base_boot" >verified.boot
        sync -f verified.boot
        printf 'NETWORK_INTERFACE_RULES_BOOT_PASS boot0=%s boot1=%s boot2=%s rules=%s metadata=%s\n' \
            "$(<boot0)" "$(<boot1)" "$base_boot" "$(sha "$cfg")" "$(<original.meta)"
    else
        [[ -f verified.boot && $(<verified.boot) == "$base_boot" ]]
        kill "$pid"; wait "$pid" || :; pid=
        cleanup_checkpoints
        cd /
        [[ -d $state && ! -L $state && $(meta "$state") == 0:0:700 && $state -ef /proc/$$/fd/8 ]]
        rm -rf -- "$state"
        echo 'CLEANED private test state and token, reclaimed both fixture checkpoints. No fixture devices were removed.'
    fi
    ;;
esac
