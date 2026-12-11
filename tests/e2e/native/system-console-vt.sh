#!/bin/bash
# Run only on the dedicated installed guest while holding its physical VT window.
# Point UNRAID_CONSOLE_STAGE at a private dataset directory containing the current
# Linux unraid-cli, unraid-agent, and the probe built from testdata/console-keys-linux.go.
set -eEuo pipefail
trap 'echo "console acceptance failed at line $LINENO" >&2' ERR
umask 077
export LC_ALL=C
test "${UNRAID_CONSOLE_E2E:-}" = 1
s=${UNRAID_CONSOLE_STAGE:?}
[[ $s =~ ^/var/tmp/unraid-cli-build/console-vt\.[a-zA-Z0-9]{8}$ ]]
test "$(findmnt -nro SOURCE -T "$s")" = flash/cli-test-build
test -x "$s/probe" && test -x "$s/unraid-agent" && test -x "$s/unraid-cli"
cfg=/boot/config/plugins/dynamix/dynamix.cfg
timer=/sys/module/kernel/parameters/consoleblank
guard() {
  grep -qx 'version="7.4.1"' /etc/unraid-version
  test "$(lsblk -dnro SERIAL /dev/nvme0n1)" = DEVBOOT1
  test "$(lsblk -dnro SERIAL /dev/sda)" = DEVDATA1
  grep -qx 'mdState="STOPPED"' /var/local/emhttp/var.ini
  grep -qx 'fsState="Stopped"' /var/local/emhttp/var.ini
  test "$(cat /sys/class/tty/console/active)" = tty0
  test "$(cat /sys/class/tty/tty0/active)" = tty1
  test "$(cat "$timer")" = 900
}
guard
config_digest() {
  if [[ -f $cfg ]]; then stat -c '%a:%u:%g' "$cfg"; sha256sum "$cfg"; else echo absent; fi
}
if [[ ${1:-} != inside ]]; then
  for cmd in loadkeys setterm chvt openvt; do ! pgrep -x "$cmd" >/dev/null || exit 1; done
  test -z "$(fuser /dev/tty0 /dev/console 2>/dev/null || :)"
  for pid in $(fuser /dev/tty1 2>/dev/null || :); do test "$(cat "/proc/$pid/comm")" = agetty; done
  work=$(mktemp -d "$s/run.XXXXXXXX")
  export work original_mount=$(readlink /proc/self/ns/mnt) original_net=$(readlink /proc/self/ns/net)
  config_digest > "$work/original-cfg"
  # The boot script defaults to powerdown/60 when no explicit blank time is set.
  export initial_blank=$(php -r '$a=is_file($argv[1])?parse_ini_file($argv[1],true,INI_SCANNER_RAW):[]; echo $a["console"]["screen_blank"]??"default";' -- "$cfg")
  [[ $initial_blank == default || $initial_blank == 15 ]]
  "$s/probe" > "$work/original-vt"
  cat "$work/original-vt"
  test "$(jq -r '.foreground' "$work/original-vt")" = 1
  echo "PASS 7.4.1 DEVBOOT1 DEVDATA1 stopped, tty0 foreground tty1, consoleblank=900, no competing console writer"
  set +e
  unshare --mount --net --pid --fork --kill-child=KILL --mount-proc --propagation private /bin/bash "$0" inside
  rc=$?
  set -e
  test "$("$s/probe")" = "$(cat "$work/original-vt")"
  test "$(cat "$timer")" = 900
  config_digest | cmp -s - "$work/original-cfg"
  echo "PASS outer foreground VT, kernel binding tables, blank timer and original configuration restored"
  rm -rf -- "$work"
  exit "$rc"
fi
test "$$" = 1
test "$(readlink /proc/self/ns/mnt)" != "$original_mount"
test "$(readlink /proc/self/ns/net)" != "$original_net"
cd "$work"
ip link set lo up
for dir in /boot/config /root /run; do mount -t tmpfs -o mode=0700 tmpfs "$dir"; done
mkdir -p /boot/config/plugins/dynamix maps
printf '[console]\nscreen_blank="%s"\n[unrelated]\nkeep="yes"\n' "$initial_blank" > "$cfg"
stock=/usr/share/kbd/keymaps/i386/qwerty
mount --bind "$work/maps" "$stock"
original=$(jq -er '.selected' original-vt)
# Plain F12 is not used by the fixture. Its adjacent and modified bindings are independently hashed.
test "$original" = 267
printf 'plain keycode 88 = 0x%04x\n' "$original" > maps/cli-vt-original.map
printf 'plain keycode 88 = plus\n' > maps/cli-vt-change.map
for layout in cli-vt-original cli-vt-change; do
  loadkeys -q -C /dev/tty0 --tkeymap=8 "$layout" > "$layout.bindings"
  test "$(grep -c keycode "$layout.bindings")" = 1
  grep -Eq '^plain[[:space:]]+keycode[[:space:]]+88[[:space:]]+=' "$layout.bindings"
done
pid=''
cleanup() {
  local rc=$?
  trap - ERR EXIT
  set +e
  if [[ -n $pid ]]; then kill "$pid" 2>/dev/null; wait "$pid" 2>/dev/null; fi
  if [[ $("$s/probe") != "$(cat original-vt)" ]]; then
    loadkeys -q -C /dev/tty0 cli-vt-original || rc=1
  fi
  if [[ $(cat "$timer") != 900 ]]; then
    if [[ $initial_blank == default ]]; then
      setterm --term linux --blank 15 --powersave powerdown --powerdown 60 < /dev/tty0 > /dev/tty0 || rc=1
    else
      setterm --term linux --blank 15 --powersave off < /dev/tty0 > /dev/tty0 || rc=1
    fi
  fi
  test "$("$s/probe")" = "$(cat original-vt)" || rc=1
  test "$(cat "$timer")" = 900 || rc=1
  exit "$rc"
}
trap cleanup EXIT
"$s/unraid-agent" --state-dir "$work/state" policy set --only-write-domain system >/dev/null
action=system.console.settings.update
"$s/unraid-agent" --state-dir "$work/state" token issue --out "$work/token" --actions "$action" --targets host >/dev/null
openssl req -x509 -nodes -newkey rsa:2048 -days 1 -keyout key.pem -out ca.pem -subj /CN=localhost -addext subjectAltName=IP:127.0.0.1 >/dev/null 2>&1
"$s/unraid-agent" --adapters native --state-dir "$work/state" --tls-cert "$work/ca.pem" --tls-key "$work/key.pem" --listen 127.0.0.1:19453 > agent.log 2>&1 &
pid=$!
for _ in {1..60}; do ss -Hlnpt sport = :19453 | grep -qF "pid=$pid," && break; sleep .1; done
ss -Hlnpt sport = :19453 | grep -qF "pid=$pid,"
export SSL_CERT_FILE="$work/ca.pem"
cli=("$s/unraid-cli" --json --server https://127.0.0.1:19453 --token-file "$work/token")
apply() {
  local expected=$1 json=$2 status id
  "${cli[@]}" call "$action" --input "$json" --apply > receipt 2>request || :
  status=$(jq -er '.status' receipt)
  id=$(jq -er '.request_id' receipt)
  jq -e --arg action "$action" '.action==$action and .targets==["host"] and (.results|length)==1' receipt >/dev/null
  "${cli[@]}" run lookup "$id" > reread
  jq -es '.[0]==.[1]' receipt reread >/dev/null
  if [[ $expected == succeeded ]]; then
    test "$status" = succeeded
    jq -e '.results[0].evidence.ref|length>0' receipt >/dev/null
  else
    [[ $status == unknown || $status == failed ]]
  fi
  echo "receipt $(jq -r '.id' receipt) $status"
}
# A command that exits zero without changing the VT must never yield a successful receipt.
setterm_bin=$(readlink -f /usr/bin/setterm)
mount --bind /bin/true "$setterm_bin"
apply rejected '{"screen_blank":"30"}'
umount "$setterm_bin"
test "$(cat "$timer")" = 900
echo 'PASS inert setterm produced no success, independently observed consoleblank=900'
loadkeys_bin=$(readlink -f /usr/bin/loadkeys)
touch loadkeys-real
mount --bind "$loadkeys_bin" "$work/loadkeys-real"
cat > no-key-change <<WRAPPER
#!/bin/sh
for a do
  case "\$a" in --mktable|--tkeymap=8) exec "$work/loadkeys-real" "\$@";; esac
done
exit 0
WRAPPER
chmod 700 no-key-change
mount --bind "$work/no-key-change" "$loadkeys_bin"
apply rejected '{"keyboard_layout":"cli-vt-change"}'
umount "$loadkeys_bin"
test "$("$s/probe")" = "$(cat original-vt)"
echo 'PASS inert keymap application produced no success, all keyboard bindings preserved'
apply succeeded '{"keyboard_layout":"cli-vt-change","screen_blank":"30"}'
"$s/probe" > changed-vt
jq -es '.[0].foreground==1 and .[1].foreground==1 and .[0].mode==.[1].mode and .[0].entries==.[1].entries and .[1].selected==43 and .[0].all!=.[1].all and .[0].neighbors==.[1].neighbors' original-vt changed-vt >/dev/null
test "$(cat "$timer")" = 1800
cat changed-vt
php -r '$a=parse_ini_file($argv[1],true,INI_SCANNER_RAW);exit($a["console"]["keyboard_layout"]==="cli-vt-change" && $a["console"]["screen_blank"]==="30" && $a["unrelated"]["keep"]==="yes"?0:1);' -- "$cfg"
echo 'PASS isolated Dynamix cfg, one changed native key binding, all neighbors preserved, consoleblank=1800'
apply succeeded "$(jq -nc --arg blank "$initial_blank" '{keyboard_layout:"cli-vt-original",screen_blank:$blank}')"
test "$("$s/probe")" = "$(cat original-vt)"
test "$(cat "$timer")" = 900
echo 'PASS native CLI restored original binding, complete keyboard digest and 900-second timer'
