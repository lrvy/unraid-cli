#!/bin/bash
# Change one existing, non-service VM Manager field through the real emcmd.
set -euo pipefail
umask 077
export LC_ALL=C
: "${TEST_AGENT:?installed test Agent binary required}" "${TEST_CLI:?matching test CLI required}"
[[ ${UNRAID_VM_SETTINGS_E2E:-} == 1 && $EUID == 0 ]]
grep -qx 'version="7.4.1"' /etc/unraid-version
[[ $(lsblk -dnro SERIAL /dev/nvme0n1) == DEVBOOT1 && $(lsblk -dnro SERIAL /dev/sda) == DEVDATA1 ]]
cfg=/boot/config/domain.cfg
check_stopped() {
  grep -qx 'mdState="STOPPED"' /var/local/emhttp/var.ini
  grep -qx 'fsState="Stopped"' /var/local/emhttp/var.ini
  [[ $(mdcmd status | awk -F= '$1=="mdState"{print $2}') == STOPPED ]]
  if pgrep -x libvirtd >/dev/null;then return 1;fi
  [[ -S /var/run/emhttpd.socket && -f $cfg && ! -L $cfg ]]
}
check_stopped
private=$(mktemp -d /var/tmp/unraid-cli-build/vm-settings.XXXXXXXX)
[[ $(findmnt -n -o SOURCE -T "$private") == flash/cli-test-build ]]
cd "$private"
cp -p "$cfg" original.cfg
original_meta=$(stat -c %u:%g:%a "$cfg")
restore_absent(){
  [[ $absent == 1 ]] && cmp -s "$cfg" effective-default.cfg || return 1
  local temp
  temp=$(mktemp /boot/config/.vm-settings-e2e.XXXXXXXX) || return 1
  if ! { cp -p original.cfg "$temp" && cmp -s "$cfg" effective-default.cfg && mv -fT "$temp" "$cfg"; };then
    rm -f -- "$temp";return 1
  fi
  /usr/local/sbin/emcmd cmdStatus=Apply >cleanup-emcmd.log 2>&1 && cmp -s original.cfg "$cfg"
}
cleanup(){
  local code=$?
  if [[ -f candidate.cfg ]] && cmp -s "$cfg" candidate.cfg;then
    if ! call_field "$original" >restore.json;then code=1;fi
  fi
  if [[ ${absent:-0} == 1 && -f effective-default.cfg ]] && cmp -s "$cfg" effective-default.cfg;then
    if ! restore_absent;then code=1;fi
  fi
  [[ -z ${agent:-} ]] || { kill "$agent" 2>/dev/null || true;wait "$agent" 2>/dev/null || true; }
  rm -rf -- "$private/state"
  rm -f -- operator key.pem
  if cmp -s original.cfg "$cfg";then
    if [[ $(stat -c %u:%g:%a "$cfg") != "$original_meta" ]];then
      chown --reference=original.cfg "$cfg" && chmod --reference=original.cfg "$cfg" || code=1
      echo 'VM settings write changed native file metadata' >&2
      code=1
    fi
    if [[ $(stat -c %u:%g:%a "$cfg") == "$original_meta" ]];then cd / && rm -rf -- "$private";fi
  else
    echo 'Native settings differ from the expected fixture generations; private restoration checkpoint retained' >&2
    code=1
  fi
  exit "$code"
}
trap cleanup EXIT
native=
absent=0
for field in USAGETIMER TIMEOUT;do
  if [[ $(grep -Ec "^${field}=" "$cfg") == 1 ]] && grep -Eq "^${field}=\"[1-9][0-9]{0,3}\"$" "$cfg";then
    original=$(sed -nE "s/^${field}=\"([0-9]+)\"$/\\1/p" "$cfg")
    if (( original >= 1 && original <= 3600 ));then native=$field;break;fi
  fi
done
if [[ -z $native ]];then
  # A missing USAGETIMER has an effective value of 3 in this installed WebGUI.
  # An explicitly empty field is a distinct configuration and is left intact.
  if grep -Eq '^[[:space:]]*USAGETIMER[[:space:]]*=' original.cfg;then exit 1;fi
  grep -Fq "'USAGETIMER'] ?? 3" /usr/local/emhttp/plugins/dynamix.vm.manager/VMSettings.page
  native=USAGETIMER;original=3;absent=1
fi
field=usage_timer;[[ $native != TIMEOUT ]] || field=shutdown_timeout
changed=$(( original == 3600 ? 3599 : original + 1 ))
if [[ $absent == 1 ]];then
  cp -p original.cfg expected
  cp -p original.cfg effective-default.cfg
  [[ $(tail -c1 original.cfg | od -An -tu1 | tr -d ' ') == 10 ]] || { echo >>expected;echo >>effective-default.cfg; }
  printf '%s="%s"\n' "$native" "$changed" >>expected
  printf '%s="%s"\n' "$native" "$original" >>effective-default.cfg
else
  awk -v key="$native" -v n="$changed" '$0~("^"key"="){print key"=\""n"\"";next}{print}' original.cfg >expected
  [[ $(tail -c1 original.cfg | od -An -tu1 | tr -d ' ') == 10 ]]
fi
admin(){ "$TEST_AGENT" --state-dir "$private/state" "$@"; }
admin policy set --only-write-domain vm >/dev/null
admin token issue --out operator --actions vm.settings.update --targets host >/dev/null
export SSL_CERT_FILE=$private/cert.pem
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj /CN=vm-settings -addext 'subjectAltName=IP:127.0.0.1' -keyout key.pem -out cert.pem >/dev/null 2>&1
port=19452
[[ -z $(ss -Hlnpt "sport = :$port") ]]
"$TEST_AGENT" --state-dir "$private/state" --adapters native --listen "127.0.0.1:$port" --tls-cert cert.pem --tls-key key.pem >agent.log 2>&1 & agent=$!
for _ in {1..90};do ss -Hlnpt "sport = :$port" | grep -Fq "pid=$agent," && break;kill -0 "$agent";sleep .1;done
ss -Hlnpt "sport = :$port" | grep -Fq "pid=$agent,"
call_field(){
  "$TEST_CLI" --json --server "https://127.0.0.1:$port" --token-file operator call vm.settings.update --input "$(jq -cn --arg k "$field" --argjson n "$1" '{target:"host"}+{($k):$n}')" --apply
}
mv expected candidate.cfg
cmp -s original.cfg "$cfg"
call_field "$changed" >changed.json
jq -e --arg k "$native" --arg n "$changed" '.status=="succeeded" and .results[0].evidence.values[$k]==$n and .results[0].evidence.values.observed_service=="stopped"' changed.json >/dev/null
cmp -s candidate.cfg "$cfg";[[ $(stat -c %u:%g:%a "$cfg") == "$original_meta" ]];check_stopped
call_field "$original" >restored.json
jq -e --arg k "$native" --arg n "$original" '.status=="succeeded" and .results[0].evidence.values[$k]==$n and .results[0].evidence.values.observed_service=="stopped"' restored.json >/dev/null
if [[ $absent == 1 ]];then
  [[ $(stat -c %u:%g:%a "$cfg") == "$original_meta" ]] && cmp -s effective-default.cfg "$cfg"
  restore_absent
  echo 'PASS native cleanup reinstated the originally absent key after the two CLI writes'
fi
cmp -s original.cfg "$cfg";check_stopped
[[ $(stat -c %u:%g:%a "$cfg") == "$original_meta" ]]
jq -c '{action,status,results:[.results[]|{target,status,ref:.evidence.ref}]}' changed.json restored.json
printf 'PASS official VM settings Apply on the stopped array, field %s (%s -> %s -> %s), config SHA-256 %s, system libvirtd stayed stopped\n' "$native" "$original" "$changed" "$original" "$(sha256sum "$cfg" | cut -d' ' -f1)"
