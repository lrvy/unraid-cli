#!/bin/bash
# Run in a mode-0700 guest directory with this script and the candidate CLI and
# Agent. The real guest array stays stopped. Only the private slot inventory
# reports Started, allowing the native file adapters to operate on tmpfs.
set -eEuo pipefail
umask 077
trap 'echo "guest file-slot assertion failed at line $LINENO" >&2' ERR
a=cli-e2e-acl-a
b=cli-e2e-acl-b
orphan=cli-e2e-orphan
value() { awk -F= -v key="$2" '$1==key {gsub(/["\r]/,"",$2); print $2}' "$1"; }
real_guest() {
    [[ $(id -u) == 0 && $(uname -m) == x86_64 ]]
    grep -qx 'version="7.4.1"' /etc/unraid-version
    grep -q -- '-Unraid$' /proc/sys/kernel/osrelease
    [[ $(lsblk -ndo SERIAL /dev/nvme0n1 | xargs) == DEVBOOT1 && $(lsblk -ndo SERIAL /dev/sda | xargs) == DEVDATA1 ]]
    [[ $(value /var/local/emhttp/var.ini mdState) == STOPPED && $(value /var/local/emhttp/var.ini fsState) == Stopped ]]
}
if [[ $# == 0 ]]; then
    real_guest
    [[ $(stat -c '%a:%u' .) == 700:0 && -x ./unraid-agent && -x ./unraid-cli ]]
    export slot_bin="$PWD" slot_boot slot_net slot_mnt slot_tmp
    slot_boot=$(cat /proc/sys/kernel/random/boot_id)
    slot_net=$(readlink /proc/self/ns/net)
    slot_mnt=$(readlink /proc/self/ns/mnt)
    slot_tmp=$(mktemp -d /tmp/unraid-file-slots.XXXXXXXX)
    trap 'rm -rf -- "$slot_tmp"' EXIT
    # Require the fixture names to be absent on both sides of the namespace.
    for p in "/mnt/user/$a" "/mnt/user/$b" "/boot/config/shares/$a.cfg" "/boot/config/shares/$b.cfg"; do
        [[ ! -e $p && ! -L $p ]]
    done
    unshare --mount --net --pid --fork --mount-proc --propagation private /bin/bash "$0" inside
    real_guest
    [[ $(cat /proc/sys/kernel/random/boot_id) == "$slot_boot" ]]
    for p in "/mnt/user/$a" "/mnt/user/$b" "/boot/config/shares/$a.cfg" "/boot/config/shares/$b.cfg"; do
        [[ ! -e $p && ! -L $p ]]
    done
    echo 'PASS both fixture names absent in original guest mounts; array remains STOPPED'
    exit 0
fi
[[ $# == 1 && $1 == inside && $$ == 1 && $(readlink /proc/self/ns/mnt) != "$slot_mnt" && $(readlink /proc/self/ns/net) != "$slot_net" ]]
[[ $(cat /proc/sys/kernel/random/boot_id) == "$slot_boot" && $(stat -c '%a:%u' "$slot_tmp") == 700:0 ]]
cd "$slot_tmp"
ip link set lo up
# Linux may also create a DOWN tunl0 in a fresh namespace.
ip -j link show | jq -e '[.[] | select(.flags|index("UP")) | .ifname] == ["lo"]' >/dev/null
ip -j address show | jq -e 'all(.[].addr_info[]; .scope != "global")' >/dev/null
for family in -4 -6; do
    ip -j "$family" route show table all | jq -e 'all(.[]; .dst != "default" and .dst != "0.0.0.0/0" and .dst != "::/0")' >/dev/null
done
# Mount over existing guest directories first. No mount point is created on the
# actual boot volume, /mnt or emhttp database. Disable the two array controls
# in this namespace even if a later test accidentally requests them.
for path in /mnt /boot /var/local/emhttp; do mount -t tmpfs -o mode=0755,nosuid,nodev tmpfs "$path"; done
for binary in /usr/local/sbin/emcmd /usr/local/sbin/mdcmd; do
    [[ -e $binary ]]
    mount --bind /dev/null "$binary"
    [[ ! -x $binary ]]
done
mkdir -p /mnt/user /mnt/disk1 /boot/config/shares
mount -t tmpfs -o mode=0755,size=96m,nosuid,nodev tmpfs /mnt/user
mount --bind /mnt/user /mnt/disk1
[[ $(findmnt -n -o FSTYPE -T /mnt/user) == tmpfs ]]
mkdir -- "/mnt/user/$a" "/mnt/user/$b"
for id in "$a" "$b"; do
    printf 'shareComment="isolated file slot"\n' >"/boot/config/shares/$id.cfg"
    printf '[%s]\nexclusive="no"\n' "$id" >> /var/local/emhttp/shares.ini
done
cat > /var/local/emhttp/var.ini <<'INI'
mdState="STARTED"
fsState="Started"
shareUser="e"
mdNumDisks="1"
INI
cat > /var/local/emhttp/disks.ini <<'INI'
[disk1]
type="Data"
fsStatus="Mounted"
INI
: >/var/local/emhttp/sec.ini
: >/var/local/emhttp/sec_nfs.ini
endpoint=https://127.0.0.1:19446
agent() { "$slot_bin/unraid-agent" --state-dir "$slot_tmp/state" "$@"; }
invoke() { local subject=$1; shift; "$slot_bin/unraid-cli" --server "$endpoint" --token-file "$slot_tmp/$subject" "$@"; }
cli() { invoke both "$@"; }
only_a() { invoke one "$@"; }
agent policy set --only-write-domain shares >/dev/null
agent policy set --domain storage=read_write >/dev/null
actions=shares.list.get,shares.config.get,shares.cleanup,shares.files.list,shares.files.search,shares.files.properties.get,shares.directory.create,shares.file.write,shares.file.read,shares.file.copy,shares.file.rename,shares.file.delete,shares.file.permissions.update,shares.usage.compute,storage.newperms.apply
agent token issue --out "$slot_tmp/list" --actions shares.list.get >/dev/null
agent token issue --out "$slot_tmp/orphan" --actions shares.cleanup,shares.config.get --targets "share:$orphan" >/dev/null
agent token issue --out "$slot_tmp/files" --actions shares.file.write --targets "share:$a" >/dev/null
agent token issue --out "$slot_tmp/both" --actions "$actions" --targets "share:$a,share:$b" >/dev/null
agent token issue --out "$slot_tmp/one" --actions "$actions" --targets "share:$a" >/dev/null
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj /CN=127.0.0.1 -addext 'subjectAltName=IP:127.0.0.1' -keyout key.pem -out cert.pem >/dev/null 2>&1
export SSL_CERT_FILE="$slot_tmp/cert.pem" NO_PROXY='*' no_proxy='*'
unset UNRAID_TOKEN UNRAID_API_KEY
"$slot_bin/unraid-agent" --state-dir "$slot_tmp/state" --adapters native --listen 127.0.0.1:19446 --tls-key "$slot_tmp/key.pem" --tls-cert "$slot_tmp/cert.pem" >agent.log 2>&1 &
pid=$!
trap 'kill "$pid" 2>/dev/null || true; wait "$pid" 2>/dev/null || true' EXIT
for _ in {1..100}; do
    if cli info > info.json 2>/dev/null; then break; fi
    sleep .1
done
ss -Hlnpt 'sport = :19446' | grep -F '127.0.0.1:19446' | grep -Fq "pid=$pid,"
boot_version="boot:$(printf %s "$slot_boot" | sha256sum | cut -d' ' -f1)"
jq -e --arg v "$boot_version" '.capabilities.keys.local.version==$v' info.json >/dev/null
echo 'PASS candidate CLI and TLS Agent on isolated 7.4.1 kernel; synthetic emhttp inventory and tmpfs slots'
plan() {
    cli plan "$1" --input "$2" > plan.json
    jq -e --arg v "$boot_version" '.backend=="local" and .native_version==$v and (.versions|length)>0 and all(.versions[];startswith("native:"))' plan.json >/dev/null
}
apply() {
    plan "$1" "$2"
    cli call "$1" --apply --plan "$(jq -er .id plan.json)" --input "$2" > run.json
    jq -e '.status=="succeeded" and (.results|length)>0 and all(.results[]; .status=="succeeded" and (.evidence.ref|length)>0)' run.json >/dev/null
}
read_action() { cli call "$1" --input "$2"; }
expect_http() {
    local status=$1; shift
    if "$@" >rejected.out 2>rejected.err; then echo "unexpected success, expected HTTP $status" >&2; return 1; fi
    grep -Eq "^agent returned HTTP ${status}$" rejected.err
}
A() { jq -nc --arg t "$a" "$@" ; }
B() { jq -nc --arg t "$b" "$@" ; }
both_targets() { jq -nc --arg t "$a" --arg d "$b" "$@"; }
invoke list call shares.list.get | jq -e --arg a "$a" --arg b "$b" '.items==[$a,$b]' >/dev/null
expect_http 403 only_a call shares.list.get
only_a call shares.list.get --input "$(A '{target:$t}')" | jq -e --arg a "$a" '.items==[$a]' >/dev/null
expect_http 403 only_a call shares.files.list --input "$(B '{target:$t}')"
only_a call shares.config.get --input "$(A '{target:$t}')" | jq -e '.values.comment=="isolated file slot" and .values.exclusive=="no"' >/dev/null
expect_http 403 only_a call shares.config.get --input "$(B '{target:$t}')"
printf 'shareComment="temporary orphan"\n' >"/boot/config/shares/$orphan.cfg"
orphan_input=$(jq -nc --arg t "$orphan" '{target:$t,confirm:true}')
native_orphan_count() {
    (cd /usr/local/emhttp && php -d short_open_tag=1 -d display_errors=0 -r '
        $docroot = "/usr/local/emhttp";
        $_SERVER["DOCUMENT_ROOT"] = $docroot;
        $var = ["SYS_ARRAY_SLOTS"=>3];
        $_POST = ["cleanup"=>0];
        require $docroot."/plugins/dynamix/include/ShareList.php";
    ' 2>"$slot_tmp/native-orphan.log")
}
[[ $(native_orphan_count) == 1 ]]
before_a=$(sha256sum "/boot/config/shares/$a.cfg")
before_b=$(sha256sum "/boot/config/shares/$b.cfg")
invoke orphan call shares.config.get --input "$(jq -nc --arg t "$orphan" '{target:$t}')" | jq -e '.values.comment=="temporary orphan"' >/dev/null
expect_http 403 only_a plan shares.cleanup --input "$orphan_input"
invoke orphan call shares.cleanup --apply --input "$orphan_input" | jq -e --arg id "$orphan" '.status=="succeeded" and .results[0].evidence.ref==("removed:"+$id)' >/dev/null
[[ ! -e "/boot/config/shares/$orphan.cfg" && $(sha256sum "/boot/config/shares/$a.cfg") == "$before_a" && $(sha256sum "/boot/config/shares/$b.cfg") == "$before_b" ]]
[[ $(native_orphan_count) == 0 ]]
echo 'PASS scoped config read and orphan-only cleanup, original ShareList.php count one to zero, both active sibling configs intact'

mkdir_in=$(A '{target:$t,path:"album"}')
apply shares.directory.create "$mkdir_in"
[[ $(stat -c '%u:%g:%a' "/mnt/user/$a/album") == 99:100:777 ]]
jq -e '.results[0].evidence.values | .uid=="99" and .gid=="100" and .mode=="777"' run.json >/dev/null
request=$(jq -er .request_id run.json)
jq -S . run.json > receipt.json
cli run lookup "$request" | jq -S . | cmp -s - receipt.json
cli call shares.directory.create --apply --request-id "$request" --input "$mkdir_in" | jq -S . | cmp -s - receipt.json
expect_http 409 cli call shares.directory.create --apply --request-id "$request" --input "$(A '{target:$t,path:"other"}')"
[[ ! -e /mnt/user/$a/other ]]
printf 'slot payload\000\377\n' > payload.bin
size=$(stat -c %s payload.bin)
digest=$(sha256sum payload.bin | cut -d' ' -f1)
cli artifact put --file payload.bin --action shares.file.write --target "share:$a" > upload.json
aid=$(jq -er .id upload.json)
expect_http 403 only_a artifact put --file payload.bin --action shares.file.write --target "share:$b"
expect_http 403 invoke files artifact put --file payload.bin --action storage.newperms.apply --target "share:$a"
apply shares.file.write "$(A --arg id "$aid" '{target:$t,path:"album/source.BIN",artifact_id:$id}')"
jq -e --arg h "$digest" --arg s "$size" '.results[0].evidence.values | .sha256==$h and .size==$s' run.json >/dev/null
cmp -s payload.bin "/mnt/user/$a/album/source.BIN"
copy_in=$(both_targets '{target:$t,path:"album/source.BIN",destination_share:$d,destination:"copy.bin"}')
expect_http 403 only_a plan shares.file.copy --input "$copy_in"
[[ ! -e /mnt/user/$b/copy.bin ]]
apply shares.file.copy "$copy_in"
cmp -s "/mnt/user/$a/album/source.BIN" "/mnt/user/$b/copy.bin"
read_action shares.file.read "$(B '{target:$t,path:"copy.bin"}')" > download.json
did=$(jq -er --arg h "$digest" --argjson s "$size" 'select(.sha256==$h and .size==$s)|.id' download.json)
expect_http 403 only_a artifact get "$did" --out denied.bin
[[ ! -e denied.bin ]]
cli artifact get "$did" --out download.bin
cmp -s payload.bin download.bin
echo 'PASS scoped list, directory creation and receipt replay; binary artifact upload/download, cross-share copy and target/domain denials'
apply shares.file.copy "$(A '{target:$t,path:"album/source.BIN",destination:"album/second.bin"}')"
read_action shares.files.search "$(A '{target:$t,pattern:"*.BiN",limit:1}')" | jq -e '.truncated==true and (.items|length)==1 and (.items[0]=="album/second.bin" or .items[0]=="album/source.BIN")' >/dev/null
read_action shares.files.search "$(A '{target:$t,pattern:"*.BiN",limit:2}')" | jq -e '.truncated==false and .items==["album/second.bin","album/source.BIN"]' >/dev/null
read_action shares.files.properties.get "$(A '{target:$t,paths:["album"]}')" | jq -e --argjson size "$size" '.files==2 and .directories==1 and .bytes==($size*2) and .locations==["disk1"]' >/dev/null
apply shares.usage.compute "$(A '{target:$t}')"
usage=$(du -sb -- "/mnt/disk1/$a" | cut -f1)
printf 'Measured usage (bytes) du=%s agent_disk1=%s agent_total=%s\n' "$usage" "$(jq -r '.results[0].evidence.values.disk1' run.json)" "$(jq -r '.results[0].evidence.values["disk.total"]' run.json)"
jq -e --arg s "$usage" '.results[0].evidence.values|.disk1==$s and .["disk.total"]==$s' run.json >/dev/null
apply shares.file.rename "$(B '{target:$t,path:"copy.bin",destination:"renamed.bin"}')"
[[ ! -e /mnt/user/$b/copy.bin ]]
cmp -s payload.bin "/mnt/user/$b/renamed.bin"
apply shares.file.copy "$(both_targets '{target:$d,path:"renamed.bin",destination_share:$t,destination:"moved.bin",move:true}')"
[[ ! -e /mnt/user/$b/renamed.bin ]]
cmp -s payload.bin "/mnt/user/$a/moved.bin"
echo 'PASS search truncation at one and two results, selection properties, measured usage, rename and cross-share move'
chmod_in=$(A '{target:$t,path:"album/source.BIN",mode:"640"}')
plan shares.file.permissions.update "$chmod_in"
chmod 0411 "/mnt/user/$a/album/source.BIN"
expect_http 409 cli call shares.file.permissions.update --apply --plan "$(jq -er .id plan.json)" --input "$chmod_in"
[[ $(stat -c %a "/mnt/user/$a/album/source.BIN") == 411 ]]
apply shares.file.permissions.update "$(A '{target:$t,path:"album",mode:"640",uid:0,gid:0,recursive:true}')"
jq -e '.results[0].evidence.values | .entries=="3" and .mode=="640" and .uid=="0" and .gid=="0"' run.json >/dev/null
for path in album album/source.BIN album/second.bin; do [[ $(stat -c '%u:%g:%a' "/mnt/user/$a/$path") == 0:0:640 ]]; done
printf 'isolated sibling\n' > "/mnt/user/$b/sentinel"
chmod 0600 "/mnt/user/$b/sentinel"
other=$(stat -c '%d:%i:%u:%g:%a:%s' "/mnt/user/$b/sentinel")
expect_http 403 only_a plan storage.newperms.apply --input "$(B '{target:$t,confirm:true}')"
apply storage.newperms.apply "$(A '{target:$t,confirm:true}')"
jq -e '.results[0].evidence.values | .state=="verified" and .uid=="99" and .gid=="100" and .files=="3" and .directories=="2"' run.json >/dev/null
for path in "/mnt/user/$a" "/mnt/user/$a/album"; do [[ $(stat -c '%u:%g:%a' "$path") == 99:100:777 ]]; done
for path in album/source.BIN album/second.bin moved.bin; do [[ $(stat -c '%u:%g:%a' "/mnt/user/$a/$path") == 99:100:666 ]]; done
[[ $(stat -c '%d:%i:%u:%g:%a:%s' "/mnt/user/$b/sentinel") == "$other" ]]
apply shares.file.delete "$(A '{target:$t,path:"album",confirm:true}')"
[[ ! -e /mnt/user/$a/album ]]
read_action shares.files.list "$(A '{target:$t}')" | jq -e '.items==["moved.bin"]' >/dev/null
echo 'PASS stale permission plan rejected, recursive ownership/mode verified, scoped New Permissions and recursive deletion'
# Use the byte-exact 16 MiB transport and file boundary, plus one byte
# beyond it. A sparse source has data in its last byte to catch short reads.
limit=$((16*1024*1024))
truncate -s "$((limit-1))" boundary.bin
printf Z >> boundary.bin
cli artifact put --file boundary.bin --action shares.file.write --target "share:$a" > upload.json
apply shares.file.write "$(A --arg i "$(jq -er .id upload.json)" '{target:$t,path:"boundary.bin",artifact_id:$i}')"
read_action shares.file.read "$(A '{target:$t,path:"boundary.bin"}')" > download.json
did=$(jq -er --arg h "$(sha256sum boundary.bin | cut -d' ' -f1)" --argjson n "$limit" 'select(.size==$n and .sha256==$h)|.id' download.json)
cli artifact get "$did" --out boundary-down.bin
cmp -s boundary.bin boundary-down.bin
printf X >> boundary.bin
expect_http 413 cli artifact put --file boundary.bin --action shares.file.write --target "share:$a"
[[ $(stat -c %s "/mnt/user/$a/boundary.bin") == "$limit" ]]
echo 'PASS exact 16 MiB file round-trip; 16 MiB plus one upload rejected without changing the published file'
