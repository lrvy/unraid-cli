# Sourced after the guarded launcher has created an empty, private libvirt instance.
[[ ${UNRAID_VM_E2E:-} == 1 && ${UNRAID_VM_EXTERNAL_MEMORY_E2E:-} == 1 && $$ == 1 ]]
[[ $(readlink /proc/self/ns/net) != "$VM_OUTER_NET" && $(readlink /proc/self/ns/mnt) != "$VM_OUTER_MNT" ]]
[[ $(pwd -P) == "$VM_LAB_DIR" && $(virsh uri) == qemu:///system && -z $(virsh list --all --uuid) ]]
[[ $(findmnt -nro TARGET -T /mnt/user/domains) == /mnt/user/domains && -f "$binroot/snapshot-init" ]]
id=450e02df-8390-42ee-bcb1-cfbaa47813db
dir=/mnt/user/domains/$id
input=$(jq -nc --arg id "$id" '{target:$id}')
memory_apply() { apply "$1" "$(jq -nc --arg id "$id" --argjson v "$2" '{target:$id}+$v')"; }
snapshot_body() { jq -nc --argjson v "$1" '{drives:["vda","vdb"],method:"QEMU",confirm:true}+$v'; }
ram_receipt() {
  local run
  run=$(jq -er '.id' receipt.json)
  cli run lookup "$run" >lookup.json
  jq -e --arg run "$run" '.id==$run and .status=="succeeded"' lookup.json >/dev/null
}
memory_apply vm.create '{"name":"cli-ram-fixture","hypervisor":"qemu","memory_mib":256,"vcpus":1}'
for drive in vda vdb; do
  memory_apply vm.disk.create "$(jq -nc --arg d "$drive" '{drive:$d,format:"raw",size_mib:4}')"
done
qemu-io -f raw -c 'write -P 0x11 0 4k' "$dir/vda.raw" >/dev/null
qemu-io -f raw -c 'write -P 0x22 0 4k' "$dir/vdb.raw" >/dev/null
mkdir -p ram-initrd/{dev,proc,sys}
cp "$binroot/snapshot-init" ram-initrd/init
(cd ram-initrd && find . | cpio -o -H newc 2>/dev/null | gzip -1 >../ram-initrd.gz)
virsh dumpxml --inactive "$id" >ram-input.xml
php -r '
$d=new DOMDocument();$d->load("ram-input.xml");$q=new DOMXPath($d);
function add($p,$n,$v=null){global $d;$e=$p->appendChild($d->createElement($n));if($v!==null)$e->appendChild($d->createTextNode($v));return $e;}
foreach($q->query("/domain/devices/serial|/domain/devices/console|/domain/os/boot") as $e)$e->parentNode->removeChild($e);
$os=$q->query("/domain/os")->item(0);add($os,"kernel","/boot/bzimage");add($os,"initrd",getcwd()."/ram-initrd.gz");add($os,"cmdline","console=ttyS0,115200 quiet panic=-1 rdinit=/init unraid_cli_snapshot_fixture=1");
$s=add($q->query("/domain/devices")->item(0),"serial");$s->setAttribute("type","file");$src=add($s,"source");$src->setAttribute("path",getcwd()."/serial.log");$src->setAttribute("append","on");add($s,"target")->setAttribute("port","0");
$d->save("ram-domain.xml");'
virsh define ram-domain.xml >/dev/null
apply vm.lifecycle.start "$input"
for _ in {1..200}; do
  if [[ -s serial.log ]] && grep -Eq '^SNAPMEM .* [3-9][[:space:]]*$' serial.log; then break; fi
  sleep 0.5
done
read -r marker boot nonce counter < <(awk '/^SNAPMEM /{gsub(/\r/,"");s=$0} END{print s}' serial.log)
[[ $marker == SNAPMEM && $boot =~ ^[a-f0-9-]{36}$ && $nonce =~ ^[a-f0-9]{32}$ && $counter -ge 3 ]]
# Verify the managed save contains live guest state before taking the external checkpoint.
apply vm.lifecycle.managed_save "$input"
[[ $(virsh domstate "$id") == 'shut off' ]]
[[ $(virsh managedsave-dumpxml "$id" | xmllint --xpath 'string(/domain/uuid)' -) == "$id" ]]
size=$(stat -c %s serial.log)
apply vm.lifecycle.managed_restore "$input"
[[ $(virsh domstate "$id") == running ]]
for _ in {1..120}; do
  if tail -c "+$((size+1))" serial.log | grep -E "^SNAPMEM $boot $nonce [0-9]+" >managed-restored; then break; fi
  sleep .25
done
[[ -s managed-restored ]]
if virsh managedsave-dumpxml "$id" >/dev/null 2>&1; then exit 1; fi
echo 'PASS native managed RAM save and restore, same boot ID and RAM-only nonce'
live=$(snapshot_body '{"name":"Live","memory":true}')
memory_apply vm.external_snapshot.create "$live"
ram_receipt
[[ $(virsh domstate "$id") == running && $(stat -c %s "$dir/memoryLive.mem") -gt 65536 ]]
[[ $(virsh save-image-dumpxml "$dir/memoryLive.mem" | xmllint --xpath 'string(/domain/uuid)' -) == "$id" ]]
for drive in vda vdb; do
  qemu-img info -U --backing-chain --output=json "$dir/$drive.Liveqcow2" | jq -e 'length==2 and .[1].format=="raw"' >/dev/null
done
sleep 5
apply vm.lifecycle.force_stop "$input"
old=$(awk '/^SNAPMEM /{gsub(/\r/,"");n=$4} END{print n}' serial.log)
size=$(stat -c %s serial.log)
[[ $old -gt $counter && $(virsh domstate "$id") == 'shut off' ]]
qemu-io -f qcow2 -c 'write -P 0x33 0 4k' "$dir/vda.Liveqcow2" >/dev/null
qemu-io -f qcow2 -c 'write -P 0x44 0 4k' "$dir/vdb.Liveqcow2" >/dev/null
restore=$(snapshot_body '{"name":"Live","memory":true,"branch":"Recovered"}')
memory_apply vm.external_snapshot.revert "$restore"
ram_receipt
[[ $(virsh domstate "$id") == running ]]
for _ in {1..180}; do
  tail -c "+$((size+1))" serial.log | awk '/^SNAPMEM /{gsub(/\r/,"");print;exit}' >first-restored
  [[ ! -s first-restored ]] || break
  sleep .5
done
read -r marker2 boot2 nonce2 restored <first-restored
[[ $marker2 == SNAPMEM && $boot2 == "$boot" && $nonce2 == "$nonce" && $restored -lt $old ]]
printf 'PASS native RAM restore, identical guest boot ID and RAM nonce, serial counter %d -> %d\n' "$old" "$restored"
apply vm.lifecycle.force_stop "$input"
# Each pair of branch disks is independently inspected after stopping the target.
for drive in vda vdb; do
  saved=0x11; changed=0x33
  if [[ $drive == vdb ]]; then saved=0x22; changed=0x44; fi
  qemu-io -r -f qcow2 -c "read -P $saved 0 4k" "$dir/$drive.Recoveredqcow2" >/dev/null
  qemu-io -r -f qcow2 -c "read -P $changed 0 4k" "$dir/$drive.Liveqcow2" >/dev/null
done
# Detach from the writable branch while preserving both sibling checkpoints.
restore=$(snapshot_body '{"name":"Recovered","branch":"Other"}')
memory_apply vm.external_snapshot.revert "$restore"
restore=$(snapshot_body '{"name":"Recovered","newer":["Other"],"branch":"Fresh"}')
memory_apply vm.external_snapshot.revert "$restore"
ram_receipt
for drive in vda vdb; do
  [[ $(virsh domblklist "$id" --inactive | awk -v d="$drive" '$1==d{print $2}') == "$dir/$drive.Freshqcow2" ]]
  [[ -e "$dir/$drive.Otherqcow2" && -e "$dir/$drive.Liveqcow2" && -e "$dir/$drive.Recoveredqcow2" ]]
done
echo 'PASS two-disk cross-branch restore, original and departing disk heads retained'
memory_apply vm.external_snapshot.revert "$(snapshot_body '{"name":"Fresh"}')"
for name in Fresh Other Recovered Live; do
  memory_apply vm.external_snapshot.remove "$(snapshot_body "$(jq -nc --arg n "$name" '{name:$n,delete_images:true}')")"
  for drive in vda vdb; do [[ ! -e "$dir/$drive.${name}qcow2" ]]; done
done
[[ ! -e "$dir/memoryLive.mem" && ! -e "$dir/Live.running" ]]
readop vm.external_snapshots.get "$input"; jq -e '.values.count=="0"' receipt.json >/dev/null
memory_apply vm.delete '{"confirm":true}'
[[ -z $(virsh list --all --uuid) ]]
echo 'PASS physical memory, saved XML and four authorized pairs of overlays removed'
