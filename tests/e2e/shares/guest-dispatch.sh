# Sourced by guest-stopped.sh after its boot, token and idle-queue checks.
one=$(php -d short_open_tag=1 ./guest-queue.php "$boot")
owned_jobs+=("$one")
two=$(php -d short_open_tag=1 ./guest-queue.php "$boot" "$one")
owned_jobs+=("$two")
three=$(php -d short_open_tag=1 ./guest-queue.php "$boot" "$one" "$two")
owned_jobs+=("$three")
undo_job() {
    local id=$1 generation form
    generation=$(cli call shares.jobs.queue.get | jq -er .generation)
    form=$(jq -nc --arg j "$id" --arg g "$generation" '{generation:$g,job:$j,confirm:true}')
    cli call shares.jobs.undo --apply --input "$form" | jq -e --arg j "$id" '.status=="succeeded" and .results[0].evidence.ref==$j' >/dev/null
}
undo_job "$two"
cli call shares.jobs.queue.get | jq -e --arg a "$one" --arg c "$three" '[.items[].id]==[$a,$c]' >/dev/null
php -d short_open_tag=1 -r '
  $_SERVER["DOCUMENT_ROOT"]="/usr/local/emhttp"; $_POST=["mode"=>"jobs"];
  include "/usr/local/emhttp/plugins/dynamix/include/Control.php";
' >"$fixture/physical-jobs"
jq -e '[.[].id]==[1,2] and ([.[].source]|all(.=="/boot/config"))' "$fixture/physical-jobs" >/dev/null
undo_job "$three"
undo_job "$one"
echo 'PASS shares.jobs.undo removed the middle PHP job and retained both survivor IDs and native WebGUI row numbers'

[[ ! -e "$status_file" && ! -L "$status_file" && ! -e /var/tmp/file.manager.error ]]
( set -C; : > "$status_file" )
status_inode=$(stat -c '%d:%i' "$status_file")
exec 8< "$status_file"
worker_count=$(php -r '
  $count=0; foreach (glob("/proc/[0-9]*/cmdline") as $f) {
    if ((int)basename(dirname($f))===getmypid()) continue;
    $args=explode("\0",(string)@file_get_contents($f));
    if (in_array($argv[1],$args,true) && @realpath(dirname($f)."/exe")===realpath(PHP_BINARY)) $count++;
  } echo $count;
' "$manager")
if [[ "$worker_count" == 0 ]]; then
    "$manager" >"$fixture/nchan.log" 2>&1 &
    owns_worker=$!
elif [[ "$worker_count" != 1 ]]; then
    echo "unexpected number of native file-manager processes" >&2
    exit 1
fi
gen=$(cli call shares.jobs.queue.get | jq -er .generation)
base=$(jq -nc --arg g "$gen" '{generation:$g,source:"flash_config",operation:"search",pattern:"share.cfg"}')
cli call shares.jobs.enqueue --apply --input "$base" >"$fixture/enqueue"
job=$(jq -er 'select(.status=="succeeded")|.results[0].evidence.ref' "$fixture/enqueue")
owned_jobs+=("$job")
inode=$(stat -c '%d:%i' "$queue")
gen=$(cli call shares.jobs.queue.get | jq -er --arg j "$job" 'select([.items[].id]==[$j])|.generation')
anchor=$(php -r 'echo json_decode(trim(file_get_contents($argv[1])),true)["source"];' "$queue")
[[ "$anchor" =~ ^/var/tmp/\.unraid-cli-search/[a-f0-9-]{36}/root$ ]]
[[ "$(stat -c '%d:%i' /boot/config)" == "$(stat -c '%d:%i' "$anchor")" ]]
options=$(findmnt -n -M "$anchor" -o VFS-OPTIONS)
[[ ",$options," == *,ro,* && ",$options," == *,nosymfollow,* ]]
form=$(jq -nc --arg g "$gen" --arg j "$job" '{generation:$g,job:$j,source:"flash_config",operation:"search",pattern:"share.cfg"}')
cli call shares.jobs.start --apply --input "$form" >"$fixture/start"
jq -e --arg j "$job" '.status=="succeeded" and .results[0].evidence.ref==$j and .results[0].evidence.values.state=="published"' "$fixture/start" >/dev/null
for _ in {1..200}; do
    [[ ! -e /var/tmp/file.manager.active && ! -e /var/tmp/file.manager.pid ]] && grep -Fx "$anchor/share.cfg" "/proc/$$/fd/8" >/dev/null && break
    sleep .05
done
[[ ! -e /var/tmp/file.manager.active && ! -e /var/tmp/file.manager.pid ]]
grep -Fx "$anchor/share.cfg" "/proc/$$/fd/8" >/dev/null
cli call shares.jobs.queue.get | jq -e '.items==[]' >/dev/null
for _ in {1..200}; do [[ ! -e "$anchor" ]] && break; sleep .1; done
[[ ! -e "$anchor" ]]
exec 8<&-
echo 'PASS shares.jobs.enqueue and shares.jobs.start published one authorized search; original file manager found share.cfg through the pinned read-only mount, released the queue and cleaned the mount'

# Control.php submits its own row with a direct flash path and PHP escaping.
# The Agent can import only the exact search and passes a fresh read-only
# source mount to nchan, preserving the digest of the original queued row.
[[ ! -e "$status_file" && ! -L "$status_file" && ! -e /var/tmp/file.manager.error ]]
( set -C; : > "$status_file" )
status_inode=$(stat -c '%d:%i' "$status_file")
exec 8< "$status_file"
job=$(php -d short_open_tag=1 ./guest-queue.php "$boot" --known-search)
owned_jobs+=("$job")
inode=$(stat -c '%d:%i' "$queue")
gen=$(cli call shares.jobs.queue.get | jq -er --arg j "$job" 'select([.items[].id]==[$j])|.generation')
form=$(jq -nc --arg g "$gen" --arg j "$job" '{generation:$g,job:$j,source:"flash_config",operation:"search",pattern:"share.cfg"}')
cli call shares.jobs.start --apply --input "$form" >"$fixture/stock-start"
jq -e --arg j "$job" '.status=="succeeded" and .results[0].evidence.ref==$j and .results[0].evidence.values.state=="published"' "$fixture/stock-start" >/dev/null
for _ in {1..200}; do
    if [[ ! -e /var/tmp/file.manager.active && ! -e /var/tmp/file.manager.pid ]] &&
       grep -Ex '/var/tmp/\.unraid-cli-search/[a-f0-9-]{36}/root/share\.cfg' "/proc/$$/fd/8" >"$fixture/found"; then break; fi
    sleep .05
done
[[ $(wc -l <"$fixture/found") == 1 ]]
IFS= read -r found <"$fixture/found"
anchor=${found%/share.cfg}
[[ "$anchor" =~ ^/var/tmp/\.unraid-cli-search/[a-f0-9-]{36}/root$ ]]
[[ $(stat -c '%d:%i' "$anchor") == "$(stat -c '%d:%i' /boot/config)" ]]
options=$(findmnt -n -M "$anchor" -o VFS-OPTIONS)
[[ ",$options," == *,ro,* && ",$options," == *,nosymfollow,* ]]
cli call shares.jobs.queue.get | jq -e '.items==[]' >/dev/null
for _ in {1..200}; do [[ ! -e "$anchor" ]] && break; sleep .1; done
[[ ! -e "$anchor" ]]
exec 8<&-
echo 'PASS shares.jobs.start accepted an exact stock Control.php search, replaced the raw source with a verified read-only mount, preserved the source job ID and cleaned the mount after the native search'
