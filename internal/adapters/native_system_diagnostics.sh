# The parent enters new mount, IPC and PID namespaces before this
# script executes. Everything writable inside the collection root is private.
set -eu
umask 077
work=$1
name=$2
root=$work/root
mount=/sbin/mount
mkdir "$root"
"$mount" -t tmpfs -o size=320m,nosuid,nodev,mode=0700 tmpfs "$root"

readonly_mount() {
    src=$1
    dst=$root$2
    if [ -d "$src" ]; then
        mkdir -p "$dst"
    else
        mkdir -p "${dst%/*}"
        : > "$dst"
    fi
    # A plain bind omits nested mounts. Remount the new view only.
    "$mount" --bind "$src" "$dst"
    "$mount" -o remount,bind,ro,nosuid,nodev "$dst"
}

for path in /bin /sbin /lib /lib64 /usr /etc /sys /var/log /var/local/emhttp /var/lib/pkgtools /boot/config /boot/syslinux /boot/grub /boot/previous /boot/extra; do
    if [ -d "$path" ]; then readonly_mount "$path" "$path"; fi
done
for file in /boot/bz*.sha256; do
    if [ -f "$file" ]; then readonly_mount "$file" "$file"; fi
done
# Only boot logs which upstream actually reads are visible. Its duplicate ZIP
# is written to the disposable directory even if the guest has no /boot/logs.
mkdir -p "$root/boot/logs"
for file in /boot/logs/syslog-previous*; do
    if [ -f "$file" ] && [ ! -L "$file" ]; then readonly_mount "$file" "$file"; fi
done
# The existing procfs retains the host's process view. A read-only bind and
# dropped capabilities protect its files; the private PID namespace prevents
# the child from signalling processes in the host namespace.
readonly_mount /proc /proc
for path in /mnt/*; do
    [ -d "$path" ] && [ ! -L "$path" ] || continue
    case ${path##*/} in remotes|addons|disks) continue;; esac
    case "$(findmnt -n -T "$path" -o FSTYPE)" in xfs|btrfs|zfs|ext4|fuse.shfs|fuseblk) readonly_mount "$path" "$path";; esac
done
mkdir -p "$root/dev" "$root/tmp" "$root/run" "$root/var/tmp" "$root/mnt" "$root/root" "$root/export"
ln -s /run "$root/var/run"
for device in null zero urandom; do
    : > "$root/dev/$device"
    "$mount" --bind "/dev/$device" "$root/dev/$device"
done

# Suppress the WebGUI publication path (including its nginx recovery action).
# These are new files on private tmpfs, never sentinels in the host /tmp.
: > "$root/tmp/publishPaused"
mkdir "$root/tmp/fix.common.problems"
printf '%s\n' '[]' > "$root/tmp/fix.common.problems/errors.json"
# Skip optional third-party collectors and device probes in this read action.
if [ -d "$root/boot/config/plugins" ]; then
    "$mount" -t tmpfs -o size=4k,ro,nosuid,nodev,noexec tmpfs "$root/boot/config/plugins"
fi
if [ -d "$root/sys/bus/usb" ]; then
    "$mount" -t tmpfs -o size=4k,ro,nosuid,nodev,noexec tmpfs "$root/sys/bus/usb"
fi
for program in /usr/bin/lsusb /usr/sbin/lsusb /bin/lsusb /sbin/lsusb /usr/bin/nvidia-smi; do
    if [ -f "$root$program" ]; then "$mount" --bind /dev/null "$root$program"; fi
done

"$mount" --bind "$work/output" "$root/export"
# The native script adds its reports to this directory and packages them all.
stage=$root/${name%.zip}
mkdir -p "$stage/system" "$stage/smart"
# These fixed probes read the kernel's cached USB descriptors and do not open
# or enumerate /dev/bus/usb. SMART commands are never directed to USB.
for d in /sys/bus/usb/devices/*; do
    [ -r "$d/idVendor" ] && [ -r "$d/idProduct" ] || continue
    printf '%s %s:%s\n' "${d##*/}" "$(cat "$d/idVendor")" "$(cat "$d/idProduct")"
done > "$stage/system/usb-sysfs.txt"
# Collect read-only SMART on directly attached PCI NVMe or ATA disks;
# unsupported transports are left out rather than guessed from device names.
for d in /sys/block/*; do
    device=${d##*/}
    case "$device" in *[!a-zA-Z0-9_-]*|'') continue;; esac
    hw=$(readlink -f "$d") || continue
    case "$hw" in */usb[0-9]*/*) continue;; /sys/devices/pci*/nvme/*|/sys/devices/pci*/ata[0-9]*/*) ;; *) continue;; esac
    [ -b "/dev/$device" ] || continue
    # For NVMe use the health log only; ATA's no-check option skips standby
    # disks before generating the extended report.
    case "$hw" in
        */nvme/*) set -- -a;;
        *) set -- -n standby -x;;
    esac
    timeout -s KILL 8 /usr/sbin/smartctl "$@" "/dev/$device" >"$stage/smart/$device.txt" 2>&1 || :
done
cat > "$stage/unraid-agent-collection.txt" <<'SCOPE'
The Unraid Agent ran the native diagnostic collector with read-only guest inputs.
Host processes and interfaces are observed through procfs and local netlink.
USB information comes from cached sysfs IDs. Direct USB probes, external
lookups, service calls and optional third-party collectors were disabled.
SMART reports cover direct PCI NVMe and ATA; standby ATA disks are skipped.
Read-only guest configuration, logs and VM XML remain in the native archive.
SCOPE
# No host sockets or raw device nodes exist in this root. Drop capabilities
# before starting PHP so collection tools cannot mount, load modules or gain
# privilege from installed programs.
cp "$work/socket.filter" "$root/socket.filter"
exec /usr/bin/chroot "$root" /usr/bin/setpriv --seccomp-filter /socket.filter --no-new-privs --bounding-set=-all --inh-caps=-all --ambient-caps=-all /usr/local/emhttp/webGui/scripts/diagnostics "/export/$name"
