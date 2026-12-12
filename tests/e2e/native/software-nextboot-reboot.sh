#!/bin/bash
# Opt-in, three-phase test for the designated installed 7.4.1 VM.
# A: TEST_AGENT=/absolute/agent TEST_CLI=/absolute/cli bash "$0" A
# ready: immediately before the coordinated reboot, bash "$0" ready (read-only).
# B: after the coordinator's real reboot, bash "$0" B
# cancel: on the original boot, bash "$0" cancel
# rehearse: same TEST_AGENT and TEST_CLI, A followed by cancel in private mounts.
# Each invocation can use a freshly copied script. The only durable test
# descriptor contains a fixture nonce, original boot ID, hashes and dir flags.
set +x
set -Eeuo pipefail
umask 077
stage=identity
trap 'echo "FAIL nextboot reboot test at $stage (line $LINENO); preserve the descriptor for inspection" >&2' ERR
die() { echo "FAIL nextboot reboot test at $stage: $*" >&2; exit 1; }
absent() { [[ ! -e $1 && ! -L $1 ]]; }
digest() { sha256sum -- "$1" | cut -d' ' -f1; }
# df reports the visible filesystem when multiple mounts share a mountpoint.
mount_source() { df --output=source,fstype -- "$1" | tail -n1 | xargs; }
is_uuid() { [[ $1 =~ ^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$ ]]; }
real_dir() { [[ -d $1 && ! -L $1 && $(realpath -e -- "$1") == "$1" && $(stat -c %u "$1") == 0 ]]; }
plain() { [[ -f $1 && ! -L $1 && $(realpath -e -- "$1") == "$1" && $(stat -c '%u:%h' "$1") == 0:1 ]]; }
matches() { plain "$1" && [[ $(digest "$1") == "$2" ]]; }
stopped() { grep -qx 'mdState="STOPPED"' /var/local/emhttp/var.ini && grep -qx 'fsState="Stopped"' /var/local/emhttp/var.ini; }
guest_identity() {
    local leaf backing
    [[ $EUID == 0 && $(uname -r) == 6.18.64-Unraid ]]
    grep -qx 'version="7.4.1"' /etc/unraid-version
    [[ $(lsblk -dnro SERIAL /dev/nvme0n1) == DEVBOOT1 && $(lsblk -dnro SERIAL /dev/sda) == DEVDATA1 ]]
    [[ $(mount_source /boot) == 'flash/boot zfs' ]]
    leaf=$(zpool status -LP flash | awk '$1 ~ /^\/dev\// {print $1}')
    [[ -b $leaf ]]
    backing=$(lsblk -snro TYPE,SERIAL,TRAN "$leaf" | awk '$1=="disk" {print $2,$3}')
    [[ $backing == 'DEVBOOT1 nvme' ]]
    stopped
}
guest_identity
if [[ $# == 2 && $1 == --rehearsal && $$ == 1 ]]; then
    work=$2
    [[ $work == /var/tmp/unraid-nextboot-reboot.* && $(readlink /proc/self/ns/net) != "$(readlink /proc/self/fd/7)" && $(readlink /proc/self/ns/mnt) != "$(readlink /proc/self/fd/8)" ]]
    exec 7<&- 8<&-
    mount -t tmpfs -o mode=0700,nosuid,nodev tmpfs "$work"
    install -m 0700 "$TEST_AGENT" "$work/agent"
    install -m 0700 "$TEST_CLI" "$work/cli"
    install -m 0700 "$0" "$work/check"
    mount -t tmpfs -o mode=0755,nodev,nosuid nextboot-rehearsal-config /boot/config
    mount -t tmpfs -o mode=0755,nodev,nosuid nextboot-rehearsal-reg /var/log/plugins
    # Preserve read-only udev identity data for lsblk, shield every /run write.
    if [[ -d /run/udev ]]; then
        mkdir "$work/udev"
        mount --bind /run/udev "$work/udev"
        mount -o remount,bind,ro "$work/udev"
    fi
    mount -t tmpfs -o mode=0755,nodev,nosuid nextboot-rehearsal-run /run
    if [[ -d $work/udev ]]; then
        mkdir /run/udev
        mount --bind "$work/udev" /run/udev
    fi
    mkdir -p /boot/config/plugins/dynamix
    export TEST_AGENT=$work/agent TEST_CLI=$work/cli NEXTBOOT_PRIVATE_REHEARSAL=1
    bash "$work/check" A
    bash "$work/check" ready
    bash "$work/check" cancel
    [[ -z $(find /boot/config -mindepth 1 ! -path /boot/config/plugins ! -path /boot/config/plugins/dynamix -print -quit) ]]
    [[ -z $(find /var/log/plugins -mindepth 1 -print -quit) ]]
    echo 'NEXTBOOT_PRIVATE_REHEARSAL_PASS staged and cancelled in isolated volatile filesystems'
    exit
fi
if [[ $# == 1 ]]; then
    case "$1" in
        A|rehearse) [[ ${TEST_AGENT:-} == /* && ${TEST_CLI:-} == /* && -x $TEST_AGENT && -x $TEST_CLI ]] ;;
        B|cancel|ready) ;;
        *) die 'expected A, ready, B, cancel or rehearse' ;;
    esac
    [[ $(readlink /proc/self/ns/mnt) == "$(readlink /proc/1/ns/mnt)" && $(readlink /proc/self/ns/net) == "$(readlink /proc/1/ns/net)" ]]
    work=$(mktemp -d /var/tmp/unraid-nextboot-reboot.XXXXXXXX)
    trap 'rmdir -- "$work"' EXIT
    exec 7</proc/self/ns/net 8</proc/self/ns/mnt
    entry=(--inside "$1" "$work")
    if [[ $1 == rehearse ]]; then entry=(--rehearsal "$work"); fi
    unshare --mount --net --pid --fork --mount-proc --kill-child=KILL --propagation private /bin/bash "$(realpath "$0")" "${entry[@]}"
    exit
fi
[[ $# == 3 && $1 == --inside && $$ == 1 && $3 == /var/tmp/unraid-nextboot-reboot.* ]]
phase=$2
work=$3
[[ $phase == A || $phase == B || $phase == cancel || $phase == ready ]]
[[ $(readlink /proc/self/ns/net) != "$(readlink /proc/self/fd/7)" && $(readlink /proc/self/ns/mnt) != "$(readlink /proc/self/fd/8)" ]]
exec 7<&- 8<&-
ip link set lo up
ip -j link | jq -e '[.[] | select(.flags | index("UP")) | .ifname] == ["lo"]' >/dev/null
[[ -z $(ip route show default) && -z $(ip -6 route show default) ]]
mount -t tmpfs -o mode=0700,nosuid,nodev tmpfs "$work"
if [[ $phase == A ]]; then
    install -m 0700 "$TEST_AGENT" "$work/agent"
    install -m 0700 "$TEST_CLI" "$work/cli"
fi
real_dir /tmp/plugins
mkdir "$work/original-cache"
mount --bind /tmp/plugins "$work/original-cache"
mount -o remount,bind,ro "$work/original-cache"
mount -t tmpfs -o mode=1777,nosuid,nodev tmpfs /tmp
mkdir -m 0755 /tmp/plugins
# plugin remove invokes update_cron. Confine its cron output to this invocation.
mount -t tmpfs -o mode=0755,nosuid,nodev tmpfs /etc/cron.d
manager=/usr/local/emhttp/plugins/dynamix.plugin.manager/scripts/plugin
[[ $(digest "$manager") == 41450297945ecacc11374fecf7007d244b415d94809bb1c098bb059c0ef87292 ]]
awk '/^  # Move any downloaded plugins/{inside=1} /^  PRIORITY_PLUGINS=/{inside=0} inside' /etc/rc.d/rc.local >"$work/consumer"
[[ $(digest "$work/consumer") == dc4b285de331199a5d392c46fe741d0714e37905b335bb227ebd17705483bd61 ]]
boot=/boot/config/plugins
queue=$boot-nextboot
removed=$boot-removed
reg=/var/log/plugins
state=/boot/config/unraid-cli-e2e-nextboot-reboot
descriptor=$state/fixture.json
output=NEXTBOOT
config_source='flash/boot zfs'
if [[ ${NEXTBOOT_PRIVATE_REHEARSAL:-} == 1 ]]; then
    [[ $phase != B && $(mount_source /run) == 'nextboot-rehearsal-run tmpfs' && $(mount_source "$reg") == 'nextboot-rehearsal-reg tmpfs' ]]
    config_source='nextboot-rehearsal-config tmpfs'
    output=NEXTBOOT_PRIVATE_REHEARSAL
fi
for dir in /boot/config "$boot" "$queue" "$removed" "$state"; do
    if ! absent "$dir"; then [[ $(mount_source "$dir") == "$config_source" ]] || die 'unexpected config mount'; fi
done
queue_contains_only() {
    local allowed=${1:-} other
    if absent "$queue"; then [[ -z $allowed ]]; return; fi
    real_dir "$queue" || return 1
    # Empty string never matches a filesystem entry name.
    other=$(find "$queue" -mindepth 1 -maxdepth 1 ! -name "$allowed" -printf x -quit) || return 1
    [[ -z $other ]]
}
for dir in /boot/config "$boot" "$reg" /run; do real_dir "$dir" || die "unexpected directory $dir"; done
for dir in "$queue" "$removed" "$boot-error" "$boot-stale"; do absent "$dir" || real_dir "$dir" || die "unexpected directory $dir"; done
boot_id=$(cat /proc/sys/kernel/random/boot_id)
is_uuid "$boot_id"
if [[ $phase == A ]]; then
    absent "$state" || die 'existing test descriptor: finish B or cancel first'
    absent /boot/unraidsafemode && ! grep -qw unraidsafemode /proc/cmdline || die 'safe mode skips plugin installation'
    nonce=$(cat /proc/sys/kernel/random/uuid)
    original_boot=$boot_id
    queue_contains_only || die 'another entry is already queued for next boot'
    queue_mode=absent
    queue_gid=0
    if [[ -d $queue ]]; then queue_mode=$(stat -c %a "$queue"); queue_gid=$(stat -c %g "$queue"); fi
    removed_existed=0; if [[ -d $removed ]]; then removed_existed=1; fi
else
    real_dir "$state" && plain "$descriptor" && [[ $(stat -c '%a' "$state") == 700 && $(stat -c '%a' "$descriptor") == 600 ]] || die 'missing or unrecognized test descriptor'
    exec 9<"$state"
    flock -n 9 || die 'another fixture operation is active'
    [[ $(find "$state" -mindepth 1 -maxdepth 1 -printf 'x' | wc -c) == 1 ]] || die 'unexpected entries in the descriptor directory'
    jq -e 'keys==["boot","nonce","queue_gid","queue_mode","removed_existed","v1","v2"] and ((.queue_mode|type)=="string") and (.queue_mode|test("^(absent|[0-7]{1,4})$")) and ((.queue_gid|type)=="string") and (.queue_gid|test("^[0-9]{1,10}$")) and (.removed_existed==0 or .removed_existed==1)' "$descriptor" >/dev/null
    nonce=$(jq -er .nonce "$descriptor"); original_boot=$(jq -er .boot "$descriptor")
    queue_mode=$(jq -r .queue_mode "$descriptor"); queue_gid=$(jq -r .queue_gid "$descriptor"); removed_existed=$(jq -r .removed_existed "$descriptor")
fi
is_uuid "$nonce" && is_uuid "$original_boot" || die 'invalid fixture or boot identifier'
id=unraid-cli-reboot-$nonce
marker=/run/$id.marker
live=$boot/$id.plg
queued=$queue/$id.plg
link=$reg/$id.plg
archive=$removed/$id.plg
origin=https://127.0.0.1:19450
endpoint=https://127.0.0.1:19449
mkdir "$work/v1" "$work/v2"
for v in 1 2; do
    text="$id version $v"
    printf '%s\n' "$text" >"$work/v$v/marker"
    printf '<PLUGIN name="%s" version="%s" pluginURL="%s/%s.plg">\n <FILE Name="%s"><INLINE>%s</INLINE><SHA256>%s</SHA256></FILE>\n</PLUGIN>\n' \
        "$id" "$v" "$origin" "$id" "$marker" "$text" "$(digest "$work/v$v/marker")" >"$work/v$v/$id.plg"
done
v1=$(digest "$work/v1/$id.plg")
v2=$(digest "$work/v2/$id.plg")
jq -cn --arg nonce "$nonce" --arg boot "$original_boot" --arg v1 "$v1" --arg v2 "$v2" --arg m "$queue_mode" --arg g "$queue_gid" --argjson r "$removed_existed" \
    '{nonce:$nonce,boot:$boot,v1:$v1,v2:$v2,queue_mode:$m,queue_gid:$g,removed_existed:$r}' >"$work/expected.json"
# The generated PLG contains only a /run marker, never a payload directory.
for path in "$boot/$id" "$queue/$id" "$removed/$id" "$boot-error/$id.plg" "$boot-error/$id" "$boot-stale/$id.plg" "$boot-stale/$id" \
        "$work/original-cache/$id.plg" "$work/original-cache/$id.plg.invalid" "$work/original-cache/pluginPending/$id.plg" "/usr/local/emhttp/plugins/$id"; do
    absent "$path" || die "unrecognized fixture collision at $path"
done
current() {
    local v=$1
    matches "$live" "$(digest "$work/v$v/$id.plg")" && [[ -L $link && $(readlink "$link") == "$live" ]] &&
        matches "$marker" "$(digest "$work/v$v/marker")" && [[ $("$manager" version "$live") == "$v" ]]
}
ready() {
    [[ $original_boot == "$boot_id" ]] && absent "$archive" && matches "$queued" "$v2" && current 1 || die 'v1 runtime or queued v2 changed'
    queue_contains_only "$id.plg" || die 'another entry is queued; cancel this fixture before any reboot'
    if [[ $queue_mode != absent ]]; then [[ $(stat -c '%a:%g' "$queue") == "$queue_mode:$queue_gid" ]] || die 'queue metadata changed'; fi
}
if [[ $phase == A ]]; then
    for path in "$live" "$queued" "$link" "$archive" "$marker"; do absent "$path" || die "fixture collision at $path"; done
    stage=publish-descriptor
    mkdir -m 0700 "$state"
    exec 9<"$state"
    flock -n 9 || die 'another fixture operation is active'
    install -m 0600 "$work/expected.json" "$descriptor"
    sync -f "$descriptor"
    cmp "$descriptor" "$work/expected.json"
    stage=private-services
    unset HTTP_PROXY HTTPS_PROXY ALL_PROXY http_proxy https_proxy all_proxy
    export NO_PROXY=127.0.0.1 no_proxy=127.0.0.1 SSL_CERT_FILE=$work/server.crt
    openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj '/CN=nextboot-reboot' -addext 'subjectAltName=IP:127.0.0.1' \
        -keyout "$work/tls.key" -out "$SSL_CERT_FILE" >/dev/null 2>&1
    printf 'ca_certificate = %s\n' "$SSL_CERT_FILE" >"$work/wgetrc"
    mount --bind "$work/wgetrc" /etc/wgetrc
    (cd "$work/v2"; exec openssl s_server -quiet -WWW -accept 127.0.0.1:19450 -cert "$SSL_CERT_FILE" -key "$work/tls.key") >"$work/origin.log" 2>&1 &
    source_pid=$!; agent_pid=
    stop() {
        if [[ -n $agent_pid ]]; then kill "$agent_pid" 2>/dev/null || :; wait "$agent_pid" 2>/dev/null || :; fi
        kill "$source_pid" 2>/dev/null || :; wait "$source_pid" 2>/dev/null || :
    }
    trap stop EXIT
    for ((i=0;i<60;i++)); do
        kill -0 "$source_pid"
        if curl -fsS --max-time 2 --cacert "$SSL_CERT_FILE" "$origin/$id.plg" >"$work/fetched" 2>/dev/null; then break; fi
        sleep .1
    done
    cmp "$work/fetched" "$work/v2/$id.plg"
    stage=install-and-check
    stopped
    "$manager" install "$work/v1/$id.plg" >"$work/install.log" 2>&1
    current 1
    "$manager" check "$id.plg" >"$work/check.log" 2>&1
    matches "/tmp/plugins/$id.plg" "$v2" && absent "/tmp/plugins/$id.plg.invalid" || die 'stock check did not approve v2'
    admin() { "$work/agent" --state-dir "$work/state" "$@"; }
    admin token init >/dev/null
    admin policy set --only-write-domain software >/dev/null
    admin token issue --actions software.plugin.download,software.plugins.nextboot.get --targets "plugin:$id" --out "$work/operator" >/dev/null
    "$work/agent" --adapters native --state-dir "$work/state" --approved-plugin "$work/v2/$id.plg" --listen 127.0.0.1:19449 \
        --tls-cert "$SSL_CERT_FILE" --tls-key "$work/tls.key" >"$work/agent.log" 2>&1 &
    agent_pid=$!
    for ((i=0;i<80;i++)); do
        kill -0 "$agent_pid"
        code=$(curl -s --max-time 2 --cacert "$SSL_CERT_FILE" -o /dev/null -w '%{http_code}' "$endpoint/api/v2/openapi.json") || :
        if [[ $code == 401 ]]; then break; fi
        sleep .1
    done
    [[ $code == 401 ]]
    stage=cli-stage
    cli() { "$work/cli" --json --server "$endpoint" --token-file "$work/operator" "$@"; }
    input=$(jq -cn --arg id "$id" '{target:$id}')
    req=$(cat /proc/sys/kernel/random/uuid)
    queue_contains_only || die 'a sibling entered the queue before staging'
    cli call software.plugin.download --apply --request-id "$req" --input "$input" >"$work/receipt" 2>"$work/cli.err"
    jq -e --arg id "$id" --arg req "$req" --arg sha "$v2" '.action=="software.plugin.download" and .request_id==$req and .status=="succeeded" and .targets==["plugin:"+$id]
        and (.results|length)==1 and .results[0].target==("plugin:"+$id) and .results[0].status=="succeeded" and .results[0].evidence.ref==("nextboot:"+$id+":2:"+$sha)' "$work/receipt" >/dev/null
    cli run lookup "$req" >"$work/lookup"
    jq -es '.[0]==.[1]' "$work/receipt" "$work/lookup" >/dev/null
    cli call software.plugins.nextboot.get --input "$input" | jq -e --arg id "$id" --arg sha "$v2" '.items==[{id:$id,version:"2",sha256:$sha}]' >/dev/null
    sync -f "$queued"
    ready
    echo "${output}_PHASE_A_PASS running v1 and its /run marker verified, v2 is the only queued entry"
    exit
fi

stage=ownership
cmp "$descriptor" "$work/expected.json" || die 'descriptor does not reproduce the two fixture manifests'
if [[ $phase == ready ]]; then
    ready
    echo "${output}_READY_PASS v1 registered with its marker, only the verified v2 PLG is queued"
    exit
fi
if [[ $phase == B ]]; then
    [[ $original_boot != "$boot_id" ]] || die 'guest is still on the staging boot'
    absent "$queued" && absent "$archive" && current 2 || die 'expected consumed queue, registered v2, and v2 marker'
    # Only check for the fixture-specific native message. The rest of the
    # system log can contain private host data.
    grep -Fq -- "Moved $id.plg from plugins-nextboot to plugins" /var/log/syslog || die 'rc.local queue-move message for this fixture unavailable'
    version=2
else
    [[ $original_boot == "$boot_id" ]] || die 'unexpected boot change; inspect with B'
    version=1
    absent "$queued" || matches "$queued" "$v2" || die 'queued manifest differs'
fi
expected=$(digest "$work/v$version/$id.plg")
marker_sum=$(digest "$work/v$version/marker")
# Validate every name before cleanup. A interrupted before install can leave
# a descriptor alone; a partial or changed registration is preserved.
absent "$live" || matches "$live" "$expected" || die 'persistent manifest differs'
absent "$marker" || matches "$marker" "$marker_sum" || die 'marker differs'
absent "$archive" || matches "$archive" "$expected" || die 'archived manifest differs'
if ! absent "$link"; then
    [[ -L $link && $(readlink "$link") == "$live" ]] && matches "$live" "$expected" && absent "$archive" || die 'incomplete or changed native registration'
elif ! absent "$live"; then
    die 'live manifest has no recognized native registration'
fi
stage=cleanup
stopped
remove_matching() {
    if ! absent "$1"; then
        matches "$1" "$2" || die 'fixture file changed during cleanup'
        rm -- "$1"
    fi
}
if [[ $phase == cancel ]]; then remove_matching "$queued" "$v2"; fi
if ! absent "$link"; then
    matches "$live" "$expected" && [[ $(readlink "$link") == "$live" ]] && absent "$archive" || die 'registration changed during cleanup'
    "$manager" remove "$id.plg" >"$work/remove.log" 2>&1
    absent "$link" && absent "$live" && matches "$archive" "$expected" || die 'native removal incomplete'
fi
remove_matching "$archive" "$expected"
remove_matching "$marker" "$marker_sum"
# Remove only newly created empty parent directories. Preserve all sibling
# entries, including any concurrently staged since A.
maybe_empty() {
    if [[ $1 == 0 && -d $2 ]]; then
        real_dir "$2" || die 'parent directory changed'
        if [[ -z $(find "$2" -mindepth 1 -maxdepth 1 -printf x -quit) ]]; then rmdir -- "$2"; fi
    fi
}
if [[ $queue_mode == absent ]]; then
    maybe_empty 0 "$queue"
elif absent "$queue"; then
    # rc.local removes the queue directory after successful consumption.
    [[ $phase == B ]] || die 'original queue directory disappeared'
    mkdir -m 0700 -- "$queue"
    real_dir "$queue"
    chgrp -- "+$queue_gid" "$queue"
    chmod -- "$queue_mode" "$queue"
else
    [[ $(stat -c '%a:%g' "$queue") == "$queue_mode:$queue_gid" ]] || die 'queue directory permissions changed'
fi
maybe_empty "$removed_existed" "$removed"
for path in "$queued" "$link" "$live" "$archive" "$marker"; do absent "$path" || die "cleanup incomplete at $path"; done
cmp "$descriptor" "$work/expected.json"
rm -- "$descriptor"
rmdir -- "$state"
sync -f /boot/config
if [[ $phase == B ]]; then echo "${output}_PHASE_B_PASS changed boot ID, rc.local consumption, v2 registration and marker, fixture removed"
else echo "${output}_CANCEL_PASS original boot confirmed and fixture removed"; fi
