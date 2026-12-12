#!/bin/bash
# Run from a private guest directory containing freshly built unraid-agent,
# unraid-cli and guest-queue.php. The only service started listens on loopback.
set -euo pipefail
umask 077
mode=${1-}
[[ $# -le 1 && ( -z $mode || $mode == --with-dispatch || $mode == --queue-only ) ]]
trap 'echo "shares guest assertion failed at line $LINENO" >&2' ERR
[[ "$(lsblk -ndo SERIAL /dev/nvme0n1 | xargs)" == DEVBOOT1 ]]
[[ "$(lsblk -ndo SERIAL /dev/sda | xargs)" == DEVDATA1 ]]
grep -qx 'version="7.4.1"' /etc/unraid-version
vars=/var/local/emhttp/var.ini
saved=/boot/config/share.cfg
value() { awk -F= -v key="$2" '$1==key { gsub(/["\r]/,"",$2); print $2 }' "$1"; }
[[ "$(value "$vars" mdState)" == STOPPED && "$(value "$vars" fsState)" == Stopped ]]
[[ "$(stat -c '%a:%u' .)" == 700:0 && -x ./unraid-agent && -x ./unraid-cli ]]
[[ -z "$(ss -H -ltn '( sport = :19446 )')" ]]
fixture=$(mktemp -d)
pid=
spool=/var/tmp/.unraid-cli-search
had_spool=0
[[ ! -e "$spool" ]] || had_spool=1
owns_worker=
manager=/usr/local/emhttp/plugins/dynamix/nchan/file_manager
status_file=/var/tmp/file.manager.status
status_inode=
owned_jobs=()
global_pending=0
job=
inode=
had_queue=0
queue=/var/tmp/file.manager.jobs
endpoint=https://127.0.0.1:19446
cli() { ./unraid-cli --server "$endpoint" --token-file "$fixture/token" "$@"; }
admin() { ./unraid-agent --state-dir "$fixture/state" "$@"; }
set_global() {
    cli call shares.global.settings.update --apply --input "$(jq -nc --arg v "$1" '{exclusive:$v}')" >"$fixture/global-run"
    jq -e '.status=="succeeded" and (.results|length)==1 and (.results[0].evidence.ref|length)>0' "$fixture/global-run" >/dev/null
    [[ "$(value "$vars" shareUserExclusive)" == "$1" && "$(value "$saved" shareUserExclusive)" == "$1" ]]
}
cleanup() {
    result=$?
    trap - EXIT ERR
    if [[ $global_pending = 1 ]]; then
        set_global "$original" || result=1
    fi
    if [[ -n "$inode" && -f "$queue" && ! -L "$queue" && "$(stat -c '%d:%i' "$queue")" == "$inode" ]]; then
        # Remove only this run's verified search row if the request was interrupted.
        if [[ -s "$queue" && -n "$job" ]]; then
            php -r '
              $f=$argv[1]; $allowed=array_slice($argv,2); $rows=file($f,FILE_IGNORE_NEW_LINES);
              foreach ($rows as $row) {
                if (!in_array(hash("sha256",ltrim($row," ")),$allowed,true)) exit(1);
              }
              if (file_put_contents($f,"")===false) exit(1);
            ' "$queue" "${owned_jobs[@]}" || result=1
        fi
        if [[ ! -s "$queue" && $had_queue = 0 ]]; then rm -- "$queue" || result=1; fi
    fi
    if [[ -n "$owns_worker" && -r "/proc/$owns_worker/cmdline" ]] &&
       tr '\0' '\n' <"/proc/$owns_worker/cmdline" | grep -Fx "$manager" >/dev/null; then
        kill "$owns_worker" && wait "$owns_worker" || true
    fi
    if [[ -n "$status_inode" && -f "$status_file" && "$(stat -c '%d:%i' "$status_file")" == "$status_inode" ]]; then
        rm -- "$status_file" || result=1
    fi
    if [[ -n "$pid" && -e "/proc/$pid/exe" && "$(readlink "/proc/$pid/exe")" == "$PWD/unraid-agent" ]]; then
        kill "$pid" && wait "$pid" || true
    fi
    if [[ $had_spool = 0 && -d "$spool" ]]; then rmdir -- "$spool" || result=1; fi
    rm -rf -- "$fixture"
    exit "$result"
}
trap cleanup EXIT
[[ ! -e /var/tmp/file.manager.active && ! -e /var/tmp/file.manager.pid && ! -L "$queue" ]]
if [[ -e "$queue" ]]; then
    # Dispatch consumes the actual jobs inode. Preserve an existing empty
    # WebGUI queue by allowing only undo-in-place in that case.
    [[ -z $mode && -f "$queue" && ! -s "$queue" ]]
    had_queue=1
fi
if [[ $mode == --queue-only ]]; then [[ -f /boot/config/share.cfg && ! -L /boot/config/share.cfg ]]; fi
original=$(value "$vars" shareUserExclusive)
[[ "$original" == yes || "$original" == no ]]
if [[ -e "$saved" ]]; then
    cp -- "$saved" "$fixture/before-share.cfg"
    original_saved=$(value "$saved" shareUserExclusive)
    [[ -z "$original_saved" || "$original_saved" == "$original" ]]
fi
alternate=yes
if [[ "$original" == yes ]]; then alternate=no; fi

openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj /CN=127.0.0.1 \
    -addext 'subjectAltName=IP:127.0.0.1' -keyout "$fixture/key" -out "$fixture/cert" >/dev/null 2>&1
export SSL_CERT_FILE="$fixture/cert"
admin policy set --only-write-domain shares >/dev/null
admin token issue --label shares-stopped-list --out "$fixture/reader" --actions shares.list.get >/dev/null
actions=shares.jobs.queue.get,shares.jobs.active.get,shares.jobs.undo,shares.jobs.enqueue,shares.jobs.start,shares.jobs.cancel
if [[ $mode != --queue-only ]]; then actions=$actions,shares.global.settings.update; fi
admin token issue --label shares-stopped --out "$fixture/token" --targets host --actions "$actions" >/dev/null
./unraid-agent --state-dir "$fixture/state" --listen 127.0.0.1:19446 --tls-cert "$fixture/cert" --tls-key "$fixture/key" >"$fixture/agent.log" 2>&1 &
pid=$!
for _ in {1..80}; do
    if cli info >"$fixture/info" 2>/dev/null; then break; fi
    sleep .1
done
boot=$(cat /proc/sys/kernel/random/boot_id)
expected="boot:$(printf %s "$boot" | sha256sum | cut -d' ' -f1)"
jq -e --arg v "$expected" '.capabilities.keys.local.version==$v' "$fixture/info" >/dev/null
php -d short_open_tag=1 -l ./guest-queue.php >/dev/null
echo 'PASS 7.4.1 guest serials DEVBOOT1 and DEVDATA1, stopped array, isolated TLS agent on loopback 19446'

./unraid-cli --server "$endpoint" --token-file "$fixture/reader" call shares.list.get >"$fixture/listed"
php -r '
  $current = parse_ini_file("/var/local/emhttp/shares.ini", true) ?: [];
  $names = array_keys($current);
  foreach (glob("/boot/config/shares/*.cfg") ?: [] as $f) { $names[] = basename($f, ".cfg"); }
  $names = array_values(array_unique($names)); sort($names);
  $listed = json_decode(file_get_contents($argv[1]), true);
  if (!is_array($listed) || ($listed["items"] ?? null) !== $names) exit(1);
' "$fixture/listed"
echo 'PASS shares.list.get matched emhttp and persisted share names'
if [[ $mode != --queue-only ]]; then
    global_pending=1
    set_global "$alternate"
    set_global "$original"
    global_pending=0
    if [[ -f "$fixture/before-share.cfg" ]]; then
        php -r '
          $a = parse_ini_file($argv[1], false, INI_SCANNER_RAW);
          $b = parse_ini_file($argv[2], false, INI_SCANNER_RAW);
          if (!is_array($a) || !is_array($b)) exit(1);
          ksort($a); ksort($b); if ($a !== $b) exit(1);
        ' "$fixture/before-share.cfg" "$saved"
    fi
    echo 'PASS shares.global.settings.update changed and restored shareUserExclusive in both var.ini and share.cfg'
fi

cli call shares.jobs.active.get | jq -e '.values.active=="no"' >/dev/null
cli call shares.jobs.queue.get | jq -e '.items==[]' >/dev/null
job=$(php -d short_open_tag=1 ./guest-queue.php "$boot")
[[ "$job" =~ ^[a-f0-9]{64}$ ]]
owned_jobs+=("$job")
inode=$(stat -c '%d:%i' "$queue")
cli call shares.jobs.queue.get >"$fixture/queue"
gen=$(jq -er --arg j "$job" 'select(.items==[{id:$j,operation:"search"}]) | .generation' "$fixture/queue")
input=$(jq -nc --arg j "$job" --arg g "$gen" '{generation:$g,job:$j,confirm:true}')
cli plan shares.jobs.undo --input "$input" >"$fixture/plan"
jq -e --arg v "$expected" '.backend=="local" and .native_version==$v' "$fixture/plan" >/dev/null
cli call shares.jobs.undo --apply --plan "$(jq -r .id "$fixture/plan")" --input "$input" >"$fixture/undo"
jq -e --arg j "$job" '.status=="succeeded" and .results[0].evidence.ref==$j and .results[0].evidence.values.state=="removed"' "$fixture/undo" >/dev/null
[[ ! -s "$queue" ]]
cli call shares.jobs.queue.get | jq -e '.items==[]' >/dev/null
req=$(jq -er .request_id "$fixture/undo")
cli run lookup "$req" | jq -Se . >"$fixture/replay"
jq -Se . "$fixture/undo" | cmp - "$fixture/replay"
cli call shares.jobs.undo --apply --request-id "$req" --input "$input" | jq -Se . | cmp - "$fixture/replay"
echo 'PASS shares.jobs.active.get idle; shares.jobs.queue.get read original WebGUI submission; shares.jobs.undo removed sole job and replayed original receipt'

if [[ -n $mode ]]; then
    source ./guest-dispatch.sh
    source ./guest-multi-search.sh
fi
if [[ $mode == --with-dispatch ]]; then source ./guest-cancel.sh; fi
