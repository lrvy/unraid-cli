#!/bin/bash
# Stages on the installed disposable guest:
# prepare, enable, [coordinator reboot], after-reboot, clear,
# [coordinator shutdown + cold boot], after-coldboot, cleanup.
# Invoke each as: UNRAID_ISOLATION_E2E=1 bash hardware-isolation.sh STAGE UUID
# For prepare set TEST_AGENT and TEST_CLI to the matching Linux candidates.
# If verification fails, recover-config can restore only this run's known GRUB
# edit before a separately coordinated boot. It does not mark the test passed.
set -eEuo pipefail
umask 077
phase=${1:?stage required}
nonce=${2:?same session UUID required across boots}
uuid='^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'
[[ $nonce =~ $uuid && $EUID == 0 && ${UNRAID_ISOLATION_E2E:-} == 1 ]]
trap 'echo "hardware-isolation failed during $phase at line $LINENO" >&2' ERR
[[ $(cat /etc/unraid-version) == 'version="7.4.1"' && $(uname -r) == 6.18.64-Unraid ]]
[[ $(lsblk -dnro SERIAL /dev/nvme0n1) == DEVBOOT1 && $(lsblk -dnro SERIAL /dev/sda) == DEVDATA1 ]]
[[ $(findmnt -no SOURCE -T /boot | sort -u) == flash/boot ]]
[[ $(zpool status -LP flash | awk '$1~/^\/dev\// {print $1}') == /dev/nvme0n1p3 ]]
[[ $(cat /sys/devices/system/cpu/online) == 0-1 && -f /sys/devices/system/cpu/isolated ]]
grep -qx 'mdState="STOPPED"' /var/local/emhttp/var.ini
grep -qx 'safeMode="no"' /var/local/emhttp/var.ini
cfg=/boot/grub/grub.cfg
[[ -f $cfg && ! -L $cfg && ! -e /boot/syslinux/syslinux.cfg ]]
root=/boot/.unraid-cli-isolation-$nonce
boot_id=$(cat /proc/sys/kernel/random/boot_id)
[[ $boot_id =~ $uuid ]]
action=hardware.cpu.isolation.update
attributes() { stat -c '%a %u:%g' "$cfg"; }
config_manifest() {
    # Hash file bytes and metadata. Keep paths and hashes in private evidence.
    php -n -r '
      $base="/boot/config"; $data=[];
      $it=new RecursiveIteratorIterator(new RecursiveDirectoryIterator($base, FilesystemIterator::SKIP_DOTS), RecursiveIteratorIterator::SELF_FIRST);
      foreach ($it as $f) {
        $path=$f->getPathname(); $s=lstat($path); if (!$s) exit(1);
        if (is_link($path)) $value=["link",hash("sha256",readlink($path))];
        elseif (is_file($path)) { $h=hash_file("sha256",$path); if ($h===false) exit(1); $value=["file",$h]; }
        elseif (is_dir($path)) $value=["dir"]; else exit(1);
        $data[substr($path,strlen($base)+1)]=[$s["mode"],$s["uid"],$s["gid"],$value];
      }
      if (!$data) exit(1); ksort($data,SORT_STRING); echo json_encode($data,JSON_THROW_ON_ERROR),"\n";'
}
expected_grub() {
    # Derive the expected bytes independently for the 7.4.1 internal-boot layout.
    php -n -r '
      $cfg=file_get_contents($argv[1]); if ($cfg===false||str_contains($cfg,"isolcpus=")) exit(1);
      $titles=["Unraid OS", "Unraid OS GUI Mode", "Unraid OS Safe Mode (no plugins, no GUI)", "Unraid OS GUI Safe Mode (no plugins)", "Memtest86+"];
      $seen=[]; $menu=null; $lines=explode("\n",$cfg);
      foreach ($lines as &$line) {
        if (preg_match("/^menuentry \"([^\"]+)\" [{]$/D",$line,$m)) {
          $menu=$m[1]; if (!in_array($menu,$titles,true)||isset($seen[$menu])) exit(1);
          $seen[$menu]=0;
        } elseif ($menu!==null && preg_match("~^\\s*linux\\s+(\\S+)(.*)$~D",$line,$m)) {
          if (++$seen[$menu]!==1) exit(1);
          if ($menu==="Memtest86+") { if ($m[1]!=="/boot@/memtest") exit(1); }
          else {
            $args=preg_split("/\\s+/",trim($m[2])); $safe=str_contains($menu,"Safe Mode");
            if ($m[1]!=="/boot@/bzimage" || $safe!==in_array("unraidsafemode",$args,true) || str_contains($menu,"GUI ")!==in_array("unraidguimode",$args,true)) exit(1);
            if (!$safe) { if (rtrim($line)!==$line) exit(1); $line.=" isolcpus=1"; }
          }
        } elseif ($menu!==null && trim($line)==="}") { if ($seen[$menu]!==1) exit(1); $menu=null; }
      }
      if (count($seen)!==count($titles)||$menu!==null) exit(1); echo implode("\n",$lines);' "$1"
}
live() {
    local desired=$1
    [[ $(cat /sys/devices/system/cpu/isolated) == "$desired" ]]
    awk -v cpu="$desired" '{
        count=0; for(i=1;i<=NF;i++) if($i~/^isolcpus=/){count++; if ($i!="isolcpus="cpu) exit 1}
        if (count!=(cpu!=""?1:0)) exit 1
    }' /proc/cmdline
}
admin() { "$root/agent" --state-dir "$root/state" "$@"; }
cli() { SSL_CERT_FILE="$root/cert" "$root/cli" --server https://127.0.0.1:19448 --token-file "$root/operator" --json "$@"; }
agent_start() {
    [[ -z $(ss -lntH 'sport = :19448') ]]
    "$root/agent" --state-dir "$root/state" --adapters native --listen 127.0.0.1:19448 --tls-cert "$root/cert" --tls-key "$root/key" >"$root/agent.log" 2>&1 &
    agent_pid=$!
    trap 'kill "$agent_pid" 2>/dev/null || true; wait "$agent_pid" 2>/dev/null || true' EXIT
    for i in {1..80}; do
        if ss -Hlnpt 'sport = :19448' | grep -qF "pid=$agent_pid,"; then break; fi
        kill -0 "$agent_pid"; sleep .1
    done
    ss -Hlnpt 'sport = :19448' | grep -qF "pid=$agent_pid,"
    cli workflows | jq -e '.workflows==["hardware.cpu.isolation"]' >/dev/null
}
plan() {
    local want=$1
    input=$(jq -cn --arg cpus "$want" '{target:"host",cpus:$cpus}')
    cli plan "$action" --input "$input" >"$root/plan.json"
    plan_id=$(jq -er --arg a "$action" 'select(.action==$a and .targets==["host"] and (.versions.host|type=="string" and length>0))|.id' "$root/plan.json")
    [[ $plan_id =~ $uuid ]]
}
check_run() {
    local file=$1 stage=$2 desired=$3 active=$4 status=$5 boot=$6
    jq -e --arg a "$action" --arg request "$(cat "$root/$stage.request")" --arg desired "$desired" --arg active "$active" --arg status "$status" --arg boot "$boot" '
        .action==$a and .request_id==$request and .status==$status and .targets==["host"] and
        (.results|length)==1 and .results[0].target=="host" and .results[0].status==$status and
        (.results[0].evidence | .requested==$desired and .live==$active and .kernel_isolated==$active and .boot_id==$boot and
         .saved==[$desired,$desired] and .reboot_required==($status=="unknown"))' "$file" >/dev/null
}
apply() {
    local step=$1 desired=$2 active=$3
    if [[ ! -e $root/$step.request ]]; then cat /proc/sys/kernel/random/uuid >"$root/$step.request"; fi
    local key
    key=$(cat "$root/$step.request")
    [[ $key =~ $uuid ]]
    if ! cli run lookup "$key" >"$root/$step.json" 2>"$root/lookup.err"; then
        grep -qx 'agent returned HTTP 404' "$root/lookup.err"
        plan "$desired"
        cli call "$action" --input "$input" --apply --plan "$plan_id" --request-id "$key" >"$root/$step.json" 2>"$root/$step.stderr"
        cmp "$root/$step.request" "$root/$step.stderr"
    fi
    check_run "$root/$step.json" "$step" "$desired" "$active" unknown "$boot_id"
    cli run lookup "$key" >"$root/same-boot.json"
    check_run "$root/same-boot.json" "$step" "$desired" "$active" unknown "$boot_id"
}
observe() {
    local step=$1 desired=$2
    cli run lookup "$(cat "$root/$step.request")" >"$root/$step-confirmed.json"
    check_run "$root/$step-confirmed.json" "$step" "$desired" "$desired" succeeded "$boot_id"
    jq -ne --slurpfile original "$root/$step.json" --slurpfile now "$root/$step-confirmed.json" '$original[0].id==$now[0].id' >/dev/null
}
if [[ $phase == prepare ]]; then
    [[ ! -e $root && -x ${TEST_AGENT:?matching candidate required} && -x ${TEST_CLI:?matching candidate required} ]]
    live ''
    mkdir -m 700 "$root"
    printf '%s\n' "$nonce" >"$root/session"
    cp -- "$TEST_AGENT" "$root/agent"
    cp -- "$TEST_CLI" "$root/cli"
    chmod 700 "$root"/{agent,cli}
    cp -- "$cfg" "$root/grub.original"
    attributes >"$root/attributes"
    cp /proc/cmdline "$root/cmdline.original"
    printf '%s\n' "$boot_id" >"$root/initial.boot"
    expected_grub "$root/grub.original" >"$root/grub.isolated"
    grub-script-check "$root/grub.isolated"
    config_manifest >"$root/config.original"
    openssl req -x509 -newkey rsa:2048 -nodes -days 7 -subj /CN=cpu-isolation -addext 'subjectAltName=IP:127.0.0.1' -keyout "$root/key" -out "$root/cert" >"$root/openssl.log" 2>&1
    admin policy set --only-write-domain hardware >/dev/null
    admin token issue --actions "$action" --targets host --out "$root/operator" >"$root/record"
    agent_start
    plan 1
    cmp "$cfg" "$root/grub.original"
    printf 'PASS isolation baseline, normal/GUI and two safe GRUB entries, two online CPUs and native host plan\n'
    exit
fi
[[ -d $root && ! -L $root && $(stat -c '%a %u' "$root") == '700 0' && $(cat "$root/session") == "$nonce" ]]
case $phase in
  enable)
    [[ $boot_id == "$(cat "$root/initial.boot")" && ! -e $root/clear.request ]]
    live ''
    if [[ ! -f $root/enable.request ]]; then cmp "$cfg" "$root/grub.original"; fi
    config_manifest >"$root/enable.config-before"
    agent_start; apply enable 1 ''
    cmp "$cfg" "$root/grub.isolated"
    attributes | cmp - "$root/attributes"
    config_manifest | cmp - "$root/enable.config-before"
    live ''
    echo 'PASS CPU1 saved in normal/GUI only; live set still empty and original run awaits a new boot';;
  after-reboot)
    [[ $boot_id != "$(cat "$root/initial.boot")" ]]
    cmp "$cfg" "$root/grub.isolated"
    live 1
    agent_start; observe enable 1
    printf '%s\n' "$boot_id" >"$root/isolated.boot"
    echo 'PASS new boot independently confirmed CPU1 in cmdline and sysfs; original enable run succeeded';;
  clear)
    [[ $boot_id == "$(cat "$root/isolated.boot")" ]]
    live 1
    if [[ ! -f $root/clear.request ]]; then cmp "$cfg" "$root/grub.isolated"; fi
    config_manifest >"$root/clear.config-before"
    agent_start; apply clear '' 1
    cmp "$cfg" "$root/grub.original"
    attributes | cmp - "$root/attributes"
    config_manifest | cmp - "$root/clear.config-before"
    echo 'PASS original GRUB bytes and attributes restored; clear run awaits next boot';;
  after-coldboot)
    [[ $boot_id != "$(cat "$root/initial.boot")" && $boot_id != "$(cat "$root/isolated.boot")" ]]
    live ''
    cmp /proc/cmdline "$root/cmdline.original"
    cmp "$cfg" "$root/grub.original"
    attributes | cmp - "$root/attributes"
    agent_start; observe clear ''
    config_manifest >"$root/config.final"
    # On this installed release rc.6 runs seedrng and saves fresh entropy at
    # shutdown. Keep its ownership and mode in the comparison and require
    # rotation. The enable/clear checks above still compare every byte.
    grep -Fxq '/usr/sbin/seedrng' /etc/rc.d/rc.6
    grep -Fxq '/bin/cp -f /var/lib/seedrng/seed.credit /boot/config/random-seed 2>/dev/null' /etc/rc.d/rc.6
    [[ $(stat -c '%a:%u:%g:%s' /boot/config/random-seed) == 400:0:0:32 ]]
    php -n -r '
        $before=json_decode(file_get_contents($argv[1]),true,flags:JSON_THROW_ON_ERROR);
        $after=json_decode(file_get_contents($argv[2]),true,flags:JSON_THROW_ON_ERROR);
        $key="random-seed";
        if (($before[$key][3][0]??null)!=="file" || ($after[$key][3][0]??null)!=="file" ||
            !preg_match("/^[0-9a-f]{64}$/D",$before[$key][3][1]) ||
            !preg_match("/^[0-9a-f]{64}$/D",$after[$key][3][1]) ||
            $before[$key][3][1]===$after[$key][3][1]) exit(1);
        $after[$key][3][1]=$before[$key][3][1];
        if ($before!==$after) exit(1);
    ' "$root/config.original" "$root/config.final"
    touch "$root/verified"
    echo 'PASS second boot restored kernel CPUs, cmdline, GRUB and original clear run; stock entropy rotated and every other config entry matched';;
  recover-config)
    # Explicit operational recovery if the first boot or receipt check failed.
    # The baseline and exact planned edit are the only admissible inputs.
    if ! cmp -s "$cfg" "$root/grub.original"; then
        cmp "$cfg" "$root/grub.isolated"
        attributes | cmp - "$root/attributes"
        rescue=$(mktemp /boot/grub/.unraid-isolation-XXXXXXXX)
        trap 'rm -f -- "$rescue"' EXIT
        cp --preserve=mode,ownership -- "$cfg" "$rescue"
        cat "$root/grub.original" >"$rescue"
        grub-script-check "$rescue"
        sync -f "$rescue"
        cmp "$cfg" "$root/grub.isolated"
        mv -T -- "$rescue" "$cfg"
        sync -f "$cfg"
    fi
    cmp "$cfg" "$root/grub.original"
    attributes | cmp - "$root/attributes"
    echo 'RECOVERED original GRUB bytes and permissions; coordinated boot and live verification still required';;
  cleanup)
    [[ -f $root/verified ]]
    admin token revoke "$(cat "$root/record")"
    rm -rf -- "$root"
    echo 'PASS private CPU isolation state removed';;
  *) echo 'Unknown CPU isolation stage' >&2; exit 2;;
esac
