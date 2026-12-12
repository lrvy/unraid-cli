# Sourced only by vm-private-libvirt.sh inside its private PID/mount/network namespace.
[[ ${UNRAID_VM_S4_E2E:-} == 1 && $$ == 1 && $(ip -o link show up | awk -F": " '{print $2}') == lo ]]
[[ $(virsh list --all --uuid) == "" && -x $binroot/kit/init ]]
stage=s4-initramfs
(cd "$binroot/kit" && sha256sum -c SHA256SUMS >"$VM_LAB_DIR/kit-verified")
mkdir -p initrd/{dev,sys,proc,run}
cp -a "$binroot/kit/modules" "$binroot/kit/init" initrd/
# The installed Unraid qemu-ga is the real implementation of guest-suspend-disk.
# Its fixed runtime libraries are copied into the diskless diagnostic guest.
for exe in /usr/bin/qemu-ga /bin/sh;do
  cp -L --parents "$exe" initrd
  while IFS= read -r lib; do
    [[ $lib == /lib*/* || $lib == /usr/lib*/* ]]
    cp -L --parents "$lib" initrd
  done < <(ldd "$exe" | awk '/=> \//{print $3} $1~/^\//{print $1}' | sort -u)
done
(cd initrd && find . | cpio -o -H newc 2>/dev/null | gzip -1 >../s4-initrd.gz)
id=aab7bdb1-88f7-4a76-a23c-8b8b098444ea
input=$(jq -nc --arg t "$id" '{target:$t}')
truncate -s 384M s4.raw
[[ -f s4.raw && ! -L s4.raw && $(realpath s4.raw) == "$VM_LAB_DIR/s4.raw" ]]
mkswap --label cli-s4 s4.raw >/dev/null
signature(){ dd if=s4.raw bs=1 skip=4086 count=10 status=none | tr -d '\000'; }
[[ $(signature) == SWAPSPACE2 ]]
# No host devices, network, secondary block device or guest OS root volume.
cat >s4.xml <<XML
<domain type='qemu'>
  <name>cli-s4-private</name><uuid>$id</uuid>
  <memory unit='MiB'>256</memory><vcpu>2</vcpu>
  <os><type arch='x86_64'>hvm</type><kernel>$binroot/kit/vmlinuz</kernel><initrd>$VM_LAB_DIR/s4-initrd.gz</initrd>
    <cmdline>console=ttyS0,115200 quiet panic=-1 rdinit=/init unraid_cli_s4_fixture=1</cmdline></os>
  <features><acpi/><apic/></features><pm><suspend-to-disk enabled='yes'/></pm>
  <devices>
    <disk type='file' device='disk'><driver name='qemu' type='raw' cache='writeback'/><source file='$VM_LAB_DIR/s4.raw'/><target dev='vda' bus='virtio'/><serial>cli-s4-swap</serial></disk>
    <channel type='unix'><target type='virtio' name='org.qemu.guest_agent.0'/></channel>
    <serial type='file'><source path='$VM_LAB_DIR/s4-serial.log' append='on'/><target port='0'/></serial>
  </devices>
</domain>
XML
virsh define --validate s4.xml >/dev/null
[[ $(virsh domuuid cli-s4-private) == "$id" ]]
stage=s4-boot
apply vm.lifecycle.start "$input"
wait_serial(){
  local pattern=$1
  for _ in {1..240};do
    if grep -Eq "$pattern" s4-serial.log 2>/dev/null;then return 0;fi
    if grep -q '^S4_ERROR' s4-serial.log 2>/dev/null;then grep '^S4_ERROR' s4-serial.log | tail -1;return 1;fi
    sleep .5
  done
  return 1
}
wait_serial '^S4_MEMORY '
boot=$(awk '/^S4_READY /{print $2;exit}' s4-serial.log)
marker=$(awk '/^S4_READY /{print $3;exit}' s4-serial.log | tr -d '\r')
[[ $boot =~ ^[0-9a-f-]{36}$ && $marker =~ ^[0-9a-f]{32}$ ]]
for _ in {1..80};do
  if virsh qemu-agent-command "$id" '{"execute":"guest-info"}' >qga.json 2>/dev/null; then break;fi;sleep .25
done
jq -e '.return.supported_commands[]|select(.name=="guest-suspend-disk" and .enabled==true)' qga.json >/dev/null
stage=s4-hibernate
apply vm.lifecycle.hibernate "$input"
jq -e '.results[0].evidence.values.suspend_target=="disk" and .results[0].evidence.values.state=="shut off"' receipt.json >/dev/null
[[ $(virsh domstate "$id") == "shut off" && $(signature) == S1SUSPEND ]]
echo 'PASS real guest-suspend-disk through CLI and QEMU Guest Agent, powered off with S1SUSPEND on the private swap disk'
stage=s4-restore
apply vm.lifecycle.start "$input"
wait_serial '^S4_RESTORE_BEGIN '
newboot=$(awk '/^S4_RESTORE_BEGIN /{print $2;exit}' s4-serial.log | tr -d '\r')
[[ $newboot =~ ^[0-9a-f-]{36}$ && $newboot != "$boot" ]]
for _ in {1..240};do
  if awk -v b="$boot" -v m="$marker" '/^S4_RESTORE_BEGIN /{restore=1} restore && $1=="S4_MEMORY" && $2==b && $3==m {ok=1} END{exit(!ok)}' s4-serial.log; then resumed=1;break;fi
  if grep -q '^S4_ERROR' s4-serial.log;then grep '^S4_ERROR' s4-serial.log | tail -1;exit 1;fi
  sleep .5
done
[[ ${resumed:-} == 1 && $(virsh domstate "$id") == running ]]
virsh qemu-agent-command "$id" '{"execute":"guest-ping"}' | jq -e 'has("return")' >/dev/null
echo 'PASS cold loader restored prior kernel boot ID and a RAM-only marker, real guest agent responded'
apply vm.lifecycle.force_stop "$input";apply vm.delete "$(jq -nc --arg t "$id" '{target:$t,confirm:true}')"
[[ $(virsh list --all --uuid) == "" ]]
