#!/bin/bash
# On the isolated installed guest, first run hardware-pci-inventory.sh.
# Supply TEST_MANAGEMENT_MAC on every invocation. The inventory binds the PF MAC
# and root port to this QEMU fixture. Never enable the script on the production NAS.
# Each invocation takes a stage and one fresh UUID shared across the test:
#   prepare (also supply TEST_AGENT and TEST_CLI), plan, vf-create, vf-bind,
#   vf-release, vf-clear-default, vf-remove, vfio-plan, vfio-enable, [coordinator boots], vfio-observe,
#   vfio-disable, [coordinator boots], vfio-restored, cleanup.
# If the boot binding was saved but igb is still live, vfio-cancel clears only
# this run's pending binding. A later boot is needed if the boot marker still selects it.
# For hardware changes set UNRAID_PCI_APPLY to the exact stage. The coordinator
# handles boots; this script never boots a machine or changes QEMU parameters.
set -eEuo pipefail
umask 077
phase=${1:-inventory}
source "$(dirname -- "${BASH_SOURCE[0]}")/hardware-pci-inventory.sh"
if [[ $phase == inventory ]]; then pci_inventory; printf 'Observed isolated native PF %s\n' "$pf"; exit; fi
uuid='^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'
nonce=${2:?persistent test UUID required}
[[ $nonce =~ $uuid && ${UNRAID_PCI_E2E:-} == 1 ]]
case $phase in
  prepare|plan|vfio-plan|vfio-observe|vfio-restored|cleanup) ;;
  vf-create|vf-bind|vf-release|vf-clear-default|vf-remove|vfio-enable|vfio-disable|vfio-cancel)
      [[ ${UNRAID_PCI_APPLY:-} == "$phase" ]] || pci_fail "explicit approval for stage $phase required";;
  *) pci_fail 'unknown phase';;
esac
trap 'echo "PCI acceptance stopped during $phase at line $LINENO" >&2' ERR
root=/boot/.unraid-cli-pci-$nonce
boot=$(< /proc/sys/kernel/random/boot_id)
[[ $boot =~ $uuid ]]
if [[ $phase == prepare ]]; then
    [[ ! -e $root && ! -L $root && -x ${TEST_AGENT:?matching guest candidate required} && -x ${TEST_CLI:?matching guest candidate required} ]]
    pci_inventory
else
    [[ -d $root && ! -L $root && $(stat -c '%u:%a' "$root") == 0:700 && $(<"$root/session") == "$nonce" ]]
    pci_inventory "$root"
fi
sriov=hardware.sriov.update
vfio=hardware.pci.vfio.update
origin=https://127.0.0.1:19458
admin() { "$root/agent" --state-dir "$root/state" "$@"; }
cli() { local role=$1; shift; SSL_CERT_FILE="$root/cert" NO_PROXY=127.0.0.1 "$root/cli" --server "$origin" --token-file "$root/$role" --json "$@"; }
agent_pid=
stop_agent() {
    if [[ -n $agent_pid ]]; then kill "$agent_pid" 2>/dev/null || true; wait "$agent_pid" 2>/dev/null || true; fi
}
trap stop_agent EXIT
start_agent() {
    local listeners
    listeners=$(ss -Hlnpt 'sport = :19458')
    [[ -z $listeners ]]
    "$root/agent" --state-dir "$root/state" --adapters native --listen 127.0.0.1:19458 --tls-cert "$root/cert" --tls-key "$root/key" >"$root/agent.log" 2>&1 &
    agent_pid=$!
    for _ in {1..120}; do
        if ss -Hlnpt 'sport = :19458' | grep -F "pid=$agent_pid," >/dev/null; then return; fi
        kill -0 "$agent_pid"; sleep .1
    done
    pci_fail 'private loopback agent did not start'
}
# Scope the fixture to an otherwise unused set of PCI boot files. Accept the
# stock helper's optional outer quotes. Never source a boot config as shell.
cfg_eq() {
    local file=/boot/config/$1 key=$2 want=$3 s value
    if [[ ! -e $file && ! -L $file ]]; then [[ -z $want ]]; return; fi
    [[ -f $file && ! -L $file ]]
    s=$(<"$file")
    if [[ -z $s ]]; then [[ -z $want ]]; return; fi
    [[ $s == "$key="* && $s != *$'\n'* ]]
    value=${s#*=}
    if [[ $value == \"*\" ]]; then value=${value#\"}; value=${value%\"}; fi
    [[ ${value,,} == "$want" ]]
}
vf_cfg() { cfg_eq sriov.cfg VFS "$1"; }
mac_cfg() { cfg_eq sriovvfs.cfg VFSETTINGS "$1"; }
binding() { cfg_eq vfio-pci.cfg BIND "$1"; }
at_boot() { cfg_eq vfio-pci.boot BIND "$1"; }
empty_cfg() { vf_cfg ''; mac_cfg ''; binding ''; at_boot ''; }
# Keep original bytes, ownership, mode and existence of each boot file. Only
# replacements actually observed from this run may be restored at cleanup.
boot_files=(sriov.cfg sriovvfs.cfg vfio-pci.cfg vfio-pci.boot)
private_regular() { [[ -f $1 && ! -L $1 && $(stat -c %h "$1") == 1 ]]; }
signature() {
    private_regular "$1" || return 1
    stat -c '%a:%u:%g:%d:%i:%s:%Y:%Z' "$1"
    sha256sum "$1" | cut -d' ' -f1
}
originals() {
    local file path
    mkdir -m 700 "$root/original" "$root/written"
    for file in "${boot_files[@]}"; do
        path=/boot/config/$file
        if [[ -e $path || -L $path ]]; then
            private_regular "$path"
            cp --preserve=all -- "$path" "$root/original/$file"
        fi
    done
}
record_empty() {
    local file=$1 key=$2 path=/boot/config/$1
    private_regular "$path"
    cmp -s "$path" <(printf '%s=\n' "$key") || pci_fail 'unexpected final configuration format'
    signature "$path" >"$root/written/$file"
}
original_matches() {
    local file=$1 path=/boot/config/$1 original=$root/original/$1
    if [[ -f $original ]]; then
        private_regular "$path" && cmp -s "$path" "$original" &&
            [[ $(stat -c '%a:%u:%g' "$path") == "$(stat -c '%a:%u:%g' "$original")" ]]
    else
        [[ ! -e $path && ! -L $path ]]
    fi
}
restore_originals() {
    local file path original temporary
    for file in "${boot_files[@]}"; do
        if ! original_matches "$file"; then
            [[ -f $root/written/$file ]] || pci_fail 'an untracked boot file changed'
            signature "/boot/config/$file" | cmp - "$root/written/$file" >/dev/null
        fi
    done
    for file in "${boot_files[@]}"; do
        if original_matches "$file"; then continue; fi
        path=/boot/config/$file
        original=$root/original/$file
        if [[ -f $original ]]; then
            temporary=$(mktemp /boot/config/.pci-restore-XXXXXXXX)
            if ! cp --preserve=all -- "$original" "$temporary" || ! signature "$path" | cmp -s - "$root/written/$file"; then
                rm -f -- "$temporary"; pci_fail 'boot file changed before restoration'
            fi
            mv -T -- "$temporary" "$path"
        else
            signature "$path" | cmp - "$root/written/$file" >/dev/null
            rm -- "$path"
        fi
        original_matches "$file"
    done
    sync -f /boot/config
}
# A phase may be retried with its own durable request ID after a lost response.
request() {
    local action=$1 id=$2 role=$3 args=$4 status=$5 key
    if [[ ! -f $root/$phase.request ]]; then cat /proc/sys/kernel/random/uuid >"$root/$phase.request"; fi
    key=$(<"$root/$phase.request"); [[ $key =~ $uuid ]]
    cli "$role" call "$action" --input "$args" --request-id "$key" --apply >"$root/$phase.json" 2>"$root/$phase.err"
    jq -e --arg a "$action" --arg id "pci:$id" --arg k "$key" --arg s "$status" '
        .action==$a and .request_id==$k and .status==$s and .targets==[$id] and
        (.results|length)==1 and .results[0].target==$id and .results[0].status==$s' "$root/$phase.json" >/dev/null
}
check_plan() {
    local action=$1 id=$2 role=$3 args=$4
    cli "$role" plan "$action" --input "$args" >"$root/plan.json"
    jq -e --arg a "$action" --arg id "pci:$id" '
      .action==$a and .targets==[$id] and (.versions[$id]|type=="string" and length>0)' "$root/plan.json" >/dev/null
}
denied() {
    local action=$1 role=$2 args=$3
    if cli "$role" plan "$action" --input "$args" >/dev/null 2>"$root/denied.err"; then pci_fail 'unscoped PCI preflight succeeded'; fi
    grep -E '^agent returned HTTP 403$|^unknown or unauthorized action$' "$root/denied.err" >/dev/null
    local code payload
    payload=$(jq -cn --argjson in "$args" '{action:"update",input:$in}')
    # A filtered catalog may deny in the client. Verify the gateway separately.
    code=$({
        printf 'header = "Authorization: Bearer '
        tr -d '\r\n' <"$root/$role"
        printf '"\n'
    } | curl --noproxy '*' -sS --cacert "$root/cert" --config - --json "$payload" \
        -o "$root/denied.response" -w '%{http_code}' "$origin/api/v2/workflows/${action%.*}/plans")
    [[ $code == 403 ]]
}
pf_count() { jq -cn --arg t "$pf" --argjson n "$1" '{target:$t,count:$n}'; }
pf_bind() { jq -cn --arg t "$pf" --argjson e "$1" '{target:$t,enabled:$e}'; }
vf_input() { jq -cn --arg t "$vf" --arg m "$2" --argjson e "$1" '{target:$t,vfio:$e,mac:$m}'; }
vf_mac() {
    ip -j -d link show dev "$pf_nic" | jq -er '.[0].vfinfo_list|map(select(.vf==0))|select(length==1)|.[0].address|ascii_downcase'
}
same_boot() { [[ $boot == "$(<"$root/initial.boot")" && $pf_driver == igb ]]; }
active_vf() {
    same_boot
    [[ -n $vf && $vf == "$(<"$root/vf.id")" && $(<"$pci/$pf/sriov_numvfs") == 1 ]]
    vf_cfg "$pf|8086:10c9|1"; binding ''; at_boot ''
}
vf_evidence() {
    jq -e --arg vf "$vf" --arg pf "$pf" --arg mac "$1" --arg driver "$2" --arg hash "$(sha256sum /boot/config/sriovvfs.cfg | cut -d' ' -f1)" '
      .results[0].evidence | .vf==$vf and .pf==$pf and .index=="0" and .driver==$driver and .mac==$mac and .saved_digest==$hash' "$root/$phase.json" >/dev/null
}
boot_result() {
    local file=$1 value=$2 status=$3 key=$4
    jq -e --arg pf "$pf" --arg s "$status" --arg boot "$boot" --arg driver "$pf_driver" --arg a "$vfio" --arg k "$key" --argjson enabled "$value" '
       .action==$a and .request_id==$k and .status==$s and .targets==["pci:"+$pf] and
       (.results|length)==1 and .results[0].status==$s and .results[0].target==("pci:"+$pf) and
       (.results[0].evidence| .address==$pf and .vendor_device=="8086:10c9" and .saved==$enabled and .enabled==$enabled and .live_driver==$driver and .boot_id==$boot and .reboot_required==($s=="unknown"))' "$file" >/dev/null
}
observe_boot() {
    local original=$1 enabled=$2 key
    key=$(<"$root/$original.request"); [[ $key =~ $uuid ]]
    cli pf-token run lookup "$key" >"$root/$phase.json"
    boot_result "$root/$phase.json" "$enabled" succeeded "$key"
    jq -ne --slurpfile old "$root/$original.json" --slurpfile new "$root/$phase.json" '$old[0].id==$new[0].id' >/dev/null
}
case $phase in
 prepare)
    [[ $pf_driver == igb && -z $vf && $(<"$pci/$pf/sriov_numvfs") == 0 && ! -e /boot/config/sriov_disabled ]]
    empty_cfg
    mkdir -m 700 "$root"
    originals
    printf '%s\n' "$nonce" >"$root/session"; printf '%s\n' "$identity" >"$root/identity"; printf '%s\n' "$boot" >"$root/initial.boot"
    cp "$TEST_AGENT" "$root/agent"; cp "$TEST_CLI" "$root/cli"; chmod 700 "$root"/{agent,cli}
    openssl req -x509 -newkey rsa:2048 -nodes -days 7 -subj /CN=pci-acceptance -addext 'subjectAltName=IP:127.0.0.1' -keyout "$root/key" -out "$root/cert" >"$root/openssl.log" 2>&1
    admin policy set --only-write-domain hardware >/dev/null
    admin token issue --actions "$sriov,$vfio" --targets "pci:$pf" --out "$root/pf-token" >"$root/pf.record"
    admin token issue --actions "$sriov,$vfio" --targets host --out "$root/denied-token" >"$root/denied.record"
    echo 'Prepared dedicated PF credentials and boot identity';;
 plan)
    same_boot; [[ -z $vf ]]; empty_cfg; start_agent
    denied "$sriov" denied-token "$(pf_count 1)"; denied "$vfio" denied-token "$(pf_bind true)"
    check_plan "$sriov" "$pf" pf-token "$(pf_count 1)"
    [[ $(<"$pci/$pf/sriov_numvfs") == 0 && $(pci_driver "$pf") == igb ]]; empty_cfg
    touch "$root/planned"; echo 'PASS exact SR-IOV PF plan, wrong-scope denial and unchanged live and boot state';;
 vfio-plan)
    same_boot; [[ -z $vf && $(<"$pci/$pf/sriov_numvfs") == 0 ]]; empty_cfg; start_agent
    check_plan "$vfio" "$pf" pf-token "$(pf_bind true)"
    empty_cfg; touch "$root/vfio-planned"; echo 'PASS exact PF boot binding preflight with zero live VFs';;
 vf-create)
    same_boot; [[ -f $root/planned && ! -f $root/vf-remove.request ]]
    if [[ ! -f $root/vf-create.request ]]; then [[ -z $vf ]]; empty_cfg; fi
    start_agent; request "$sriov" "$pf" pf-token "$(pf_count 1)" succeeded
    pci_inventory "$root"
    [[ -n $vf && $(<"$pci/$pf/sriov_numvfs") == 1 ]]
    printf '%s\n' "$vf" >"$root/vf.id"
    vf_cfg "$pf|8086:10c9|1"; mac_cfg ''
    jq -e --arg pf "$pf" --arg vf "$vf" '.results[0].evidence|.address==$pf and .vendor_device=="8086:10c9" and .saved_count==1 and .live_count==1 and (.virtual_functions|length)==1 and .virtual_functions[0].address==$vf and .virtual_functions[0].index==0' "$root/$phase.json" >/dev/null
    if [[ ! -f $root/vf-token ]]; then admin token issue --actions "$sriov" --targets "pci:$vf" --out "$root/vf-token" >"$root/vf.record"; fi
    touch "$root/vf-created"; echo 'PASS count 1 and reciprocal VF0 association on the isolated PF';;
 vf-bind)
    active_vf; [[ -f $root/vf-created && ! -f $root/vf-release.request ]]; pci_group "$vf"
    if [[ ! -f $root/vf-bind.request ]]; then
        [[ $(pci_driver "$vf") == igbvf ]] || pci_fail 'VF0 lacks the native guest driver'
        original_mac=$(vf_mac)
        [[ $original_mac =~ ^[0-9a-f][02468ace](:[0-9a-f]{2}){5}$ && $original_mac != "$vf_test_mac" ]]
        printf '%s\n' "$original_mac" >"$root/vf.original-mac"
        mac_cfg ''
    fi
    start_agent; denied "$sriov" pf-token "$(vf_input true "$vf_test_mac")"
    request "$sriov" "$vf" vf-token "$(vf_input true "$vf_test_mac")" succeeded
    [[ $(pci_driver "$vf") == vfio-pci && $(vf_mac) == "$vf_test_mac" ]]
    mac_cfg "$vf|8086:10ca|0x02|1|$vf_test_mac"; vf_evidence "$vf_test_mac" vfio-pci
    touch "$root/vf-bound"; echo 'PASS VF0 MAC and driver observed on the PF and VF respectively';;
 vf-release)
    active_vf; [[ -f $root/vf-bind.request && ! -f $root/vf-remove.request ]]; pci_group "$vf"; pci_no_vfio_users "$vf"
    original_mac=$(<"$root/vf.original-mac")
    [[ $original_mac =~ ^[0-9a-f][02468ace](:[0-9a-f]{2}){5}$ ]]
    start_agent; request "$sriov" "$vf" vf-token "$(vf_input false "$original_mac")" succeeded
    [[ $(pci_driver "$vf") == igbvf && $(vf_mac) == "$original_mac" ]]
    vf_evidence "$original_mac" igbvf
    if [[ $original_mac == 00:00:00:00:00:00 ]]; then
        mac_cfg ''; record_empty sriovvfs.cfg VFSETTINGS
    else
        mac_cfg "$vf|8086:10ca|0x02|0|$original_mac"
    fi
    touch "$root/vf-released"; echo 'PASS VF0 native driver and original MAC restored';;
 vf-clear-default)
    active_vf; [[ -f $root/vf-released && ! -f $root/vf-remove.request && $(pci_driver "$vf") == igbvf ]]
    original_mac=$(<"$root/vf.original-mac")
    if [[ $original_mac != 00:00:00:00:00:00 ]]; then
        # Reinstating an originally allocated MAC through the API records an
        # override. Remove that saved override before destroying this test VF.
        start_agent; request "$sriov" "$vf" vf-token "$(vf_input false 00:00:00:00:00:00)" succeeded
        [[ $(vf_mac) == 00:00:00:00:00:00 ]]; vf_evidence 00:00:00:00:00:00 igbvf
    fi
    mac_cfg ''; record_empty sriovvfs.cfg VFSETTINGS
    echo 'PASS original absence of persistent VF overrides confirmed';;
 vf-remove)
    same_boot; [[ -f $root/vf-create.request && ! -f $root/vfio-enable.request ]]; mac_cfg ''; binding ''; at_boot ''
    if [[ -n $vf ]]; then
        # A lost response may precede writing vf.id. The validated virtfn0
        # and reciprocal physfn on this previously empty PF still identify it.
        if [[ -f $root/vf.id ]]; then [[ $vf == "$(<"$root/vf.id")" ]]; fi
        [[ $(pci_driver "$vf") != vfio-pci ]]
        vf_cfg "$pf|8086:10c9|1"
    else [[ -f $root/vf-remove.request ]]; fi
    start_agent; request "$sriov" "$pf" pf-token "$(pf_count 0)" succeeded
    pci_inventory "$root"; [[ -z $vf && $(<"$pci/$pf/sriov_numvfs") == 0 ]]; empty_cfg
    jq -e --arg pf "$pf" '.results[0].evidence|.address==$pf and .saved_count==0 and .live_count==0 and .virtual_functions==[]' "$root/$phase.json" >/dev/null
    record_empty sriov.cfg VFS; touch "$root/vf-removed"; echo 'PASS count 0, no VF PCI links and original empty PCI settings';;
 vfio-enable)
    same_boot; [[ -f $root/vfio-planned && -z $vf && $(<"$pci/$pf/sriov_numvfs") == 0 && ! -f $root/vfio-disable.request ]]
    vf_cfg ''; mac_cfg ''; at_boot ''
    if [[ ! -f $root/vfio-enable.request ]]; then binding ''; fi
    start_agent; request "$vfio" "$pf" pf-token "$(pf_bind true)" unknown
    binding "$pf|8086:10c9"; at_boot ''; boot_result "$root/$phase.json" true unknown "$(<"$root/$phase.request")"
    echo 'PASS saved PF VFIO binding; original driver remains live until a coordinator boot';;
 vfio-observe)
    [[ $pf_driver == vfio-pci && $boot != "$(<"$root/initial.boot")" && -z $vf ]]
    binding "$pf|8086:10c9"; at_boot "$pf|8086:10c9"; vf_cfg ''; mac_cfg ''
    start_agent; observe_boot vfio-enable true; printf '%s\n' "$boot" >"$root/bound.boot"
    echo 'PASS new boot, saved PF binding, live vfio-pci driver and original receipt';;
 vfio-disable)
    [[ -f $root/vfio-enable.request && $pf_driver == vfio-pci && $boot != "$(<"$root/initial.boot")" && -z $vf ]]
    at_boot "$pf|8086:10c9"; vf_cfg ''; mac_cfg ''; pci_no_vfio_users "$pf"
    if [[ ! -f $root/vfio-disable.request ]]; then binding "$pf|8086:10c9"; fi
    start_agent; request "$vfio" "$pf" pf-token "$(pf_bind false)" unknown
    binding ''; at_boot "$pf|8086:10c9"; boot_result "$root/$phase.json" false unknown "$(<"$root/$phase.request")"
    record_empty vfio-pci.cfg BIND; printf '%s\n' "$boot" >"$root/disable.boot"; echo 'PASS PF binding cleared; native driver restoration awaits the next coordinated boot';;
 vfio-cancel)
    [[ $pf_driver == igb && -z $vf && -e $root/vfio-enable.request && ! -e $root/vfio-disable.request && $(<"$pci/$pf/sriov_numvfs") == 0 ]]
    vf_cfg ''; mac_cfg ''
    if ! cmp -s /boot/config/vfio-pci.cfg <(printf 'BIND=%s|8086:10c9\n' "$pf"); then
        # A failed preflight can leave a request ID without creating a binding.
        binding ''
    fi
    if cmp -s "/boot/config/vfio-pci.boot" <(printf 'BIND=%s|8086:10c9\n' "$pf"); then
        required=unknown
    else
        at_boot ''; required=succeeded
    fi
    start_agent; request "$vfio" "$pf" pf-token "$(pf_bind false)" "$required"
    binding ''; boot_result "$root/$phase.json" false "$required" "$(<"$root/$phase.request")"
    if ! original_matches vfio-pci.cfg; then record_empty vfio-pci.cfg BIND; fi
    if [[ $required == succeeded ]]; then
        touch "$root/cancelled"; echo 'RECOVERED pending PF binding cleared while igb remains live'
    else
        printf '%s\n' "$boot" >"$root/disable.boot"; echo 'RECOVERY pending; verify after a coordinator boot with vfio-restored'
    fi;;
 vfio-restored)
    [[ $pf_driver == igb && -z $vf && $boot != "$(<"$root/initial.boot")" && $boot != "$(<"$root/disable.boot")" && $(<"$pci/$pf/sriov_numvfs") == 0 ]]
    empty_cfg; start_agent
    if [[ -e $root/vfio-cancel.request ]]; then
        observe_boot vfio-cancel false; touch "$root/cancelled"
        echo 'RECOVERED cancellation confirmed after coordinator boot'
    else
        observe_boot vfio-disable false; touch "$root/restored"
        echo 'PASS igb, original PF MAC, management route, dedicated port, empty settings and original disable receipt'
    fi
    record_empty vfio-pci.boot BIND;;
 cleanup)
    [[ $pf_driver == igb && -z $vf && $(<"$pci/$pf/sriov_numvfs") == 0 ]]; empty_cfg
    if [[ -e $root/vfio-enable.request ]]; then [[ -f $root/restored || -f $root/cancelled ]]; fi
    if [[ -e $root/vf-create.request ]]; then [[ -f $root/vf-removed ]]; fi
    restore_originals
    for role in pf denied vf; do
        if [[ -f $root/$role.record ]]; then admin token revoke "$(<"$root/$role.record")" >/dev/null; fi
    done
    rm -rf -- "$root"; echo 'PASS four boot files restored to original presence, bytes and permissions, private PCI state removed';;
esac
