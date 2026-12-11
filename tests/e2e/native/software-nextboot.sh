#!/bin/bash
# Run inside the dedicated Unraid 7.4.1 development VM. Supply TEST_AGENT,
# TEST_CLI and the TEST_{BOOT,DATA}_{DISK,SERIAL} pairs used by native tests.
set +x
set -Eeuo pipefail
umask 077
stage=identity
trap 'echo "FAIL software nextboot at $stage (line $LINENO)" >&2' ERR

if [[ $# == 0 ]]; then
    : "${TEST_AGENT:?}" "${TEST_CLI:?}" "${TEST_BOOT_DISK:?}" "${TEST_BOOT_SERIAL:?}" "${TEST_DATA_DISK:?}" "${TEST_DATA_SERIAL:?}"
    [[ $EUID == 0 && -b $TEST_BOOT_DISK && -b $TEST_DATA_DISK && ! $TEST_BOOT_DISK -ef $TEST_DATA_DISK ]]
    [[ $(lsblk -ndo SERIAL "$TEST_BOOT_DISK" | xargs) == "$TEST_BOOT_SERIAL" ]]
    [[ $(lsblk -ndo SERIAL "$TEST_DATA_DISK" | xargs) == "$TEST_DATA_SERIAL" ]]
    grep -qx 'version="7.4.1"' /etc/unraid-version
    [[ $(uname -r) == *-Unraid && -x $TEST_AGENT && -x $TEST_CLI ]]
    root=$(mktemp -d /var/tmp/unraid-nextboot-e2e.XXXXXXXX)
    trap 'rmdir -- "$root"' EXIT
    exec 7</proc/self/ns/net 8</proc/self/ns/mnt
    unshare --mount --net --pid --fork --mount-proc --kill-child=KILL --propagation private \
        /bin/bash "$(realpath "$0")" --mount "$root"
    echo SOFTWARE_NEXTBOOT_ACCEPTANCE_PASS
    exit
fi

[[ $$ == 1 ]]
if [[ $# == 2 && $1 == --mount && $2 == /var/tmp/unraid-nextboot-e2e.* ]]; then
    [[ $(readlink /proc/self/ns/net) != "$(readlink /proc/self/fd/7)" && $(readlink /proc/self/ns/mnt) != "$(readlink /proc/self/fd/8)" ]]
    exec 7<&- 8<&-
    root=$2
    ip link set lo up
    ip -j link | jq -e '[.[] | select(.flags | index("UP")) | .ifname] == ["lo"]' >/dev/null
    [[ -z $(ip route show default) && -z $(ip -6 route show default) ]]
    mount -t tmpfs -o mode=0700,nosuid,nodev tmpfs "$root"
    mkdir "$root"/{system,upper,work,usr-upper,usr-work}
    mount -t overlay overlay -o "lowerdir=/,upperdir=$root/upper,workdir=$root/work" "$root/system"
    mount -t overlay overlay -o "lowerdir=/usr,upperdir=$root/usr-upper,workdir=$root/usr-work" "$root/system/usr"
    case ${TEST_NEXTBOOT_BOOTFS:-tmpfs} in
        tmpfs) mount -t tmpfs -o mode=0755,nosuid tmpfs "$root/system/boot" ;;
        vfat)
            # Allocate the image inside the test-owned tmpfs and format the
            # ordinary file. mount -o loop attaches an autoclearing loop device.
            image="$root/fixture-fat32.img"
            truncate -s 80M "$image"
            [[ -f $image && ! -b $image ]]
            mkfs.fat -F 32 -n NEXTBOOT "$image" >/dev/null
            mount -t vfat -o loop,nosuid,nodev,noexec,uid=0,gid=0,dmask=0022,fmask=0133 "$image" "$root/system/boot"
            loop=$(findmnt -n -o SOURCE --target "$root/system/boot")
            [[ $loop =~ ^/dev/loop[0-9]+$ && $(losetup -nO BACK-FILE "$loop") == "$image" && $(losetup -nO AUTOCLEAR "$loop") == 1 ]]
            ;;
        *) exit 2 ;;
    esac
    for path in tmp dev run var/log; do mount -t tmpfs -o mode=0755,nosuid tmpfs "$root/system/$path"; done
    mount -t proc -o nosuid,nodev,noexec proc "$root/system/proc"
    for name in null zero random urandom; do
        touch "$root/system/dev/$name"
        mount --bind "/dev/$name" "$root/system/dev/$name"
    done
    mkdir "$root/system/fixture"
    install -m 0700 "$TEST_AGENT" "$root/system/fixture/agent"
    install -m 0700 "$TEST_CLI" "$root/system/fixture/cli"
    install -m 0700 "$0" "$root/system/fixture/check"
    exec chroot "$root/system" /bin/bash /fixture/check --run
fi
[[ $# == 1 && $1 == --run ]]
[[ $(stat -fc %T /) == overlayfs && $(stat -fc %T /usr) == overlayfs && $(findmnt -n -o FSTYPE --target /boot) == "${TEST_NEXTBOOT_BOOTFS:-tmpfs}" ]]
echo "Testing the native next-boot queue on ${TEST_NEXTBOOT_BOOTFS:-tmpfs}"
[[ $(stat -fc %T /var/log) == tmpfs && -z $(find /dev -type b -print -quit) ]]

stage=stock-fixtures
manager=/usr/local/emhttp/plugins/dynamix.plugin.manager/scripts/plugin
digest() { sha256sum "$1" | cut -d' ' -f1; }
# Pinned 7.4.1 WebGUI source, commit 6ed056248a1ffa5d99f1bf4339aab43d50bddd68.
[[ $(digest "$manager") == 41450297945ecacc11374fecf7007d244b415d94809bb1c098bb059c0ef87292 ]]
boot=/boot/config/plugins
queue=$boot-nextboot
reg=/var/log/plugins
a=unraid-cli-nextboot-a
b=unraid-cli-nextboot-b
sibling=unraid-cli-nextboot-sibling
origin=https://127.0.0.1:19450
endpoint=https://127.0.0.1:19449
unset ALL_PROXY HTTPS_PROXY HTTP_PROXY all_proxy https_proxy http_proxy
export NO_PROXY=127.0.0.1 no_proxy=127.0.0.1 SSL_CERT_FILE=/fixture/server.crt
mkdir -p "$boot/dynamix" "$reg" /tmp/plugins /fixture/{v1,v2,v3,published}
chmod 0755 /tmp/plugins
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj '/CN=nextboot-fixture' -addext 'subjectAltName=IP:127.0.0.1' \
    -keyout /fixture/tls.key -out "$SSL_CERT_FILE" >/dev/null 2>&1
printf 'ca_certificate = %s\n' "$SSL_CERT_FILE" >/etc/wgetrc

# Exercise the stock format used by older PLGs with only a declared MD5.
printf 'Unraid nextboot fixture HTTPS dependency\n' >/fixture/expected-download
cp /fixture/expected-download "/fixture/published/$b-dependency.txt"
md5=$(md5sum /fixture/expected-download | cut -d' ' -f1)
for id in "$a" "$b" "$sibling"; do
    for ver in 1 2 3; do
        value="$id release $ver"
        printf '%s\n' "$value" >"/fixture/v$ver/$id.payload"
        sha=$(digest "/fixture/v$ver/$id.payload")
        {
            printf '<PLUGIN name="%s" version="%s" pluginURL="%s/%s.plg">\n' "$id" "$ver" "$origin" "$id"
            printf ' <FILE Name="%s/%s/payload"><INLINE>%s</INLINE><SHA256>%s</SHA256></FILE>\n' "$boot" "$id" "$value" "$sha"
            if [[ $ver == 3 ]]; then
                printf ' <FILE Name="%s/%s/from-active"><LOCAL>%s/%s/payload</LOCAL></FILE>\n' "$boot" "$id" "$boot" "$id"
                printf ' <FILE Name="%s/%s/future" Min="7.4.2"><INLINE>%s</INLINE><SHA256>%s</SHA256></FILE>\n' "$boot" "$id" "$value" "$sha"
            fi
            if [[ $id == "$b" && $ver == 3 ]]; then
                printf ' <FILE Name="%s/%s/fetched"><URL>%s/%s-dependency.txt</URL><MD5>%s</MD5></FILE>\n' "$boot" "$id" "$origin" "$id" "$md5"
            fi
            printf ' <FILE Run="/bin/sh"><INLINE>echo executed &gt; /fixture/ran-%s-%s</INLINE></FILE>\n' "$id" "$ver"
            printf '</PLUGIN>\n'
        } >"/fixture/v$ver/$id.plg"
    done
    "$manager" install "/fixture/v2/$id.plg" >"/fixture/install-$id.log" 2>&1
    cmp "$boot/$id.plg" "/fixture/v2/$id.plg"
    cmp "$boot/$id/payload" "/fixture/v2/$id.payload"
    [[ $(readlink "$reg/$id.plg") == "$boot/$id.plg" && $(cat "/fixture/ran-$id-2") == executed ]]
    cp "/fixture/v3/$id.plg" "/fixture/published/$id.plg"
done
(cd /fixture/published && exec openssl s_server -accept 127.0.0.1:19450 -cert "$SSL_CERT_FILE" -key /fixture/tls.key -WWW -quiet) >/fixture/origin.log 2>&1 &
origin_pid=$!
agent_pid=
stop_agent() {
    if [[ -n $agent_pid ]]; then kill "$agent_pid" 2>/dev/null || :; wait "$agent_pid" 2>/dev/null || :; agent_pid=; fi
}
cleanup() { stop_agent; kill "$origin_pid" 2>/dev/null || :; wait "$origin_pid" 2>/dev/null || :; }
trap cleanup EXIT
for ((i=0;i<80;i++)); do
    if curl -fsS --max-time 2 --cacert "$SSL_CERT_FILE" "$origin/$a.plg" >/fixture/fetched 2>/dev/null; then break; fi
    sleep .1
done
cmp /fixture/fetched "/fixture/v3/$a.plg"
check_cache() {
    local id=$1 ver=$2
    cp "/fixture/v$ver/$id.plg" "/fixture/published/$id.plg"
    "$manager" check "$id.plg" >"/fixture/check-$id.log" 2>&1
    cmp "/tmp/plugins/$id.plg" "/fixture/v$ver/$id.plg"
}
for id in "$a" "$b" "$sibling"; do check_cache "$id" 3; done
"$manager" download "$sibling.plg" >/fixture/seed-queue.log 2>&1
active_v2() {
    local id
    for id in "$a" "$b" "$sibling"; do
        [[ $(readlink "$reg/$id.plg") == "$boot/$id.plg" && $("$manager" version "$reg/$id.plg") == 2 ]]
        cmp "$reg/$id.plg" "/fixture/v2/$id.plg"
        cmp "$boot/$id/payload" "/fixture/v2/$id.payload"
        [[ ! -e $boot/$id/from-active && ! -e $boot/$id/future && ! -e $boot/$id/fetched && ! -e /fixture/ran-$id-3 ]]
    done
}
queued_v3() {
    local id=$1
    cmp "$queue/$id.plg" "/fixture/v3/$id.plg"
    cmp "$queue/$id/payload" "/fixture/v3/$id.payload"
    cmp "$queue/$id/from-active" "/fixture/v2/$id.payload"
    if [[ $id == "$b" ]]; then cmp "$queue/$id/fetched" /fixture/expected-download; fi
}
queued_v3 "$sibling"
active_v2

stage=authorization
download=software.plugin.download
inventory=software.plugins.nextboot.get
admin() { /fixture/agent --state-dir /fixture/state "$@"; }
admin token init >/dev/null
admin policy set --only-write-domain software >/dev/null
admin token issue --actions "$download,$inventory" --targets "plugin:$a,plugin:$b" --out /fixture/operator >/dev/null
admin token issue --actions "$inventory" --out /fixture/reader >/dev/null
cli() { local token=$1; shift; /fixture/cli --json --server "$endpoint" --token-file "/fixture/$token" "$@"; }
start_agent() {
    stop_agent
    /fixture/agent --adapters native --state-dir /fixture/state --listen 127.0.0.1:19449 \
        --tls-cert "$SSL_CERT_FILE" --tls-key /fixture/tls.key "$@" >/fixture/agent.log 2>&1 &
    agent_pid=$!
    for ((i=0;i<80;i++)); do
        kill -0 "$agent_pid"
        if [[ $(curl -s --max-time 2 --cacert "$SSL_CERT_FILE" -o /dev/null -w '%{http_code}' "$endpoint/api/v2/openapi.json") == 401 ]]; then return; fi
        sleep .1
    done
    return 1
}
input() { jq -cn --arg id "$1" '{target:$id}'; }
reject() {
    local status=$1; shift
    if cli operator "$@" >/fixture/rejected 2>/fixture/reason; then echo 'Unexpectedly accepted rejected operation' >&2; return 1; fi
    grep -qx "agent returned HTTP $status" /fixture/reason
}
start_agent --approved-plugin "/fixture/v3/$b.plg"
reject 403 plan "$download" --input "$(input "$sibling")"
reject 403 call "$inventory" --input "$(input "$sibling")"
reject 502 plan "$download" --input "$(input "$a")"
check_cache "$a" 1
start_agent --approved-plugin "/fixture/v1/$a.plg" --approved-plugin "/fixture/v3/$b.plg"
reject 502 plan "$download" --input "$(input "$a")"
[[ ! -e $queue/$a.plg && ! -e $queue/$a && ! -e $queue/$b.plg && ! -e $queue/$b ]]
queued_v3 "$sibling"
active_v2
echo 'PASS sibling writes and reads denied, unapproved candidate and approved downgrade rejected before queue changes'

stage=download
check_cache "$a" 3
approvals=(--approved-plugin "/fixture/v3/$a.plg" --approved-plugin "/fixture/v3/$b.plg")
start_agent "${approvals[@]}"
reject 502 plan "$download" --input "$(jq -cn --arg id "$a" '{target:$id,target_version:"7.4.0"}')"
mkdir "$queue/$a"
printf 'independent queued payload\n' >/fixture/conflicting-payload
cp /fixture/conflicting-payload "$queue/$a/payload"
reject 502 plan "$download" --input "$(input "$a")"
cmp "$queue/$a/payload" /fixture/conflicting-payload
[[ ! -e $queue/$a.plg ]]
rm -- "$queue/$a/payload"
rmdir -- "$queue/$a"
echo 'PASS older target OS and existing conflicting queue payload refused'

download_one() {
    local id=$1 json=$2 req sha row os bundle rel
    sha=$(digest "/fixture/v3/$id.plg")
    req=$(cat /proc/sys/kernel/random/uuid)
    printf '%s\n' "$req" >"/fixture/$id.req"
    printf '%s\n' "$json" >"/fixture/$id.input"
    if ! cli operator call "$download" --apply --request-id "$req" --input "$json" >"/fixture/$id.receipt" 2>/fixture/cli.err; then
        echo "CLI download failed for $id" >&2
        grep -E '^agent returned HTTP [0-9]{3}$' /fixture/cli.err >&2 || :
        return 1
    fi
    queued_v3 "$id"
    os=$(jq -r '.target_version // "7.4.1"' <<<"$json")
    # Each target selects exactly three ordinary files. Include the plugin ID
    # in each path and use bytewise order with NUL delimiters.
    [[ $(find "$queue/$id" -type f -printf x | wc -c) -eq 3 ]]
    bundle=$(cd "$queue" && find "$id" -type f -print0 | LC_ALL=C sort -z |
        while IFS= read -r -d '' rel; do
            printf '%s\0%s\0' "$rel" "$(digest "$rel")"
        done | sha256sum | cut -d' ' -f1)
    jq -e --arg act "$download" --arg req "$req" --arg target "plugin:$id" --arg ref "nextboot:$id:3:$sha" \
        --arg os "$os" --arg bundle "$bundle" '
      .action==$act and .request_id==$req and .status=="succeeded" and .targets==[$target] and
      (.results|length)==1 and .results[0].status=="succeeded" and .results[0].target==$target and
      .results[0].evidence.ref==$ref and
      (.results[0].evidence.values | .target_version==$os and .payload_count=="3" and .payload_sha256==$bundle)' "/fixture/$id.receipt" >/dev/null
    row=$(jq -cn --arg id "$id" --arg sha "$sha" '{id:$id,version:"3",sha256:$sha}')
    cli operator call "$inventory" --input "$(input "$id")" | jq -e --argjson row "$row" '.items==[$row]' >/dev/null
    active_v2
    queued_v3 "$sibling"
}
download_one "$a" "$(jq -cn --arg id "$a" '{target:$id,target_version:"7.4.2"}')"
cmp "$queue/$a/future" "/fixture/v3/$a.payload"
[[ ! -e $queue/$b && ! -e $queue/$b.plg ]]
cli operator plan "$download" --input "$(input "$b")" >/fixture/before-origin-change
plan=$(jq -er --arg t "plugin:$b" 'select(.targets==[$t] and (.versions[$t] | length>0)) | .id' /fixture/before-origin-change)
printf 'different HTTPS bytes\n' >"/fixture/published/$b-dependency.txt"
reject 502 plan "$download" --input "$(input "$b")"
reject 409 call "$download" --apply --plan "$plan" --input "$(input "$b")"
[[ ! -e $queue/$b && ! -e $queue/$b.plg ]]
queued_v3 "$a"
queued_v3 "$sibling"
cp /fixture/expected-download "/fixture/published/$b-dependency.txt"
download_one "$b" "$(input "$b")"
echo 'PASS MD5-only HTTPS dependency mismatch refused for a new plan and an existing plan, restored bytes staged by the stock manager'
[[ ! -e $queue/$b/future && ! -e $queue/$sibling/future ]]
for id in "$a" "$b" "$sibling"; do
    jq -cn --arg id "$id" --arg sha "$(digest "$queue/$id.plg")" '{id:$id,version:"3",sha256:$sha}'
done | jq -s 'sort_by(.id)' >/fixture/expected-list
cli reader call "$inventory" | jq -e --slurpfile expected /fixture/expected-list '(.items|sort_by(.id))==$expected[0]' >/dev/null
echo 'PASS target OS selection, active LOCAL source, exact payload count and SHA-256 in both receipts, running registrations and skipped Run markers'

stage=restart
start_agent "${approvals[@]}"
replay() {
    local id=$1 req
    req=$(cat "/fixture/$id.req")
    cli operator run lookup "$req" >/fixture/lookup
    cli operator call "$download" --apply --request-id "$req" --input-file "/fixture/$id.input" >/fixture/replay 2>/fixture/cli.err
    jq -es '.[0]==.[1] and .[1]==.[2]' "/fixture/$id.receipt" /fixture/lookup /fixture/replay >/dev/null
}
replay "$a"
replay "$b"
active_v2
for id in "$a" "$b" "$sibling"; do queued_v3 "$id"; done
echo 'PASS original receipts and idempotent replay after restarting the native agent'

stage=boot-queue-consumer
# Execute just the stock queue-move block against the private boot tree.
# Pin its bytes before executing, since other rc.local blocks manage the host.
awk '/^  # Move any downloaded plugins/{inside=1} /^  PRIORITY_PLUGINS=/{inside=0} inside' /etc/rc.d/rc.local >/fixture/consume
[[ $(digest /fixture/consume) == dc4b285de331199a5d392c46fe741d0714e37905b335bb227ebd17705483bd61 ]]
CONFIG=/boot/config
log() { printf '%s\n' "$*"; }
source /fixture/consume >/fixture/consume.log
[[ ! -e $queue ]]
for id in "$a" "$b" "$sibling"; do
    cmp "$boot/$id.plg" "/fixture/v3/$id.plg"
    cmp "$boot/$id/payload" "/fixture/v3/$id.payload"
    cmp "$boot/$id/from-active" "/fixture/v2/$id.payload"
    [[ ! -e /fixture/ran-$id-3 ]]
done
cmp "$boot/$a/future" "/fixture/v3/$a.payload"
cmp "$boot/$b/fetched" /fixture/expected-download
[[ ! -e $boot/$b/future ]]
# rc.local's next phase installs the persistent manifest on a fresh runtime.
# Remove just this fixture's old in-memory registration before testing that step.
rm -- "$reg/$b.plg"
"$manager" install "$boot/$b.plg" >/fixture/consume-install.log 2>&1
cmp "$boot/$b/from-active" "/fixture/v2/$b.payload"
[[ $(readlink "$reg/$b.plg") == "$boot/$b.plg" && $("$manager" version "$reg/$b.plg") == 3 && $(cat "/fixture/ran-$b-3") == executed ]]
replay "$b"
[[ ! -e $queue && ! -e /fixture/ran-$sibling-3 ]]
cli reader call "$inventory" | jq -e '.items==[]' >/dev/null
echo 'PASS stock rc.local queue-move block and single stock install in the private boot tree, empty queue and post-consumption replay'
