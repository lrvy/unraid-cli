#!/bin/bash
# Run in the designated disposable guest. This test calls one read action and
# requests plans for absent hardware. The agent, grants and plans are private.
set -euo pipefail
umask 077
[[ ${UNRAID_HARDWARE_READ_E2E:-} == 1 && $EUID == 0 ]]
: "${TEST_CLI:?Set TEST_CLI to the matching guest CLI executable}"
grep -qx 'version="7.4.1"' /etc/unraid-version
[[ $(uname -r) == *-Unraid ]]
printf 'Guest 7.4.1, kernel %s\n' "$(uname -r)"
[[ -x $TEST_CLI && -x /usr/sbin/lshw ]]
private=$(mktemp -d /tmp/unraid-hardware-read.XXXXXXXX)
agent=/usr/local/sbin/unraid-agent
pid=
trap 'if [[ -n $pid ]]; then kill "$pid" 2>/dev/null || true; wait "$pid" 2>/dev/null || true; fi; rm -rf -- "$private"' EXIT
admin() { "$agent" --state-dir "$private/state" "$@"; }
port=${TEST_HARDWARE_PORT:-19448}
[[ $port =~ ^[0-9]{4,5}$ && $port -ge 1024 && $port -le 65535 ]]
[[ -z $(ss -H -lnt "sport = :$port") ]]
origin="https://127.0.0.1:$port"
test -d /sys/bus/pci/devices
shopt -s nullglob
devices=(/sys/bus/pci/devices/*)
[[ ${#devices[@]} -gt 0 ]]
bdf=${devices[0]##*/}
[[ $bdf =~ ^[0-9a-f]{4}:[0-9a-f]{2}:[0-9a-f]{2}\.[0-7]$ ]]
profile=hardware.hardware_profile.get
admin token init >/dev/null
admin token issue --actions "$profile" --targets host --out "$private/reader" >/dev/null
# Expose preflight in this process's private policy. No mutation endpoint is called.
admin policy set --only-write-domain hardware >/dev/null
admin token issue --actions hardware.cpu.governor.update,hardware.pci.vfio.update,hardware.sriov.update --targets "host,pci:$bdf" --out "$private/planner" >/dev/null
admin token issue --actions "$profile" --targets "pci:$bdf" --out "$private/unscoped" >/dev/null
export SSL_CERT_FILE=$private/cert
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj /CN=local-hardware-check -addext 'subjectAltName=IP:127.0.0.1' -keyout "$private/key" -out "$SSL_CERT_FILE" >/dev/null 2>&1
"$agent" --state-dir "$private/state" --adapters native --listen "127.0.0.1:$port" --tls-cert "$SSL_CERT_FILE" --tls-key "$private/key" >"$private/agent.log" 2>&1 &
pid=$!
# Supply authorization through a protected curl configuration, never argv.
for role in planner unscoped; do
    { printf 'header = "Authorization: Bearer '; tr -d '\r\n' <"$private/$role"; printf '"\n'; } >"$private/$role.curl"
done
for ((i=0; i<60; i++)); do
    if curl -s --cacert "$SSL_CERT_FILE" -o /dev/null "$origin/api/v2/info"; then break; fi
    kill -0 "$pid"
    sleep 0.2
done
call() {
    "$TEST_CLI" --server "$origin" --token-file "$private/reader" --json call "$profile" --input '{"target":"host"}'
}
request() {
    curl -sS --cacert "$SSL_CERT_FILE" --config "$private/$1.curl" --json "$3" -o "$private/response" -w '%{http_code}' "$origin/api/v2/$2"
}
status=$(request unscoped workflows/hardware.hardware_profile/actions/get '{"input":{"target":"host"}}')
[[ $status == 403 ]]
call >"$private/reported.json"
LC_ALL=C /usr/sbin/lshw -xml -sanitize -quiet >"$private/native.xml" 2>"$private/lshw.log"
php -r '
function inventory($xml) {
    $root=simplexml_load_string($xml, "SimpleXMLElement", LIBXML_NONET);
    if (!$root || !in_array($root->getName(), ["list","node"],true)) exit(2);
    $rows=[];
    foreach ($root->xpath("//node") as $n) {
        $rows[]=[(string)$n["class"],(string)$n["id"],(string)$n->businfo,(string)$n->vendor,(string)$n->product];
    }
    foreach ($root->xpath("//serial") as $serial) if ((string)$serial!=="[REMOVED]" && (string)$serial!=="") exit(3);
    sort($rows); return $rows;
}
$read=json_decode(file_get_contents($argv[1]),true,32,JSON_THROW_ON_ERROR);
if (($read["available"]??false)!==true) exit(4);
$seen=inventory($read["profile_xml"]); $native=inventory(file_get_contents($argv[2]));
$classes=array_unique(array_column($native,0));
if (!$seen || $seen!==$native || !in_array("processor",$classes,true)) exit(5);
printf("PASS sanitized local hardware profile, %d nodes and %d classes matched native lshw; target denial HTTP 403\n",count($seen),count($classes));
' "$private/reported.json" "$private/native.xml"
plan_absence() {
    local wf=$1 action=$2 input=$3 status
    status=$(request planner "workflows/$wf/plans" "$(jq -cn --arg a "$action" --argjson i "$input" '{action:$a,input:$i}')")
    # An unavailable native target currently maps to 502. A token or input
    # failure cannot stand in for checking the installed guest's capabilities.
    [[ $status == 502 ]] && jq -e '.code == "backend"' "$private/response" >/dev/null || {
        printf 'FAIL preflight %s, HTTP %s\n' "$wf.$action" "$status" >&2; return 1;
    }
    printf 'PASS %s preflight refused absent hardware, HTTP %s\n' "$wf.$action" "$status"
}
freq=(/sys/devices/system/cpu/cpu*/cpufreq/scaling_governor)
if [[ ${#freq[@]} == 0 && -x /usr/local/emhttp/webGui/scripts/powermode ]]; then
    plan_absence hardware.cpu.governor update '{"target":"host","governor":"performance"}'
fi
groups=(/sys/kernel/iommu_groups/[0-9]*)
if [[ ${#groups[@]} == 0 && ! -e /sys/bus/pci/devices/$bdf/iommu_group ]]; then
    plan_absence hardware.pci.vfio update "$(jq -cn --arg id "$bdf" '{target:$id,enabled:true}')"
    if [[ ! -e /sys/bus/pci/devices/$bdf/sriov_totalvfs ]]; then
        plan_absence hardware.sriov update "$(jq -cn --arg id "$bdf" '{target:$id,count:1}')"
    fi
fi
run_files=("$private"/state/runs/*.json)
[[ ${#run_files[@]} == 0 ]]
printf 'HARDWARE_READONLY_ACCEPTANCE_PASS\n'
