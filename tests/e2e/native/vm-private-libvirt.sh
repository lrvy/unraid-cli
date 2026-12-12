#!/bin/bash
# Run only on the designated installed Unraid 7.4.1 development guest.
set -Eeuo pipefail
umask 077
export LC_ALL=C
: "${VM_LAB_DIR:?private staging directory required}"
[[ ${UNRAID_VM_E2E:-} == 1 && $EUID == 0 ]]
[[ $VM_LAB_DIR =~ ^/var/tmp/unraid-cli-build/vm-sandbox\.[a-zA-Z0-9]{8}$ ]]
[[ -d $VM_LAB_DIR && -O $VM_LAB_DIR && ! -L $VM_LAB_DIR ]]
grep -qx 'version="7.4.1"' /etc/unraid-version
[[ $(lsblk -dnro SERIAL /dev/nvme0n1) == DEVBOOT1 ]]
[[ $(lsblk -dnro SERIAL /dev/sda) == DEVDATA1 ]]
[[ $(findmnt -n -o SOURCE -T "$VM_LAB_DIR") == flash/cli-test-build ]]
grep -qx 'mdState="STOPPED"' /var/local/emhttp/var.ini
grep -qx 'fsState="Stopped"' /var/local/emhttp/var.ini
if [[ $# == 0 ]]; then
  export VM_OUTER_MNT=$(readlink /proc/self/ns/mnt)
  export VM_OUTER_NET=$(readlink /proc/self/ns/net)
  export VM_OUTER_PID=$(readlink /proc/self/ns/pid)
  exec unshare --mount --propagation private --net --pid --fork --kill-child=KILL --mount-proc /bin/bash "$0" --inside
fi
[[ $# == 1 && $1 == --inside && $$ == 1 ]]
[[ $(readlink /proc/self/ns/mnt) != "$VM_OUTER_MNT" && $(readlink /proc/self/ns/net) != "$VM_OUTER_NET" && $(readlink /proc/self/ns/pid) != "$VM_OUTER_PID" ]]
binroot=$VM_LAB_DIR
VM_LAB_DIR=$(mktemp -d "$binroot/attempt.XXXXXXXX")
cd "$VM_LAB_DIR"
echo "isolated fixture $(basename "$VM_LAB_DIR")"
ln -s "$binroot/unraid-agent" unraid-agent
ln -s "$binroot/unraid-cli" unraid-cli
trap 'rm -f operator key.pem; rm -rf -- "$VM_LAB_DIR/state"' EXIT
stage=private-mounts
trap 'printf "FAIL at %s, line %d\n" "$stage" "$LINENO" >&2' ERR
for d in /run /tmp /mnt /boot/config /etc/libvirt /var/cache/libvirt /var/log/libvirt /var/lib/libvirt /sys/fs/cgroup; do
  [[ -d $d && ! -L $d ]]
  [[ $(findmnt -n -o PROPAGATION --target "$d") == private ]]
  mount -t tmpfs -o mode=0755,nosuid,nodev tmpfs "$d"
done
chmod 1777 /tmp
ip link set lo up
[[ $(ip -o link show up | awk -F": " '{print $2}') == lo && -z $(ip route show default) ]]
if [[ ${UNRAID_VM_CONSOLE_GUARD_ONLY:-} == 1 ]]; then
  source "$binroot/installed-webgui.sh"
  _console_parent_namespace
  echo 'PASS private graphical parent scope guard'
  exit 0
fi
mkdir -p /mnt/user/{domains,isos} /run/libvirt /etc/libvirt/qemu/{snapshotdb,autostart}
mkdir -p "$VM_LAB_DIR/data" "$VM_LAB_DIR/media"
mount --bind "$VM_LAB_DIR/data" /mnt/user/domains
mount --bind "$VM_LAB_DIR/media" /mnt/user/isos
printf 'DOMAINDIR="/mnt/user/domains/"\nMEDIADIR="/mnt/user/isos/"\n' >/boot/config/domain.cfg
mkdir -p /boot/config/plugins/dynamix.vm.manager
cat >/etc/libvirt/qemu.conf <<'CONF'
user = "root"
group = "root"
security_driver = "none"
dynamic_ownership = 0
namespaces = []
cgroup_controllers = []
CONF
echo 'uri_default = "qemu:///system"' >/etc/libvirt/libvirt.conf
cat >/etc/libvirt/libvirtd.conf <<'CONF'
listen_tls = 0
listen_tcp = 0
auth_unix_rw = "none"
auth_unix_ro = "none"
CONF
stage=private-libvirtd
virtlogd >virtlogd.log 2>&1 & logger=$!
virtlockd >virtlockd.log 2>&1 & locker=$!
libvirtd --config /etc/libvirt/libvirtd.conf --pid-file /run/libvirt/sandbox.pid >libvirtd.log 2>&1 & daemon=$!
for _ in {1..120}; do
  if [[ -S /run/libvirt/libvirt-sock ]] && virsh uri >connection 2>/dev/null; then break;fi
  kill -0 "$daemon"; sleep .25
done
[[ $(cat connection) == qemu:///system && $(cat /run/libvirt/sandbox.pid) == "$daemon" ]]
[[ $(virsh list --all --uuid) == "" ]]
echo "PASS isolated $(libvirtd --version), $(qemu-system-x86_64 --version | head -1), no pre-existing domains"
stage=private-agent
server=https://127.0.0.1:19452
export SSL_CERT_FILE=$VM_LAB_DIR/cert.pem
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj /CN=vm-dev-test -addext 'subjectAltName=IP:127.0.0.1,IP:127.0.0.2' -keyout key.pem -out cert.pem >/dev/null 2>&1
# Only this private namespace resolves the fixed archive hostname to its fixture origin.
printf '127.0.0.1 localhost fedorapeople.org\n' >/tmp/vm-hosts
mount --bind /tmp/vm-hosts /etc/hosts
export NO_PROXY=127.0.0.1,localhost,fedorapeople.org no_proxy=127.0.0.1,localhost,fedorapeople.org
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj /CN=private-fixture -addext 'subjectAltName=DNS:fedorapeople.org' -keyout /tmp/vm-origin.key -out /tmp/vm-origin.crt >/dev/null 2>&1
cat /tmp/vm-origin.crt >>cert.pem
admin(){ ./unraid-agent --state-dir "$VM_LAB_DIR/state" "$@"; }
admin policy set --only-write-domain vm >/dev/null
actions=vm.list.get,vm.create,vm.update,vm.delete,vm.clone,vm.config.get,vm.usage.get,vm.logs.get,vm.disk.create,vm.disk.resize,vm.disk.detach,vm.disks.get,vm.lifecycle.start,vm.lifecycle.stop,vm.lifecycle.restart,vm.lifecycle.wakeup,vm.lifecycle.hibernate,vm.lifecycle.pause,vm.lifecycle.resume,vm.lifecycle.force_stop,vm.lifecycle.reset,vm.lifecycle.managed_save,vm.lifecycle.managed_restore,vm.snapshot.create,vm.snapshot.list,vm.snapshot.revert,vm.snapshot.delete,vm.external_snapshot.create,vm.external_snapshot.revert,vm.external_snapshot.remove,vm.external_snapshots.get,vm.autostart.update,vm.memory.update,vm.vcpu.update,vm.boot_order.update,vm.template.save,vm.template.import,vm.template.delete,vm.cdrom.change,vm.virtio.info,vm.virtio.select,vm.virtio.remove,vm.console.open,vm.usb.hotplug
admin token issue --out operator --actions "$actions" >/dev/null
start_agent(){
./unraid-agent --state-dir "$VM_LAB_DIR/state" --adapters native --listen 127.0.0.1:19452 --tls-cert cert.pem --tls-key key.pem >agent.log 2>&1 & agent=$!
for _ in {1..120}; do if ss -Hlnpt 'sport = :19452' | grep -Fq "pid=$agent,";then break;fi;kill -0 "$agent";sleep .25;done
ss -Hlnpt 'sport = :19452' | grep -Fq "pid=$agent,"
}
start_agent
cli(){ ./unraid-cli --json --server "$server" --token-file "$VM_LAB_DIR/operator" "$@"; }
readop(){ stage=$1;cli call "$1" --input "$2" >receipt.json; printf 'READ %s\n' "$1" >>actions.log; }
apply(){ stage=$1
  if ! cli call "$1" --input "$2" --apply >receipt.json 2>cli-error; then
    echo "CLI failed for $1" >&2
    cat cli-error >&2
    local uuid response
    uuid=$(jq -r '.target // empty' <<<"$2")
    if [[ $uuid =~ ^[0-9a-f-]{36}$ ]]; then
      local -a native_env=(env -i PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin LC_ALL=C HOME=/root)
      "${native_env[@]}" /usr/bin/virsh dominfo "$uuid" | awk '/^(UUID|State|Persistent|Autostart|Managed save):/{print}' >&2 || :
      "${native_env[@]}" /usr/bin/virsh domstate "$uuid" >&2 || :
      "${native_env[@]}" /usr/bin/virsh dumpxml "$uuid" | xmllint --xpath 'string(/domain/uuid)' - >&2 || :
      printf '\n' >&2
      response=$({ printf 'Authorization: Bearer '; cat "$VM_LAB_DIR/operator"; } |
        curl --silent --show-error --noproxy '*' --cacert "$SSL_CERT_FILE" --header @- \
        --json "$(jq -nc --arg a "$1" --argjson i "$2" '{action:$a,input:$i}')" \
        --output plan-diagnostic.json --write-out '%{http_code}' "$server/api/v2/workflows/${1%.*}/plans") || :
      printf 'Repeated diagnostic preflight HTTP %s ' "$response" >&2
      jq -c '{code,message,action}' plan-diagnostic.json >&2 || :
    fi
    return 1
  fi
  jq -e '.status=="succeeded" and all(.results[];.status=="succeeded")' receipt.json >/dev/null || { jq -c '{status,results:[.results[]|{target,status}]}' receipt.json;return 1; }; jq -c '{action,status,targets,evidence:([.results[]|.evidence.ref]|unique)}' receipt.json >>actions.log; }
if [[ ${UNRAID_VM_FEDORA_E2E:-} == 1 ]];then
  source "$binroot/vm-fedora-media.sh"
  exit 0
fi
if [[ ${UNRAID_VM_EXTERNAL_MEMORY_E2E:-0} == 1 ]];then
  source "$binroot/vm-external-memory.sh"
  exit 0
fi
if [[ -n ${UNRAID_VM_FS_SNAPSHOT_E2E:-} ]];then
  source "$binroot/vm-fs-snapshots.sh"
  exit 0
fi
if [[ ${UNRAID_VM_S4_E2E:-} == 1 ]];then
  source "$binroot/vm-s4-run.sh"
  exit 0
fi
if [[ ${UNRAID_VM_CONSOLE_E2E:-0} != 1 ]]; then source "$binroot/vm-transfer.sh"; fi
id=1a57f2a1-095d-47e3-b4d8-5a4f5c099413
dst=3c7bf83b-1860-41d6-9ffc-3d6385e89da2
input=$(jq -nc --arg t "$id" '{target:$t}')
change(){ local op=$1;shift;apply "$op" "$(jq -nc --arg t "$id" --argjson v "$1" '{target:$t}+$v')"; }
readop vm.list.get '{}';jq -e '.items|length==0' receipt.json >/dev/null
change vm.create '{"name":"cli-tcg-guest","hypervisor":"qemu","memory_mib":64,"vcpus":1,"graphics":"vnc","cdrom":true}'
[[ $(virsh domuuid "cli-tcg-guest") == "$id" && $(virsh domstate "$id") == "shut off" ]]
readop vm.config.get "$input";jq -e '.values.saved_hypervisor=="qemu" and .values.saved_memory_kib=="65536"' receipt.json >/dev/null
echo 'PASS TCG definition, UUID and saved configuration'
if [[ ${UNRAID_VM_CONSOLE_E2E:-0} == 1 ]]; then
  apply vm.create "$(jq -nc --arg t "$dst" '{target:$t,name:"cli-console-sibling",hypervisor:"qemu",memory_mib:64,vcpus:1,graphics:"vnc"}')"
  stage=private-console
  export CONSOLE_TARGET="$id" CONSOLE_SIBLING="$dst" CONSOLE_DOMAIN_NAME=cli-tcg-guest
  export CONSOLE_ASSETS="$binroot" CONSOLE_CLI="$VM_LAB_DIR/unraid-cli" CONSOLE_AGENT="$server"
  source "$CONSOLE_ASSETS/installed-webgui.sh"
  source "$CONSOLE_ASSETS/vm-console-handoff.sh"
  apply vm.lifecycle.start "$input"
  [[ $(virsh domstate "$id") == running && $(virsh domstate "$dst") == "shut off" ]]
  ws_port=$(virsh dumpxml "$id" | xmllint --xpath 'string(/domain/devices/graphics[@type="vnc"]/@websocket)' -)
  with_installed_console_webgui "$ws_port" console_handoff
  [[ $(virsh domstate "$id") == running && $(virsh domstate "$dst") == "shut off" ]]
  apply vm.lifecycle.force_stop "$input"
  [[ $(virsh domstate "$id") == "shut off" ]]
  apply vm.delete "$(jq -nc --arg t "$dst" '{target:$t,confirm:true}')"
  change vm.delete '{"confirm":true}'
  [[ -z $(virsh list --all --uuid) ]]
  echo 'PASS isolated graphical targets removed'
  exit 0
fi
change vm.autostart.update '{"enabled":true}';[[ -L /etc/libvirt/qemu/autostart/cli-tcg-guest.xml ]]
change vm.autostart.update '{"enabled":false}'
change vm.update '{"memory_mib":80,"vcpus":2}'
change vm.boot_order.update '{"order":["cdrom","hd"]}'
readop vm.config.get "$input";jq -e '.values.saved_memory_kib=="81920" and .values.saved_vcpus=="2" and .values.saved_boot_order=="cdrom,hd"' receipt.json >/dev/null
change vm.template.save '{"name":"User-lab-tcg"}'
jq -e 'has("User-lab-tcg")' /boot/config/plugins/dynamix.vm.manager/savedtemplates.json >/dev/null
apply vm.template.import '{"target":"User-lab-import","template":{"os":"linux","memory_mib":48,"vcpus":1}}'
for template in User-lab-tcg User-lab-import;do apply vm.template.delete "$(jq -nc --arg n "$template" '{target:$n,confirm:true}')";done
echo 'PASS native VM Manager template registry in private boot mount'
echo 'PASS offline update, autostart and boot order'
for drive in vda vdb;do change vm.disk.create "{\"drive\":\"$drive\",\"format\":\"raw\",\"size_mib\":8}";done
change vm.disk.resize '{"drive":"vdb","size_mib":12}'
[[ $(stat -c %s /mnt/user/domains/$id/vdb.raw) == 12582912 ]]
readop vm.disks.get "$input";jq -e '.values["vda.format"]=="raw" and .values["vdb.format"]=="raw"' receipt.json >/dev/null
for drive in vda vdb;do printf 'baseline-%s' "$drive" | dd of="/mnt/user/domains/$id/$drive.raw" bs=1 conv=notrunc status=none;done
for name in First Second;do change vm.external_snapshot.create "{\"drives\":[\"vdb\",\"vda\"],\"name\":\"$name\",\"confirm\":true}";done
readop vm.external_snapshots.get "$input";jq -e '.values.count=="2" and .values["First.method"]=="QEMU"' receipt.json >/dev/null
for d in vda vdb;do qemu-img info --output=json --backing-chain "/mnt/user/domains/$id/$d.Secondqcow2" | jq -e 'length==3' >/dev/null;done
change vm.external_snapshot.revert '{"drives":["vda","vdb"],"name":"First","newer":["Second"],"confirm":true}'
for name in Second First;do change vm.external_snapshot.remove "{\"drives\":[\"vda\",\"vdb\"],\"name\":\"$name\",\"confirm\":true,\"delete_images\":true}";done
for d in vda vdb;do [[ ! -e /mnt/user/domains/$id/$d.Secondqcow2 && ! -e /mnt/user/domains/$id/$d.Firstqcow2 && $(head -c12 "/mnt/user/domains/$id/$d.raw") == baseline-$d ]];done
echo 'PASS raw disk creation and growth, two-disk two-layer external snapshot creation, ancestor revert and physical removal'
apply vm.lifecycle.start "$input";[[ $(virsh domstate "$id") == running ]]
readop vm.usage.get "$input";jq -e '.values|length>0' receipt.json >/dev/null
readop vm.logs.get "$input";jq -e '.values.text|type=="string"' receipt.json >/dev/null
change vm.console.open '{"webui_host":"127.0.0.1:38080"}'
jq -e '.results[0].evidence.values.protocol=="vnc" and (.results[0].evidence.values.webui_path|contains("wsproxy"))' receipt.json >/dev/null
echo 'PASS real QEMU logs and VNC WebGUI handoff'
# Only the explicitly provisioned, emulated USB keyboard can pass this guard.
port=1-3
usb=/sys/bus/usb/devices/$port
if [[ -d $usb && $(cat "$usb/serial" 2>/dev/null) == cli-fixture-guest-keyboard ]];then
  [[ $(cat "$usb/idVendor") == 0627 && $(cat "$usb/idProduct") == 0001 ]]
  classes=(/sys/bus/usb/devices/"$port":*/bInterfaceClass)
  for class in "${classes[@]}";do [[ $(cat "$class") == 03 ]];done
  bus=$(cat "$usb/busnum"); device=$(cat "$usb/devnum")
  address="count(/domain/devices/hostdev[@type='usb']/source/address[@bus='$bus'][@device='$device'])"
  [[ $(virsh dumpxml "$id" | xmllint --xpath "$address" -) == 0 ]]
  change vm.usb.hotplug '{"port":"1-3","attach":true}'
  [[ $(virsh dumpxml "$id" | xmllint --xpath "$address" -) == 1 ]]
  virsh qemu-monitor-command "$id" --hmp 'info usb' >qemu-usb-attached
  change vm.usb.hotplug '{"port":"1-3","attach":false}'
  [[ $(virsh dumpxml "$id" | xmllint --xpath "$address" -) == 0 ]]
  virsh qemu-monitor-command "$id" --hmp 'info usb' >qemu-usb-detached
  [[ $(wc -l <qemu-usb-attached) -gt $(wc -l <qemu-usb-detached) && $(cat "$usb/serial") == cli-fixture-guest-keyboard ]]
  echo 'PASS emulated host USB keyboard attach and detach, independent libvirt and QEMU observations'
fi
# The private fixture ISO exercises media selection and attachment without contacting Fedora.
for iso in virtio-win-0.0.0-1.iso virtio-win-0.0.0-2.iso;do
  dd if=/dev/zero of="/mnt/user/isos/$iso" bs=2048 count=32 status=none
  printf '%s' "$iso" | dd of="/mnt/user/isos/$iso" bs=1 seek=64 conv=notrunc status=none
  printf '\001CD001\001'  | dd of="/mnt/user/isos/$iso" bs=1 seek=32768 conv=notrunc status=none
done
first=virtio-win-0.0.0-1.iso;second=virtio-win-0.0.0-2.iso
for iso in "$first" "$second";do
  sum=$(sha256sum "/mnt/user/isos/$iso" | cut -d' ' -f1)
  if [[ $iso == "$first" ]];then first_digest=$sum;fi
  readop vm.virtio.info "$(jq -nc --arg n "$iso" '{target:$n}')";jq -e --arg s "$sum" '.values.sha256==$s' receipt.json >/dev/null
  apply vm.virtio.select "$(jq -nc --arg n "$iso" --arg s "$sum" '{target:$n,sha256:$s}')"
done
change vm.cdrom.change "$(jq -nc --arg iso "$first" '{drive:"sda",iso:$iso}')"
jq -e --arg iso "$first" '.results[0].evidence.values.saved_media==$iso and .results[0].evidence.values.live_media==$iso' receipt.json >/dev/null
change vm.cdrom.change '{"drive":"sda"}'
apply vm.virtio.remove "$(jq -nc --arg n "$first" --arg s "$first_digest" '{target:$n,sha256:$s,confirm:true}')"
[[ ! -e /mnt/user/isos/$first && -f /mnt/user/isos/$second ]]
echo 'PASS verified private driver-media fixture, live and saved CD insert/eject, selected neighbor preserved'
change vm.lifecycle.reset '{"confirm":true}'
jq -e '.results[0].evidence.values.event=="reboot"' receipt.json >/dev/null
echo 'PASS hard reset and guest-scoped libvirt reboot event'
apply vm.lifecycle.pause "$input";[[ $(virsh domstate "$id") == paused ]]
apply vm.lifecycle.resume "$input";[[ $(virsh domstate "$id") == running ]]
readop vm.config.get "$input";jq -e '.values.live_hypervisor=="qemu"' receipt.json >/dev/null
apply vm.lifecycle.managed_save "$input";[[ $(virsh domstate "$id") == "shut off" ]]
virsh managedsave-dumpxml "$id" | grep -Fq "<uuid>$id</uuid>"
apply vm.lifecycle.managed_restore "$input";[[ $(virsh domstate "$id") == running ]]
if virsh managedsave-dumpxml "$id" >/dev/null 2>&1;then exit 1;fi
echo 'PASS managed RAM save and restore, same saved UUID consumed'
change vm.memory.update '{"memory_mib":96}'
change vm.vcpu.update '{"vcpus":3}'
readop vm.config.get "$input";jq -e '.values.saved_vcpus=="3" and .values.live_vcpus=="2" and .values.saved_memory_kib=="98304" and .values.live_memory_kib=="81920"' receipt.json >/dev/null
apply vm.lifecycle.force_stop "$input";apply vm.lifecycle.start "$input"
readop vm.config.get "$input";jq -e '.values.live_vcpus=="3" and .values.live_memory_kib=="98304"' receipt.json >/dev/null
echo 'PASS pending CPU and memory changes became live only after cold start'
apply vm.lifecycle.force_stop "$input";[[ $(virsh domstate "$id") == "shut off" ]]
echo 'PASS TCG execution, usage, pause, resume and force stop'
change vm.clone "{\"new_uuid\":\"$dst\",\"name\":\"cli-private-clone\"}"
[[ $(virsh domstate "$dst") == "shut off" ]]
apply vm.delete "$(jq -nc --arg t "$dst" '{target:$t,confirm:true}')"
change vm.disk.detach '{"drive":"vdb"}'
[[ -f /mnt/user/domains/$id/vdb.raw ]]
change vm.disk.detach '{"drive":"vda"}'
change vm.disk.create '{"drive":"vdc","size_mib":8,"format":"qcow2"}'
change vm.snapshot.create '{"name":"checkpoint"}'
readop vm.snapshot.list "$input";jq -e '.items|index("checkpoint")!=null' receipt.json >/dev/null
change vm.snapshot.revert '{"name":"checkpoint"}'
change vm.snapshot.delete '{"name":"checkpoint"}'
[[ $(virsh snapshot-list "$id" --name) == "" ]]
echo 'PASS internal QCOW2 snapshot create, list, revert and removal'
# Boot the same UUID with the installed kernel and a three-file diagnostic initramfs.
# It has no root disk, network interface, installed OS, server or shell.
stage=private-acpi-fixture
[[ -f "$binroot/pm-init" && ! -L "$binroot/pm-init" ]]
mkdir -p initrd/{proc,dev,sys}
cp "$binroot/pm-init" initrd/init
xz -dc "$(modinfo -n button)" >initrd/button.ko
(cd initrd && find . | cpio -o -H newc 2>/dev/null | gzip -1 >../pm-initrd.gz)
virsh dumpxml --inactive "$id" >pm-input.xml
php -r '
$d=new DOMDocument();$d->load("pm-input.xml");$q=new DOMXPath($d);
function child($parent,$name,$value=null){global $d;$child=$parent->appendChild($d->createElement($name));if($value!==null)$child->appendChild($d->createTextNode($value));return $child;}
foreach($q->query("/domain/devices/serial|/domain/devices/console|/domain/devices/disk|/domain/pm|/domain/os/boot") as $n)$n->parentNode->removeChild($n);
$os=$q->query("/domain/os")->item(0);child($os,"kernel","/boot/bzimage");child($os,"initrd",getcwd()."/pm-initrd.gz");child($os,"cmdline","console=ttyS0,115200 quiet panic=-1 rdinit=/init unraid_cli_pm_fixture=1");
foreach(["memory","currentMemory"] as $n){$a=$q->query("/domain/".$n)->item(0);$a->setAttribute("unit","KiB");$a->nodeValue="262144";}
$f=$q->query("/domain/features")->item(0)??child($d->documentElement,"features");if(!$f->getElementsByTagName("acpi")->length)child($f,"acpi");
$pm=child($d->documentElement,"pm");foreach(["suspend-to-mem","suspend-to-disk"] as $s)child($pm,$s)->setAttribute("enabled","yes");
$serial=child($q->query("/domain/devices")->item(0),"serial");$serial->setAttribute("type","file");$src=child($serial,"source");$src->setAttribute("path",getcwd()."/serial.log");$src->setAttribute("append","on");child($serial,"target")->setAttribute("port","0");
$d->save("pm-domain.xml");'
virsh define pm-domain.xml >/dev/null
wait_line(){ local expr=$1; for _ in {1..180}; do if grep -Eq "$expr" serial.log 2>/dev/null;then return 0;fi;sleep .5; done; return 1; }
apply vm.lifecycle.start "$input"
wait_line '^PMINPUT .* Power Button'
wait_line '^PMINPUT .* keyboard'
boot=$(awk '/^PMBOOT / {print $2; exit}' serial.log)
[[ $boot =~ ^[0-9a-f-]{36}$ ]]
change vm.lifecycle.restart '{}'
wait_line "^PMPOWER $boot"
for _ in {1..180}; do [[ $(grep -c '^PMBOOT ' serial.log) -gt 1 ]] && break; sleep .5;done
newboot=$(awk '/^PMBOOT / {print $2}' serial.log | tail -1)
[[ $newboot =~ ^[0-9a-f-]{36}$ && $newboot != "$boot" ]]
wait_line "^PMINPUT $newboot .*keyboard"
echo 'PASS ACPI restart, real in-guest power button and a different kernel boot ID'
virsh send-key "$id" KEY_S
wait_line "^PMSLEEP $newboot"
for _ in {1..120};do [[ $(virsh domstate "$id") == pmsuspended ]] && break;sleep .25;done
[[ $(virsh domstate "$id") == pmsuspended ]]
apply vm.lifecycle.wakeup "$input"
wait_line "^PMWAKE $newboot <nil>"
echo 'PASS ACPI S3 and wakeup, same kernel boot ID after resuming'
apply vm.lifecycle.stop "$input"
wait_line "^PMPOWER $newboot"
[[ $(virsh domstate "$id") == "shut off" ]]
echo 'PASS ACPI shutdown and observed in-guest power button'
change vm.delete '{"confirm":true}'
[[ $(virsh list --all --uuid) == "" ]]
echo 'PASS offline clone with independent storage, detach and delete'
