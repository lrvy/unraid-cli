# Sourced by vm-private-libvirt.sh after private libvirtd and the native TLS agent start.
# Select ZFS or BTRFS through UNRAID_VM_FS_SNAPSHOT_E2E, one run per method.
(
set -euo pipefail
umask 077
method=${UNRAID_VM_FS_SNAPSHOT_E2E:?}
[[ $method == ZFS || $method == BTRFS ]]
[[ $EUID == 0 && $$ == 1 && $(virsh uri) == qemu:///system && -z $(virsh list --all --uuid) ]]
[[ $(readlink /proc/self/ns/mnt) != "$VM_OUTER_MNT" && $(readlink /proc/self/ns/pid) != "$VM_OUTER_PID" ]]
[[ $(readlink /proc/self/ns/net) != "$VM_OUTER_NET" && $(findmnt -no FSTYPE /mnt) == tmpfs ]]
[[ $(findmnt -no FSTYPE /boot/config) == tmpfs && $(findmnt -no FSTYPE /etc/libvirt) == tmpfs ]]
[[ $(findmnt -no FSTYPE /tmp) == tmpfs ]]
grep -qx 'version="7.4.1"' /etc/unraid-version
# The private /run has no host udev database. Read the same emulated serials
# from the kernel after the outer runner's lsblk identity check.
[[ $(sed 's/[[:space:]]*$//' /sys/class/block/nvme0n1/device/serial) == DEVBOOT1 ]]
printf '\000\200\000\024%-20s' DEVDATA1 | cmp -s - /sys/class/block/sda/device/vpd_pg80
[[ -z $(ip route show default) && $(ip -o link show up | awk -F': ' '{print $2}') == lo ]]
grep -qx 'mdState="STOPPED"' /var/local/emhttp/var.ini
grep -qx 'fsState="Stopped"' /var/local/emhttp/var.ini

id=10a43201-1ab5-46f3-b003-7aa638b769d1
scratch=$(mktemp -d /tmp/unraid-vm-fs.XXXXXXXX)
image=$scratch/backing.img
pool=cliVmFs${scratch##*.}
dataset=$pool/domain
mountroot=/mnt/$pool
domainroot=$mountroot/domains
dir=$domainroot/$id
guid=
loop=
mkdir -m 700 "$mountroot"

# ZFS pool names and loop devices are kernel-wide. Release only the device
# created with this private image; let a failing ownership check stop cleanup.
cleanup_fs() {
  local code=$? paths attached
  trap - EXIT
  if [[ -n $guid ]]; then
    paths=$(zpool status -LP "$pool") || exit 1
    [[ $(zpool get -H -o value guid "$pool") == "$guid" ]] || exit 1
    awk -v p="$image" '$1==p {n++} END { exit n!=1 }' <<<"$paths" || exit 1
    zpool export "$pool" || exit 1
  fi
  if [[ -n $loop ]]; then
    attached=$(losetup -lnO BACK-FILE "$loop") || exit 1
    [[ $attached == "$image" ]] || exit 1
    if mountpoint -q "$mountroot"; then
      [[ $(findmnt -nro SOURCE -M "$mountroot") == "$loop" ]] || exit 1
      umount "$mountroot" || exit 1
    fi
    losetup -d "$loop" || exit 1
  fi
  rm -f -- "$image" "$scratch/restricted" "$scratch/denial" "$scratch/lookup"
  rmdir -- "$scratch" || exit 1
  exit "$code"
}
trap cleanup_fs EXIT
truncate -s 256M "$image"
if [[ $method == ZFS ]]; then
  pools=$(zpool list -H -o name)
  if grep -Fxq "$pool" <<<"$pools"; then exit 1; fi
  zpool create -o cachefile=none -O mountpoint=none "$pool" "$image"
  guid=$(zpool get -H -o value guid "$pool")
  [[ $guid =~ ^[0-9]+$ ]]
  mkdir -m 700 "$domainroot"
  zfs create -o mountpoint="$dir" "$dataset"
  [[ $(findmnt -nro SOURCE -M "$dir") == "$dataset" ]]
  zfs create -o mountpoint="$mountroot/sibling" "$pool/sibling"
else
  mkfs.btrfs -q "$image"
  loop=$(losetup --find --show --nooverlap "$image")
  [[ $loop =~ ^/dev/loop[0-9]+$ && $(losetup -lnO BACK-FILE "$loop") == "$image" ]]
  mount -t btrfs -o subvolid=5,nosuid,nodev "$loop" "$mountroot"
  mkdir -m 700 "$domainroot"
  btrfs subvolume create "$dir" >/dev/null
  btrfs subvolume create "$mountroot/sibling" >/dev/null
fi
printf '%s\n' sibling-sentinel >"$mountroot/sibling/sentinel"
printf 'DOMAINDIR="%s/"\nMEDIADIR="/mnt/user/isos/"\n' "$domainroot" >/boot/config/domain.cfg
mkinput() { jq -nc --arg t "$id" --argjson v "$1" '{target:$t}+$v'; }
snap_input() {
  jq -nc --arg t "$id" --arg m "$method" --arg n "$1" --argjson more "${2:-null}" \
    '({target:$t,method:$m,name:$n,drives:["vda","vdb"],confirm:true} + ($more // {}))'
}
fs_denied() {
  local token=$1 body=$2 status=$3 reason=$4 code payload
  payload=$(jq -nc --argjson b "$body" '{action:"vm.external_snapshot.create",input:$b}')
  code=$({ printf 'Authorization: Bearer '; cat "$token"; } | curl --noproxy '*' -sS --cacert "$SSL_CERT_FILE" --header @- \
    --json "$payload" -o "$scratch/denial" -w '%{http_code}' "$server/api/v2/workflows/vm.external_snapshot/plans")
  [[ $code == "$status" ]]
  jq -e --arg c "$reason" '.code==$c' "$scratch/denial" >/dev/null
}
fs_snap_count() {
  if [[ $method == ZFS ]]; then
    zfs list -H -r -t filesystem,snapshot -o name "$dataset" | awk -v d="$dataset@" 'index($0,d)==1{n++}END{print n+0}'
  else
    btrfs subvolume list -r "$mountroot" | awk 'NF{n++}END{print n+0}'
  fi
}
assert_original() {
  [[ $(head -c 9 "$dir/vda.raw") == marker-va && $(head -c 9 "$dir/vdb.raw") == marker-vb ]]
  [[ $(cat "$mountroot/sibling/sentinel") == sibling-sentinel && $(virsh domstate "$id") == 'shut off' ]]
}
apply vm.create "$(mkinput '{"name":"cli-offline-fs","hypervisor":"qemu","memory_mib":64,"vcpus":1}')"
for drive in vda vdb; do
  apply vm.disk.create "$(mkinput "$(jq -nc --arg d "$drive" '{drive:$d,format:"raw",size_mib:8}')")"
done
printf marker-va | dd of="$dir/vda.raw" bs=1 conv=notrunc status=none
printf marker-vb | dd of="$dir/vdb.raw" bs=1 conv=notrunc status=none
assert_original

# A sibling file inside the selected dataset/subvolume and a missing drive
# scope must each stop preflight before any filesystem snapshot is created.
printf 'unselected data\n' >"$dir/neighbor.raw"
fs_denied "$VM_LAB_DIR/operator" "$(snap_input Retain)" 502 backend
[[ $(fs_snap_count) == 0 && $(cat "$dir/neighbor.raw") == 'unselected data' ]]
rm -- "$dir/neighbor.raw"
admin token issue --out "$scratch/restricted" --actions vm.external_snapshot.create \
  --targets "vm:$id,snapshot:$id/Retain,vm-disk:$id/vda" >/dev/null
fs_denied "$scratch/restricted" "$(snap_input Retain)" 403 forbidden
[[ $(fs_snap_count) == 0 ]]

# Verify that the native storage copy survives live-file changes.
req=9e969614-ce6a-49cf-905f-da9fdcb4bb6c
cli call vm.external_snapshot.create --input "$(snap_input Retain)" --apply --request-id "$req" >receipt.json
jq -e '.status=="succeeded" and all(.results[];.status=="succeeded")' receipt.json >/dev/null
cli run lookup "$req" >"$scratch/lookup"
jq -e -s '.[0]==.[1]' receipt.json "$scratch/lookup" >/dev/null
[[ $(fs_snap_count) == 1 ]]
readop vm.external_snapshots.get "$(mkinput '{}')"
jq -e --arg m "$method" '.values.count=="1" and .values["Retain.method"]==$m' receipt.json >/dev/null
printf changed-1 | dd of="$dir/vda.raw" bs=1 conv=notrunc status=none
printf changed-2 | dd of="$dir/vdb.raw" bs=1 conv=notrunc status=none
apply vm.external_snapshot.revert "$(snap_input Retain)"
assert_original
readop vm.external_snapshots.get "$(mkinput '{}')"
if [[ $method == BTRFS ]]; then
  # A writable clone became active. The named read-only source is reusable
  # until a separately authorized request deletes it.
  jq -e '.values.count=="1" and .values["Retain.method"]=="BTRFS"' receipt.json >/dev/null
  [[ $(fs_snap_count) == 1 ]]
  apply vm.external_snapshot.remove "$(snap_input Retain '{"delete_images":true}')"
  readop vm.external_snapshots.get "$(mkinput '{}')"
fi
jq -e '.values.count=="0"' receipt.json >/dev/null
[[ $(fs_snap_count) == 0 ]]

apply vm.external_snapshot.create "$(snap_input Drop)"
[[ $(fs_snap_count) == 1 ]]
apply vm.external_snapshot.remove "$(snap_input Drop '{"delete_images":true}')"
[[ $(fs_snap_count) == 0 ]]
readop vm.external_snapshots.get "$(mkinput '{}')"
jq -e '.values.count=="0"' receipt.json >/dev/null
assert_original
if [[ $method == ZFS && ${UNRAID_VM_FS_SNAPSHOT_ANCESTOR:-} == 1 ]]; then
  apply vm.external_snapshot.create "$(snap_input Baseline)"
  printf middle-01 | dd of="$dir/vda.raw" bs=1 conv=notrunc status=none
  apply vm.external_snapshot.create "$(snap_input Middle)"
  printf recent-02 | dd of="$dir/vdb.raw" bs=1 conv=notrunc status=none
  apply vm.external_snapshot.create "$(snap_input Recent)"
  [[ $(fs_snap_count) == 3 ]]
  if cli plan vm.external_snapshot.revert --input "$(snap_input Baseline '{"newer":["Recent"]}')"       >"$scratch/denial" 2>&1; then exit 1; fi
  [[ $(fs_snap_count) == 3 ]]
  apply vm.external_snapshot.revert "$(snap_input Baseline '{"newer":["Middle","Recent"]}')"
  assert_original
  [[ $(fs_snap_count) == 0 ]]
  readop vm.external_snapshots.get "$(mkinput '{}')"
  jq -e '.values.count=="0"' receipt.json >/dev/null
  echo 'PASS ZFS ancestor revert and explicit retirement of both newer checkpoints'
fi
apply vm.delete "$(mkinput '{"confirm":true}')"
[[ -z $(virsh list --all --uuid) ]]
printf 'PASS %s native VM filesystem snapshots, two disk markers restored, sibling and exact grants checked\n' "$method"
)
