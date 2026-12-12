#!/bin/bash
# Source from vm-private-libvirt.sh after it has isolated libvirt and started the target.
# Only the authenticated client callback shares the parent libvirt filesystem.
# /run can have stacked tmpfs mounts. Verify the exact mount that the open
# directory actually resolves to, including its propagation and target.
_console_tmpfs_mount() {
    local dir=$1 fd pid=$BASHPID id
    exec {fd}<"$dir" || { echo "Could not open private mount $dir" >&2; return 1; }
    id=$(awk '$1=="mnt_id:" {print $2}' "/proc/$pid/fdinfo/$fd")
    exec {fd}<&-
    [[ $id =~ ^[0-9]+$ ]] || { echo "Missing effective mount ID for $dir" >&2; return 1; }
    awk -v id="$id" -v dir="$dir" '$1==id && $5==dir && $(NF-2)=="tmpfs" {
        for (i=7;$i!="-";i++) if ($i~/^(shared:|master:|propagate_from:|unbindable$)/) exit 1
        found=1
    } END{if (!found) exit 1}' /proc/self/mountinfo || {
        echo "Expected private tmpfs at $dir, effective mount $id" >&2
        awk -v id="$id" '$1==id{print $5,$6,$(NF-2)}' /proc/self/mountinfo >&2
        return 1
    }
}

_console_parent_namespace() {
    [[ $EUID == 0 && ${UNRAID_VM_E2E:-} == 1 && ${UNRAID_VM_CONSOLE_E2E:-} == 1 ]] || return 1
    [[ $(uname -r) == 6.18.64-Unraid && $(pwd -P) == "${VM_LAB_DIR:-}" ]] || return 1
    [[ $VM_LAB_DIR =~ ^/var/tmp/unraid-cli-build/vm-sandbox\.[[:alnum:]]{8}/attempt\.[[:alnum:]]{8}$ ]] || return 1
    [[ $(findmnt -rn -T "$VM_LAB_DIR" -o SOURCE) == flash/cli-test-build ]] || { echo 'Unexpected scratch dataset' >&2; return 1; }
    local ns outer dir
    for ns in mnt net pid; do
        case $ns in
          mnt) outer=${VM_OUTER_MNT:-} ;;
          net) outer=${VM_OUTER_NET:-} ;;
          pid) outer=${VM_OUTER_PID:-} ;;
        esac
        [[ $outer =~ ^$ns:\[[0-9]+\]$ && $(readlink "/proc/self/ns/$ns") != "$outer" &&
           $(readlink "/proc/1/ns/$ns") == "$(readlink "/proc/self/ns/$ns")" ]] || { echo "Unexpected $ns namespace" >&2; return 1; }
    done
    for dir in /run /tmp /boot/config /etc/libvirt /var/log/libvirt /var/lib/libvirt; do
        _console_tmpfs_mount "$dir" || return 1
    done
    # The private /run excludes the outer udev database. Read the same
    # controller serial and SCSI unit serial page directly from the kernel.
    [[ $(awk '{print $1}' /sys/class/block/nvme0n1/device/serial) == DEVBOOT1 ]] &&
        cmp -s <(printf '\000\200\000\024%-20s' DEVDATA1) /sys/class/block/sda/device/vpd_pg80 ||
        { echo 'Unexpected kernel disk serials' >&2; return 1; }
    [[ $(ip -o link show up | awk -F': ' '{print $2}') == lo && -z $(ip route show default) &&
       -z $(ip -6 route show default) ]] || { echo 'Expected a loopback-only network' >&2; return 1; }
}

_console_child_setup() {
    local relay=$1 assets=$2 port=$3 root=$1/root storage=$1/bzroot
    _console_parent_namespace || { echo 'Expected the installed private libvirt environment' >&2; return 1; }
    [[ $$ == 1 && $(readlink /proc/self/ns/mnt) != "$4" && $(readlink /proc/self/ns/pid) != "$5" &&
       $(readlink /proc/self/ns/net) == "$6" ]]
    _console_tmpfs_mount /run
    [[ $relay =~ ^/run/console-private\.[[:alnum:]]{8}$ ]]
    local dir
    for dir in "$relay" "$root" "$relay/exchange"; do
        [[ -d $dir && ! -L $dir && $(stat -c '%u:%a' "$dir") == 0:700 &&
           $(realpath -- "$dir") == "$dir" ]]
    done
    [[ ! -e $storage && ! -L $storage && -f $assets/stock-auth.sh && -f $assets/stock.sha256 ]]
    # Find the existing loop mapped by the release's rc.S. Never allocate a loop,
    # load a module, change loop flags, or expose a block device inside the chroot.
    local record name loop= size
    for record in /sys/block/loop*/loop/backing_file; do
        [[ -r $record && $(basename -- "$(cat "$record")") == bzmodules ]] || continue
        name=${record#/sys/block/}; name=${name%%/*}
        [[ $name =~ ^loop[0-9]+$ && -b /dev/$name && $(cat "/sys/block/$name/ro") == 1 ]] || continue
        size=$(blockdev --getsize64 "/dev/$name")
        [[ $size == 823185408 ]] || continue
        awk -v dev="$(cat "/sys/block/$name/dev")" '$3 == dev && $5 == "/usr" &&
            $6 ~ /^ro(,|$)/ && $(NF-2) == "squashfs" {found=1}
            END {exit !found}' /proc/self/mountinfo || continue
        [[ -z $loop ]] || { echo 'Multiple candidate release loop devices' >&2; return 1; }
        loop=/dev/$name
    done
    [[ -n $loop ]] || { echo 'Expected the existing read-only stock bzmodules loop' >&2; return 1; }
    printf '%s  %s\n' 826dd6da9768772ddb9f7c4b6d26991ff13125bab7489d5a3ee6e80da3c3d20a "$loop" | sha256sum -c --status
    mount -t tmpfs -o mode=0755,nosuid,nodev,size=320m unraid-cli-console-root "$root"
    [[ -f /boot/bzroot && ! -L /boot/bzroot && $(stat -c %s /boot/bzroot) == 87966572 ]]
    cp /boot/bzroot "$storage"
    printf '%s  %s\n' cc678e9696ada4aa185db42c92f0fd3223f363a86228f6632b32a181e589d1d7 "$storage" | sha256sum -c --status
    # The pinned 7.4.1 main archive starts after the 512-aligned microcode CPIO.
    dd if="$storage" iflag=skip_bytes skip=19522560 status=none | zstd -qdc |
        (cd "$root"; cpio --quiet --no-absolute-filenames -idm)
    rm -f -- "$storage"
    # The pinned CPIO has only dirs, ordinary files and links. No member has
    # a symlink parent. Overlay only these character devices, never /dev itself.
    local name
    for name in null zero random urandom; do
        [[ -c /dev/$name && ! -L $root/dev/$name ]]
        touch -- "$root/dev/$name"
        mount --bind "/dev/$name" "$root/dev/$name"
    done
    mount -t squashfs -o ro,nosuid,nodev "$loop" "$root/usr"
    mount -t proc -o ro,nosuid,nodev,noexec proc "$root/proc"
    mkdir -m 700 "$root/fixture" "$root/exchange"
    mount --bind "$relay/exchange" "$root/exchange"
    if [[ ${UNRAID_VM_INSTALLED_FIREFOX_E2E:-0} == 1 ]]; then
        mount -t tmpfs -o mode=1777,nosuid,nodev,size=1G unraid-cli-console-browser "$root/tmp"
        for name in run-browser.sh browser.cjs read-frame.cjs; do
            install -m 0700 "$assets/$name" "$root/fixture/$name"
        done
        : >"$root/fixture/browser-enabled"
    fi
    install -m 0700 "${BASH_SOURCE[0]}" "$root/fixture/installed-webgui.sh"
    install -m 0700 "$assets/stock-auth.sh" "$root/fixture/stock-auth.sh"
    install -m 0600 "$assets/stock.sha256" "$root/fixture/stock.sha256"
    printf '%s\n' "$4" "$5" "$6" >"$root/fixture/parent-namespaces"
    # Exec chroot as PID 1. Its descendants cannot see outer processes in proc.
    exec env -i PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin \
        LC_ALL=C HOME=/root chroot "$root" /bin/bash /fixture/installed-webgui.sh --serve "$port"
}

# Called by the installed-only branch of stock-auth.sh immediately before setup.
_console_private_root() {
    [[ $EUID == 0 && $(uname -r) == 6.18.64-Unraid && /proc/1/root -ef / ]] || return 1
    [[ $(findmnt -rn -M / -o SOURCE,FSTYPE,PROPAGATION) == "unraid-cli-console-root tmpfs private" ]] || return 1
    [[ $(findmnt -rn -M /usr -o SOURCE) =~ ^/dev/loop[0-9]+$ &&
       $(findmnt -rn -M /usr -o FSTYPE) == squashfs && ,$(findmnt -rn -M /usr -o VFS-OPTIONS), == *,ro,* ]] || return 1
    local -a parent
    mapfile -t parent </fixture/parent-namespaces || return 1
    [[ ${#parent[@]} == 3 && ${parent[0]} =~ ^mnt:\[[0-9]+\]$ && ${parent[1]} =~ ^pid:\[[0-9]+\]$ &&
       ${parent[2]} == "$(readlink /proc/self/ns/net)" && ${parent[0]} != "$(readlink /proc/self/ns/mnt)" &&
       ${parent[1]} != "$(readlink /proc/self/ns/pid)" ]] || return 1
    awk '$5 !~ /^\/(usr|proc|exchange|tmp|dev\/(null|zero|random|urandom))?$/ {bad=1} END {exit bad}' /proc/self/mountinfo || return 1
    if [[ -e /fixture/browser-enabled ]]; then
        [[ $(findmnt -rn -M /tmp -o SOURCE,FSTYPE,PROPAGATION) == 'unraid-cli-console-browser tmpfs private' ]] || return 1
    else
        [[ -z $(findmnt -rn -M /tmp -o SOURCE) ]] || return 1
    fi
    [[ -z $(find /dev -type b -print -quit) && -f /etc/shadow && ! -L /etc/shadow ]] || return 1
    if [[ ${1:-startup} == browser ]]; then
        [[ -f /fixture/browser-enabled && -f /exchange/ready && -s /var/run/nginx.pid ]] || return 1
    else
        [[ ! -e /var/run/nginx.pid ]] || return 1
    fi
    [[ $(ip -o link show up | awk -F': ' '{print $2}') == lo && -z $(ip route show default) &&
       -z $(ip -6 route show default) ]] || { echo 'Expected a loopback-only network' >&2; return 1; }
}

_console_serve() {
    [[ $$ == 1 ]]
    _console_private_root
    source /fixture/stock-auth.sh
    # Preserve the ordinary form, SHA checks and authenticated page assertions.
    _stock_start_webgui --installed-private-root "$1"
    install -m 0600 /run/unraid-console-webgui/ca.pem /exchange/ca.pem
    install -m 0600 /run/unraid-console-webgui/session.jar /exchange/session.jar
    install -m 0600 /run/unraid-console-webgui/verified-origin /exchange/origin
    : >/exchange/ready
    if [[ -e /fixture/browser-enabled ]]; then
        until [[ -f /exchange/browser-request ]]; do sleep .1; done
        _console_private_root browser
        export CONSOLE_INSTALLED_CHROOT=1 CONSOLE_PPM=/exchange/target.ppm CONSOLE_WEBSOCKET=$1
        CONSOLE_PATH=$(cat /exchange/browser-request)
        CONSOLE_ORIGIN=$(cat /exchange/origin)
        export CONSOLE_PATH CONSOLE_ORIGIN CONSOLE_CA=/exchange/ca.pem CONSOLE_COOKIES=/exchange/session.jar
        /bin/bash /fixture/run-browser.sh
        : >/exchange/browser-ok
    fi
    exec sleep infinity
}

# Usage: with_installed_console_webgui <observed websocket port> <callback> [args...]
# Call as a standalone command in the parent test (which uses set -e).
with_installed_console_webgui() (
    set +x
    set -euo pipefail
    umask 077
    [[ $# -ge 2 && $1 =~ ^[1-9][0-9]{0,4}$ && $1 -le 65535 && $1 != 38080 ]]
    local port=$1; shift
    _console_parent_namespace || { echo 'Expected opt-in installed private libvirt namespace' >&2; exit 1; }
    local helper assets relay i supervisor=
    helper=$(realpath -- "${BASH_SOURCE[0]}")
    assets=$(dirname -- "$helper")
    relay=$(mktemp -d /run/console-private.XXXXXXXX)
    trap 'if [[ -n $supervisor ]]; then kill -KILL "$supervisor" 2>/dev/null || :; wait "$supervisor" 2>/dev/null || :; fi
          rm -rf -- "$relay"' EXIT
    mkdir -m 700 "$relay/exchange" "$relay/root"
    unshare --mount --propagation private --pid --fork --kill-child=KILL --mount-proc -- \
        /bin/bash --noprofile --norc "$helper" --prepare "$relay" "$assets" "$port" \
        "$(readlink /proc/self/ns/mnt)" "$(readlink /proc/self/ns/pid)" "$(readlink /proc/self/ns/net)" &
    supervisor=$!
    for ((i=0; i<1200; i++)); do
        [[ ! -f $relay/exchange/ready ]] || break
        kill -0 "$supervisor" 2>/dev/null || { wait "$supervisor"; exit 1; }
        sleep .1
    done
    [[ -f $relay/exchange/ready && -s $relay/exchange/ca.pem && -s $relay/exchange/session.jar ]] ||
        { echo 'Private stock WebGUI did not become ready' >&2; exit 1; }
    IFS= read -r CONSOLE_ORIGIN <"$relay/exchange/origin"
    [[ $CONSOLE_ORIGIN == 'https://127.0.0.1:38080' || $CONSOLE_ORIGIN == 'https://[::1]:38080' ]]
    export CONSOLE_ORIGIN
    export CONSOLE_CA=$relay/exchange/ca.pem CONSOLE_COOKIES=$relay/exchange/session.jar
    if [[ ${UNRAID_VM_INSTALLED_FIREFOX_E2E:-0} == 1 ]]; then
        export CONSOLE_INSTALLED_EXCHANGE=$relay/exchange CONSOLE_WEBGUI_SUPERVISOR=$supervisor
    fi
    "$@"
)

if [[ ${#BASH_SOURCE[@]} == 1 && ${BASH_SOURCE[0]} == "$0" ]]; then
    set +x
    set -euo pipefail
    umask 077
    case ${1:-} in
      --prepare) [[ $# == 7 ]]; shift; _console_child_setup "$@" ;;
      --serve) [[ $# == 2 ]]; _console_serve "$2" ;;
      *) echo 'Source this file from the private libvirt runner' >&2; exit 2 ;;
    esac
fi
