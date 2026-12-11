# Run inside the guarded installed libvirt/PID/mount/network namespace.
[[ ${UNRAID_VM_FEDORA_E2E:-} == 1 && $$ == 1 ]]
stage=fedora-source
source_path=$binroot/origin/virtio-win-0.1.285.iso
expected=e14cf2b94492c3e925f0070ba7fdfedeb2048c91eea9c5a5afb30232a3976331
[[ -f $source_path && ! -L $source_path && $(stat -c %s "$source_path") == 789645312 ]]
[[ $(sha256sum "$source_path" | cut -d' ' -f1) == "$expected" ]]
[[ $(df -B1 --output=avail "$VM_LAB_DIR" | tail -1) -ge 850000000 && $(findmnt -T "$VM_LAB_DIR" -no SOURCE) == flash/cli-test-build ]]
mkdir -m 0700 /mnt/virtio-e2e-origin
mount --bind "$binroot/origin" /mnt/virtio-e2e-origin
mount -o remount,bind,ro /mnt/virtio-e2e-origin
stage=fedora-transfer
UNRAID_VM_FEDORA_BINDIR="$binroot" "$binroot/virtio-test" -test.run '^TestInstalledFedoraVirtIOTransferTLS$' -test.v -test.timeout=10m >transfer.log
cat transfer.log
grep -Eq '^--- PASS: TestInstalledFedoraVirtIOTransferTLS ' transfer.log
stage=fedora-optical
iso=virtio-win-0.1.285-1.iso
id=82f8627c-192f-459c-8824-ff278c807ba5
input=$(jq -nc --arg t "$id" '{target:$t}')
apply vm.create "$(jq -nc --arg t "$id" '{target:$t,name:"cli-official-media",hypervisor:"qemu",memory_mib:64,vcpus:1,cdrom:true}')"
apply vm.lifecycle.start "$input"
apply vm.cdrom.change "$(jq -nc --arg t "$id" --arg n "$iso" '{target:$t,drive:"sda",iso:$n}')"
for variant in live saved;do
  if [[ $variant == live ]];then virsh dumpxml "$id";else virsh dumpxml --inactive "$id";fi >"$variant.xml"
  [[ $(xmllint --xpath "string(/domain/devices/disk[@device='cdrom'][target/@dev='sda']/source/@file)" "$variant.xml") == "/mnt/user/isos/$iso" ]]
done
apply vm.cdrom.change "$(jq -nc --arg t "$id" '{target:$t,drive:"sda"}')"
for variant in live saved;do
  if [[ $variant == live ]];then virsh dumpxml "$id";else virsh dumpxml --inactive "$id";fi >"$variant.xml"
  [[ $(xmllint --xpath "count(/domain/devices/disk[@device='cdrom'][target/@dev='sda']/source/@file)" "$variant.xml") == 0 ]]
done
apply vm.lifecycle.force_stop "$input"
apply vm.delete "$(jq -nc --arg t "$id" '{target:$t,confirm:true}')"
[[ -z $(virsh list --all --uuid) ]]
cp /boot/config/domain.cfg private-before-select.cfg
apply vm.virtio.select "$(jq -nc --arg n "$iso" --arg h "$expected" '{target:$n,sha256:$h}')"
grep -Fxq "VIRTIOISO=\"/mnt/user/isos/$iso\"" /boot/config/domain.cfg
readop vm.virtio.info "$(jq -nc --arg n "$iso" '{target:$n}')"
jq -e --arg h "$expected" '.values.selected=="yes" and .values.sha256==$h' receipt.json >/dev/null
# Restore the private registry before removing the selected source through the CLI.
cp private-before-select.cfg /boot/config/domain.cfg
apply vm.virtio.remove "$(jq -nc --arg n "$iso" --arg h "$expected" '{target:$n,sha256:$h,confirm:true}')"
[[ ! -e /mnt/user/isos/$iso && -f $source_path ]]
echo 'PASS original Fedora release bytes, live and saved CD insertion/ejection, selection and native removal'
