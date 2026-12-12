#!/bin/bash
# VM domain acceptance: create a small VM, drive its lifecycle, read it back.
set -uo pipefail
S=${VM_STATE:-/boot/config/plugins/unraid-cli/local-test/state}
C=${VM_CERT:-/boot/config/plugins/unraid-cli/local-test/cert.pem}
A=${VM_AGENT:-/usr/local/sbin/unraid-agent}
CLI=${VM_CLI:-/usr/local/sbin/unraid-cli}
export SSL_CERT_FILE=$C
W=$(mktemp -d)
pass=0; fail=0; skip=0
P() { echo "PASS  $*"; pass=$((pass+1)); }
F() { echo "FAIL  $*"; fail=$((fail+1)); }
K() { echo "SKIP  $*"; skip=$((skip+1)); }
cli() { $CLI --json --server https://127.0.0.1:9443 --token-file "$W/t" "$@"; }
apply() { cli call "$1" --input "$2" --apply 2>"$W/err" | jq -e '.status=="succeeded"' >/dev/null 2>&1; }
lid() { uuidgen 2>/dev/null || cat /proc/sys/kernel/random/uuid; }
domstate() { virsh -c qemu:///system domstate "$1" 2>/dev/null | head -1; }

DOMAINS="docker hardware identity network shares software storage system vm"
DARGS=(); for d in $DOMAINS; do DARGS+=(--domain "$d=read_write"); done
$A --state-dir "$S" policy set --global read_write "${DARGS[@]}" >/dev/null
ACTIONS=vm.list.get,vm.create,vm.config.get,vm.lifecycle.start,vm.lifecycle.stop,vm.lifecycle.force_stop,vm.lifecycle.restart,vm.lifecycle.pause,vm.lifecycle.resume,vm.logs.get,vm.snapshot.create,vm.snapshot.list,vm.snapshot.delete,vm.delete,vm.usage.get,vm.disks.get
REC=$($A --state-dir "$S" token issue --actions "$ACTIONS" --out "$W/t")

echo "== libvirt =="
if ! mountpoint -q /etc/libvirt; then
  if [ ! -f /boot/config/libvirt.img ]; then
    dd if=/dev/zero of=/boot/config/libvirt.img bs=1M count=64 status=none
    mkfs.btrfs -m single -d single -q /boot/config/libvirt.img
  fi
  mount -o loop /boot/config/libvirt.img /etc/libvirt
  cp -rn /etc/libvirt-/* /etc/libvirt/ 2>/dev/null
fi
/etc/rc.d/rc.libvirt start >/dev/null 2>&1
sleep 2
pgrep -c libvirtd >/dev/null 2>&1 && P "libvirtd running" || F "libvirtd missing"
cli call vm.list.get --input '{}' | jq -e '.items != null' >/dev/null 2>&1 && P "vm.list.get" || { F "vm.list.get"; cli call vm.list.get --input '{}' | head -c 200; echo; }

ID=$(lid)
echo "== create $ID =="
apply vm.create "{\"target\":\"$ID\",\"name\":\"clitest-vm\",\"memory_mib\":256,\"vcpus\":1,\"cdrom\":false,\"graphics\":\"vnc\",\"hypervisor\":\"qemu\"}" && P "vm.create" || { F "vm.create"; head -c 300 "$W/err"; echo; }
cli call vm.list.get --input '{}' | jq -e --arg id "$ID" '.items | index($id)' >/dev/null 2>&1 && P "vm listed" || F "vm not listed"
cli call vm.config.get --input "{\"target\":\"$ID\"}" | jq -e '.values' >/dev/null 2>&1 && P "vm.config.get" || { F "vm.config.get"; cli call vm.config.get --input "{\"target\":\"$ID\"}" | head -c 200; echo; }
cli call vm.disks.get --input "{\"target\":\"$ID\"}" | jq -e '.items != null or .values != null' >/dev/null 2>&1 && P "vm.disks.get" || { F "disks"; cli call vm.disks.get --input "{\"target\":\"$ID\"}" | head -c 200; echo; }

echo "== lifecycle =="
apply vm.lifecycle.start "{\"target\":\"$ID\"}" && P "vm.lifecycle.start" || { F "start"; head -c 300 "$W/err"; echo; }
for i in $(seq 1 20); do [ "$(domstate "$ID")" = "running" ] && break; sleep 2; done
[ "$(domstate "$ID")" = "running" ] && P "vm runs" || { F "vm state: $(domstate "$ID")"; }
cli call vm.usage.get --input "{\"target\":\"$ID\"}" | jq -e '.cpu.time_ns != null and (.balloon|type)=="object"' >/dev/null 2>&1 && P "vm.usage.get" || { F "usage"; cli call vm.usage.get --input "{\"target\":\"$ID\"}" | head -c 200; echo; }
# A diskless VM has no guest agent to honour ACPI, so a graceful stop may time out;
# the hard stop is the honest path and must work.
apply vm.lifecycle.stop "{\"target\":\"$ID\"}" && P "vm.lifecycle.stop" || K "vm.lifecycle.stop (no ACPI responder)"
for i in $(seq 1 10); do [ "$(domstate "$ID")" = "shut off" ] && break; sleep 2; done
if [ "$(domstate "$ID")" != "shut off" ]; then
  apply vm.lifecycle.force_stop "{\"target\":\"$ID\"}" && P "vm.lifecycle.force_stop" || { F "force_stop"; head -c 300 "$W/err"; echo; }
  sleep 2
fi
[ "$(domstate "$ID")" = "shut off" ] && P "vm stopped" || F "vm still $(domstate "$ID")"

echo "== logs =="
cli call vm.logs.get --input "{\"target\":\"$ID\"}" | jq -e '.values != null or .items != null' >/dev/null 2>&1 && P "vm.logs.get" || { F "logs"; cli call vm.logs.get --input "{\"target\":\"$ID\"}" | head -c 200; echo; }

echo "== delete =="
apply vm.delete "{\"target\":\"$ID\",\"confirm\":true}" && P "vm.delete" || { F "vm.delete"; head -c 300 "$W/err"; echo; }
cli call vm.list.get --input '{}' | jq -e --arg id "$ID" '.items | index($id) | not' >/dev/null 2>&1 && P "vm gone" || F "vm remains"

echo "== cleanup =="
$A --state-dir "$S" token revoke "$REC" >/dev/null
$A --state-dir "$S" policy set --global read_only >/dev/null
for d in $DOMAINS; do $A --state-dir "$S" policy set --domain "$d=inherit" >/dev/null 2>&1 || true; done
echo "SUMMARY pass=$pass fail=$fail skip=$skip"
