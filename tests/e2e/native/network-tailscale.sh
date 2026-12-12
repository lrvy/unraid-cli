#!/bin/bash
# Requires the two release archives and tailscale.plg under TEST_TAILSCALE_MATERIAL.
# Run with TEST_AGENT and TEST_CLI in the disposable Unraid 7.4.1 development VM.
set +x
set -Eeuo pipefail
umask 077
stage=identity
trap 'printf "FAIL Tailscale acceptance at %s, line %s\n" "$stage" "$LINENO" >&2' ERR
version=2026.12.05.0522
daemon_version=1.106.4
cli_archive=tailscale_${daemon_version}_amd64.tgz
utils_name=unraid-tailscale-utils-${version}-noarch-1
plg_sum=f555bb5a47c689f67c454f8906aeeffa8a5bccbb72ad37bcc0590ff78b700704
binary_sum=b2ed0c7b6109669d690ceef57e9112a0fc24f45c5cafacdc2ae999a91d1050f1
utils_sum=6ec09ac9e73806a3ded2779f4ae3560c82d7f4e5f0761a4667f6990440ee3fb9
check_digest() { [[ $(sha256sum -- "$2" | cut -d' ' -f1) == "$1" ]]; }
if [[ $# == 0 ]]; then
    : "${TEST_AGENT:?}" "${TEST_CLI:?}" "${TEST_TAILSCALE_MATERIAL:?}"
    [[ $EUID == 0 && -x $TEST_AGENT && -x $TEST_CLI && $(uname -r) == 6.18.64-Unraid ]]
    grep -qx 'version="7.4.1"' /etc/unraid-version
    grep -Eq '^mdState="?STOPPED"?$' /var/local/emhttp/var.ini
    for serial in DEVBOOT1 DEVDATA1; do
        lsblk -nd -o SERIAL | awk -v want="$serial" '$1==want{n++}END{exit !(n==1)}'
    done
    check_digest "$plg_sum" "$TEST_TAILSCALE_MATERIAL/tailscale.plg"
    check_digest "$binary_sum" "$TEST_TAILSCALE_MATERIAL/$cli_archive"
    check_digest "$utils_sum" "$TEST_TAILSCALE_MATERIAL/$utils_name.txz"
    check_digest cc678e9696ada4aa185db42c92f0fd3223f363a86228f6632b32a181e589d1d7 /boot/bzroot
    snapshot() {
        local p
        for p in /boot/config/plugins/tailscale{,.plg} /var/log/plugins/tailscale.plg \
                 "/var/log/packages/$utils_name" /usr/local/emhttp/plugins/tailscale \
                 /usr/local/sbin/tailscale{,d} /run/tailscale/tailscaled.sock; do
            if [[ -e $p || -L $p ]]; then stat -c '%n|%F|%i|%s|%y' "$p"; else printf 'absent %s\n' "$p"; fi
        done
        pgrep -x tailscaled || true
        ip -j -d link show | jq -c '[.[]|select(.ifname=="tailscale1")|{ifindex,ifname,link_type}]'
        cat /proc/sys/net/ipv4/ip_forward /proc/sys/net/ipv6/conf/all/forwarding
    }
    before=$(snapshot)
    scratch=$(mktemp -d /var/tmp/unraid-tailscale.XXXXXXXX)
    trap 'rmdir -- "$scratch"' EXIT
    exec 7</proc/self/ns/net 8</proc/self/ns/mnt
    rc=0
    unshare --mount --net --pid --uts --ipc --fork --mount-proc --kill-child=KILL --propagation private \
        /bin/bash "$(realpath "$0")" --isolate "$scratch" || rc=$?
    [[ $(snapshot) == "$before" ]]
    echo 'PASS original guest plugin registration, installed paths, daemon PIDs and socket retained'
    ((rc == 0)) || exit "$rc"
    echo NETWORK_TAILSCALE_ACCEPTANCE_PASS
    exit
fi

if [[ ${1-} == --isolate ]]; then
    stage=isolation
    [[ $# == 2 && $$ == 1 && $2 == /var/tmp/unraid-tailscale.* ]]
    [[ $(readlink /proc/self/fd/7) == net:* && $(readlink /proc/self/fd/8) == mnt:* ]]
    [[ $(readlink /proc/self/ns/net) != "$(readlink /proc/self/fd/7)" && $(readlink /proc/self/ns/mnt) != "$(readlink /proc/self/fd/8)" ]]
    exec 7<&- 8<&-
    [[ $(findmnt -n -o PROPAGATION --target "$2") == private ]]
    ip -j link show | jq -e 'all(.[]; (.flags|index("UP"))==null)' >/dev/null
    ip link set lo up
    [[ -z $(ip -4 route show default) && -z $(ip -6 route show default) ]]
    hostname offline-tailscale
    j=$2
    mount -t tmpfs -o mode=0755,nosuid,nodev tmpfs "$j"
    [[ $(stat -f -c %t "$j") == 1021994 ]]
    # This official-image digest identifies an early microcode archive followed
    # by a Zstandard cpio at byte 19522560. Its entries have no symlink ancestors.
    ( cd "$j"; dd if=/boot/bzroot bs=512 skip=38130 status=none | zstd -dc | cpio -idmu --quiet --no-absolute-filenames )
    grep -qx 'version="7.4.1"' "$j/etc/unraid-version"
    mkdir -p "$j"/{proc,sys,boot,run/acceptance,usr/local/sbin,usr/local/etc/rc.d,usr/local/emhttp/plugins,usr/local/php}
    mv "$j/etc/rc.d" "$j/etc/rc.d.initramfs"
    ln -s /usr/local/etc/rc.d "$j/etc/rc.d"
    ro_dir() {
        mkdir -p "$j$1"
        mount --bind "$1" "$j$1"
        mount -o remount,bind,ro,nosuid,nodev "$j$1"
    }
    for dir in /usr/{bin,sbin,lib,lib64,libexec,share}; do [[ ! -d $dir ]] || ro_dir "$dir"; done
    ro_dir /usr/local/emhttp/webGui
    ro_dir /usr/local/emhttp/plugins/dynamix.plugin.manager
    ro_dir /usr/local/emhttp/plugins/dynamix/include
    ln -sfn /usr/share/zoneinfo/UTC "$j/etc/localtime"
    manager=/usr/local/emhttp/plugins/dynamix.plugin.manager/scripts/plugin
    [[ -x $j$manager ]]
    check_digest 41450297945ecacc11374fecf7007d244b415d94809bb1c098bb059c0ef87292 "$manager"
    sha256sum "$manager" | awk '{print "7.4.1 Plugin Manager SHA-256 " $1}'
    ln -s "$manager" "$j/usr/local/sbin/plugin"
    for dev in null zero random urandom; do
        touch "$j/dev/$dev"
        mount --bind "/dev/$dev" "$j/dev/$dev"
    done
    ln -s /proc/self/fd "$j/dev/fd"
    ln -s /proc/self/fd/0 "$j/dev/stdin"
    ln -s /proc/self/fd/1 "$j/dev/stdout"
    ln -s /proc/self/fd/2 "$j/dev/stderr"
    mode=${TEST_TAILSCALE_MODE:-kernel}
    caps=-all,+chown,+dac_override,+fowner,+fsetid,+setuid,+setgid,+kill,+audit_write
    case "$mode" in
        kernel)
            builtin=no
            if grep -Eq '/tun\.ko$' "/lib/modules/$(uname -r)/modules.builtin"; then builtin=yes; fi
            module=no; if [[ -d /sys/module/tun ]]; then module=yes; fi
            registered() { awk '$1==200 && $2=="tun"{seen=1}END{exit !seen}' /proc/misc; }
            if ! registered && [[ ${TEST_TAILSCALE_LOAD_TUN:-0} == 1 ]]; then
                # Explicit opt-in for this VM. Module registration is guest-wide.
                object=$(modinfo -n tun)
                [[ $(realpath "$object") == "$(realpath "/lib/modules/$(uname -r)/kernel/drivers/net/tun.ko.xz")" ]]
                check_digest 37b12a9f86e6a3dea7fe7a0c2f2e17e89911ceeb705e1466bea10db1931de953 "$object"
                [[ -z $(modinfo -F depends "$object") ]]
                modprobe --ignore-install tun
                [[ -d /sys/module/tun ]]
                module=loaded-for-this-test
            fi
            if ! registered || [[ ! -c /dev/net/tun ]]; then
                printf 'BLOCKED release startup requires a registered TUN device (built-in=%s, module=%s)\n' "$builtin" "$module" >&2
                exit 77
            fi
            [[ $(stat -c '%t:%T' /dev/net/tun) == a:c8 ]]
            mkdir -p "$j/dev/net"; touch "$j/dev/net/tun"
            mount --bind /dev/net/tun "$j/dev/net/tun"
            caps+=,+net_admin,+net_raw
            printf 'PASS existing TUN device, misc registration and char 10:200 (built-in=%s, module=%s)\n' "$builtin" "$module"
            ;;
        userspace) ;;
        *) exit 2 ;;
    esac
    mount -t proc -o ro,nosuid,nodev,noexec proc "$j/proc"
    if [[ $mode == kernel ]]; then
        # These two netns-scoped sysctls are written by the upstream pre-start
        # hook. The rest of procfs, including host-wide sysctls, stays read-only.
        for knob in /proc/sys/net/{ipv4/ip_forward,ipv6/conf/all/forwarding}; do
            mount --bind "$knob" "$j$knob"
            mount -o remount,bind,rw,nosuid,nodev,noexec "$j$knob"
            printf '0\n' >"$j$knob"
        done
    fi
    mount -t sysfs -o ro,nosuid,nodev,noexec sysfs "$j/sys"
    install -m 0700 "$TEST_AGENT" "$j/run/acceptance/agent"
    install -m 0700 "$TEST_CLI" "$j/run/acceptance/cli"
    install -m 0700 "$0" "$j/run/acceptance/test"
    mkdir -p "$j/boot/config/plugins/tailscale"
    install -m 0600 "$TEST_TAILSCALE_MATERIAL/tailscale.plg" "$j/run/acceptance/tailscale.plg"
    for f in "$cli_archive" "$utils_name.txz"; do
        install -m 0600 "$TEST_TAILSCALE_MATERIAL/$f" "$j/boot/config/plugins/tailscale/$f"
    done
    # Replace the PID-namespace init itself so there is no parent outside this
    # root in /proc. Kernel-TUN mode adds network rights in the private netns.
    cd "$j"
    exec env -i PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin HOME=/root LC_ALL=C \
        chroot . /usr/bin/setpriv --no-new-privs --bounding-set="$caps" \
        /bin/bash /run/acceptance/test --install "$mode"
fi

stage=private-root
[[ $# == 2 && $1 == --install && $$ == 1 && $(hostname) == offline-tailscale ]]
mode=$2
[[ $(stat -f -c %t /) == 1021994 && $(stat -f -c %t /boot) == 1021994 ]]
[[ ! -S /run/tailscale/tailscaled.sock && ! -e /var/log/plugins/tailscale.plg ]]
case "$mode" in kernel) [[ -c /dev/net/tun ]];; userspace) [[ ! -e /dev/net/tun ]];; *) exit 2;; esac
[[ ! -e /usr/local/emhttp/plugins/tailscale && ! -e /usr/local/sbin/tailscaled ]]
ip -j link show | jq -e 'all(.[]; .ifname=="lo" or (.flags|index("UP"))==null)' >/dev/null
[[ -z $(ip -4 route show default) && -z $(ip -6 route show default) ]]
r=/run/acceptance
p=/boot/config/plugins/tailscale
work=$r/state
mkdir -p /tmp/plugins /tmp/gui.search /var/log/plugins /etc/bash_completion.d
touch /tmp/gui.search/searchResults.json
[[ ! -d /tmp/plugins/pluginPending ]]
printf '%s\n' 'NO_LOGS_NO_SUPPORT="1"' 'USAGE="0"' 'INCLUDE_INTERFACE="0"' >"$p/tailscale.cfg"
check_digest "$plg_sum" "$r/tailscale.plg"
check_digest "$binary_sum" "$p/$cli_archive"
check_digest "$utils_sum" "$p/$utils_name.txz"
action=network.tailscale.install
admin() { "$r/agent" --state-dir "$work" "$@"; }
admin token init >/dev/null
admin policy set --only-write-domain network >/dev/null
admin token issue --actions "$action" --targets host --out "$r/operator" >/dev/null
export SSL_CERT_FILE=$r/cert
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj '/CN=private-tailscale-test' \
    -addext 'subjectAltName=IP:127.0.0.1' -keyout "$r/key" -out "$SSL_CERT_FILE" >/dev/null 2>&1
endpoint=https://127.0.0.1:19447
"$r/agent" --state-dir "$work" --adapters native --listen 127.0.0.1:19447 --approved-plugin "$r/tailscale.plg" \
    --tls-cert "$SSL_CERT_FILE" --tls-key "$r/key" >"$r/agent.log" 2>&1 &
ap=$!
for ((i=0; i<80; i++)); do
    kill -0 "$ap"
    if [[ $(curl -s --max-time 1 --cacert "$SSL_CERT_FILE" -o /dev/null -w '%{http_code}' "$endpoint/api/v2/openapi.json") == 401 ]]; then break; fi
    sleep .1
done
cli() { "$r/cli" --json --server "$endpoint" --token-file "$r/operator" "$@"; }

stage=install
# The release submits its restart through at. Check the actual private queue
# before handing it to the private scheduler in kernel-TUN mode.
[[ -z $(atq) ]]
req=$(cat /proc/sys/kernel/random/uuid)
cli call "$action" --input '{}' --apply --request-id "$req" >"$r/receipt" 2>"$r/cli.err" &
cpid=$!
for ((i=0; i<600; i++)); do
    mapfile -t jobs < <(atq | awk '{ print $1 }')
    ((${#jobs[@]} == 0)) || break
    kill -0 "$cpid" "$ap"
    sleep .1
done
[[ ${#jobs[@]} == 1 && ${jobs[0]} =~ ^[0-9]+$ ]]
at -c "${jobs[0]}" | grep -Fx 'sleep 5 ; /etc/rc.d/rc.tailscale restart' >/dev/null
echo 'PASS release manager submitted the private maintainer restart job'
stage=daemon
if [[ $mode == kernel ]]; then
    /usr/sbin/atd -s >"$r/atd.log" 2>&1 &
else
    mkdir -p /run/tailscale "$p/state"
    /usr/local/sbin/tailscaled --tun=userspace-networking --statedir="$p/state" \
        --socket=/run/tailscale/tailscaled.sock --no-logs-no-support --encrypt-state=false --hardware-attestation=false \
        >"$r/tailscaled.log" 2>&1 &
fi
cli_rc=0
wait "$cpid" || cli_rc=$?
[[ $(readlink /var/log/plugins/tailscale.plg) == /boot/config/plugins/tailscale.plg ]]
cmp "$r/tailscale.plg" /var/log/plugins/tailscale.plg
[[ $(/usr/local/sbin/plugin version /var/log/plugins/tailscale.plg) == "$version" ]]
[[ $(head -n 1 "/var/log/packages/$utils_name" | xargs) == "PACKAGE NAME: $utils_name" ]]
echo 'PASS registered release PLG and Slackware installation record'
[[ -d /tmp/plugins/pluginPending && ! -e /tmp/plugins/pluginPending/tailscale.plg && ! -e /tmp/gui.search/searchResults.json ]]
echo 'PASS real manager pre-hook created the pending directory and post-hook cleared the private GUI search cache'
for ((i=0; i<40; i++)); do
    if /usr/local/sbin/tailscale status --json >"$r/status" 2>/dev/null && jq -e '.BackendState=="NeedsLogin"' "$r/status" >/dev/null; then break; fi
    sleep .25
done
printf 'LocalAPI state: %s; Agent receipt: %s; CLI exit: %s\n' \
    "$(jq -r '.BackendState // "unknown"' "$r/status")" "$(jq -r '.status // "unknown"' "$r/receipt")" "$cli_rc"
dp=$(pgrep -x tailscaled)
[[ $dp =~ ^[0-9]+$ ]]
kill -0 "$dp" "$ap"
[[ $(readlink /proc/"$dp"/exe) == /usr/local/emhttp/plugins/tailscale/bin/tailscaled ]]
((cli_rc == 0))
jq -e --arg v "$daemon_version" '(.Version|split("-")[0])==$v and .BackendState=="NeedsLogin" and
    (.TailscaleIPs|length)==0 and (.Peer|length)==0 and .CurrentTailnet==null' "$r/status" >/dev/null
ref="tailscale:$version:$plg_sum:$daemon_version:NeedsLogin"
jq -e --arg a "$action" --arg id "$req" --arg ref "$ref" '.action==$a and .request_id==$id and .targets==["host"] and .status=="succeeded" and
    (.results|length)==1 and .results[0].status=="succeeded" and .results[0].evidence.ref==$ref' "$r/receipt" >/dev/null
cli run lookup "$req" >"$r/lookup"
jq -es '.[0]==.[1]' "$r/receipt" "$r/lookup" >/dev/null
[[ -z $(ip -4 route show default) && -z $(ip -6 route show default) ]]
if [[ $mode == kernel ]]; then
    ip -j -d link show tailscale1 | jq -e 'length==1 and .[0].linkinfo.info_kind=="tun"' >/dev/null
    [[ $(cat /proc/sys/net/ipv4/ip_forward) == 1 && $(cat /proc/sys/net/ipv6/conf/all/forwarding) == 1 ]]
    echo 'PASS private atd ran the release restart job, enabled private IPv4/IPv6 forwarding and created kernel TUN tailscale1'
else
    echo 'SCOPE userspace launch only; maintainer kernel-TUN restart left queued'
fi
echo "PASS install receipt and lookup match registered PLG $version and real offline $mode daemon $daemon_version NeedsLogin"
echo 'SCOPE fresh local state, no tailnet login or external network'
