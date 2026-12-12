#!/bin/bash
set -Eeuo pipefail
umask 077
export LC_ALL=C PATH=/usr/local/sbin:/usr/sbin:/sbin:/usr/local/bin:/usr/bin:/bin
grep -qw 'unraid_cli_console_acceptance=1' /proc/cmdline
[[ $(cat /sys/class/block/vda/serial) == unraid-console-usr && $(cat /sys/class/block/vda/ro) == 1 ]]
[[ $(findmnt -n -o FSTYPE -T /usr) == squashfs && $(findmnt -n -o SOURCE -T /usr) == /dev/vda ]]
[[ $(ip -o link show up | awk -F': ' '{print $2}') == lo && -z $(ip route show default) ]]
[[ $(cat /etc/unraid-version) == 'version="7.4.1"' ]]
report_error(){
  echo "CONSOLE_FIXTURE_ERROR stage=${stage:-setup} line=$1" >&2
  if [[ ${stage:-} == private-libvirt || ${stage:-} == create-domain ]]; then
    [[ ! -r libvirtd.log ]] || tail -10 libvirtd.log
    [[ ! -r /var/log/libvirt/qemu/cli-console-target.log ]] || tail -7 /var/log/libvirt/qemu/cli-console-target.log
  fi
}
trap 'report_error "$LINENO"' ERR
if [[ -x /fixture/adapter.test ]]; then
  /fixture/adapter.test -test.v -test.run '^TestVM(NativeConsole|ConsoleIPv6Handoff|ConsoleBindsLiveEndpoint)$'
fi
if [[ -r /fixture/browser.cjs ]]; then export CONSOLE_BROWSER_E2E=1; fi
stage=private-libvirt
work=$(mktemp -d /tmp/console-live.XXXXXXXX)
cd "$work"
mkdir -p /run/libvirt /etc/libvirt/qemu /var/{lib,log,cache}/libvirt /boot/config /mnt/user/{domains,isos}
printf 'DOMAINDIR="/mnt/user/domains/"\nMEDIADIR="/mnt/user/isos/"\n' > /boot/config/domain.cfg
cat > /etc/libvirt/qemu.conf <<'CONF'
user = "root"
group = "root"
security_driver = "none"
dynamic_ownership = 0
namespaces = []
cgroup_controllers = []
CONF
cat > /etc/libvirt/libvirtd.conf <<'CONF'
listen_tls = 0
listen_tcp = 0
auth_unix_rw = "none"
auth_unix_ro = "none"
CONF
export LIBVIRT_DEFAULT_URI=qemu:///system
virtlogd >"$work/virtlogd.log" 2>&1 &
virtlockd >"$work/virtlockd.log" 2>&1 &
libvirtd --config /etc/libvirt/libvirtd.conf --pid-file /run/libvirt/private.pid >"$work/libvirtd.log" 2>&1 & daemon=$!
for _ in {1..120}; do
  if [[ -S /run/libvirt/libvirt-sock ]] && virsh uri >connection 2>/dev/null; then break; fi
  kill -0 "$daemon"; sleep .25
done
[[ $(cat connection) == qemu:///system && $(cat /run/libvirt/private.pid) == "$daemon" ]]
[[ -z $(virsh list --all --uuid) ]]
echo "PASS private $(libvirtd --version), $(qemu-system-x86_64 --version | head -1)"
stage=private-agent
export CONSOLE_CLI=/tests/unraid-cli CONSOLE_AGENT=https://127.0.0.1:19466
export SSL_CERT_FILE="$work/agent.crt" no_proxy=127.0.0.1,localhost NO_PROXY=127.0.0.1,localhost
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj /CN=console-fixture \
  -addext 'subjectAltName=IP:127.0.0.1' -keyout agent.key -out "$SSL_CERT_FILE" >/dev/null 2>&1
admin(){ /tests/unraid-agent --state-dir "$work/state" "$@"; }
admin policy set --only-write-domain vm >/dev/null
export CONSOLE_TARGET=1a57f2a1-095d-47e3-b4d8-5a4f5c099413 CONSOLE_SIBLING=3c7bf83b-1860-41d6-9ffc-3d6385e89da2
export CONSOLE_DOMAIN_NAME=cli-console-target
/tests/unraid-agent --state-dir "$work/state" --adapters native --listen 127.0.0.1:19466 \
  --tls-cert "$SSL_CERT_FILE" --tls-key agent.key >"$work/agent.log" 2>&1 & agent=$!
for _ in {1..80}; do
  if ss -Hlnpt 'sport = :19466' | grep -Fq "pid=$agent,"; then break; fi
  kill -0 "$agent"; sleep .1
done
stage=create-domain
for id in "$CONSOLE_TARGET" "$CONSOLE_SIBLING"; do
  name=$CONSOLE_DOMAIN_NAME; [[ $id == "$CONSOLE_TARGET" ]] || name=cli-console-sibling
  graphics="<graphics type='vnc' port='-1' websocket='-1' autoport='yes' listen='127.0.0.1'/>"
  if [[ $id == "$CONSOLE_SIBLING" && -r /fixture/spice-link.cjs ]]; then
    graphics="<graphics type='spice' port='-1' autoport='yes' listen='127.0.0.1'/>"
  fi
  cat > domain.xml <<XML
<domain type='qemu'><name>$name</name><uuid>$id</uuid><memory unit='MiB'>64</memory><vcpu>1</vcpu>
<os><type arch='x86_64' machine='pc'>hvm</type><boot dev='hd'/></os>
<devices><emulator>/usr/bin/qemu-system-x86_64</emulator>
$graphics
<video><model type='vga'/></video></devices></domain>
XML
  echo "Defining test domain $id"
  timeout 130 virsh define domain.xml
  [[ $(virsh domuuid "$name") == "$id" ]]
done
timeout 130 virsh start "$CONSOLE_TARGET"
echo "PASS independently observed target $(virsh domstate "$CONSOLE_TARGET"), sibling $(virsh domstate "$CONSOLE_SIBLING")"
stage=webgui
export CONSOLE_ASSETS=/fixture
source "$CONSOLE_ASSETS/stock-auth.sh"
websocket_port=$(virsh dumpxml "$CONSOLE_TARGET" | xmllint --xpath 'string(/domain/devices/graphics[@type="vnc"]/@websocket)' -)
start_stock_webgui "$websocket_port"
stage=live-console
source "$CONSOLE_ASSETS/vm-console-handoff.sh"
console_handoff
[[ $(virsh domstate "$CONSOLE_SIBLING") == 'shut off' ]]
echo 'PASS authorized target resumed and sibling stayed shut off'
if [[ -r /fixture/spice-link.cjs ]]; then
  stage=spice-console
  source /fixture/spice-console-handoff.sh
  console_spice_handoff
fi
