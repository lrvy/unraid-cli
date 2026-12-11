#!/bin/bash
# Both response files are original public publisher responses to stable queries.
# See docs/SOFTWARE-COVERAGE.md. Only the native cache envelope is added here.
set +x
set -Eeuo pipefail
umask 077
stage=identity
trap 'echo "FAIL software OS report at $stage (line $LINENO)" >&2' ERR
digest() { sha256sum "$1" | cut -d' ' -f1; }
if [[ $# == 0 ]]; then
    : "${TEST_BOOT_DISK:?}" "${TEST_DATA_DISK:?}" "${TEST_BOOT_SERIAL:?}" "${TEST_DATA_SERIAL:?}"
    : "${TEST_AGENT:?}" "${TEST_CLI:?}" "${TEST_OS_REPORT_CURRENT:?}" "${TEST_OS_REPORT_OLD:?}"
    [[ $EUID == 0 && -b $TEST_BOOT_DISK && -b $TEST_DATA_DISK && ! $TEST_BOOT_DISK -ef $TEST_DATA_DISK ]]
    [[ $(lsblk -ndo SERIAL "$TEST_BOOT_DISK" | xargs) == "$TEST_BOOT_SERIAL" && $(lsblk -ndo SERIAL "$TEST_DATA_DISK" | xargs) == "$TEST_DATA_SERIAL" ]]
    grep -qx 'version="7.4.1"' /etc/unraid-version
    grep -qx 'mdState="STOPPED"' /var/local/emhttp/var.ini
    grep -qx 'fsState="Stopped"' /var/local/emhttp/var.ini
    [[ $(uname -r) == 6.18.64-Unraid && -x $TEST_AGENT && -x $TEST_CLI ]]
    [[ $(digest /usr/local/emhttp/plugins/dynamix.plugin.manager/include/UnraidCheck.php) == 5b9bc5667e34be46c17e869117741184a3995a5571a2e1418e64a201f75be6c6 ]]
    [[ $(digest "$TEST_OS_REPORT_CURRENT") == af34ae9dfe2d2f9a4affc8f2490493ccc20736a4da01655d324ad16619194399 ]]
    [[ $(digest "$TEST_OS_REPORT_OLD") == 192b947b818e6dc0b75e2a137502cd16d686e60e77a916e0604b6fbe452df31e ]]
    cache_state() {
        if [[ -f /tmp/unraidcheck/result.json ]]; then digest /tmp/unraidcheck/result.json; else echo absent; fi
    }
    baseline=$(cache_state)
    w=$(mktemp -d /var/tmp/unraid-report.XXXXXXXX)
    trap 'rmdir -- "$w"' EXIT
    exec 7</proc/self/ns/net 8</proc/self/ns/mnt
    unshare --mount --net --pid --fork --mount-proc --kill-child=KILL --propagation private \
        /bin/bash "$(realpath "$0")" --run "$w"
    [[ $(cache_state) == "$baseline" ]]
    echo SOFTWARE_OS_REPORT_ACCEPTANCE_PASS
    exit
fi
[[ $# == 2 && $1 == --run && $2 == /var/tmp/unraid-report.* && $$ == 1 ]]
w=$2
[[ $(readlink /proc/self/ns/net) != "$(readlink /proc/self/fd/7)" && $(readlink /proc/self/ns/mnt) != "$(readlink /proc/self/fd/8)" ]]
exec 7<&- 8<&-
ip link set lo up
[[ -z $(ip route show default) && -z $(ip -6 route show default) ]]
mount -t tmpfs -o mode=0700,nosuid,nodev tmpfs "$w"
install -m 0700 "$TEST_AGENT" "$w/agent"
install -m 0700 "$TEST_CLI" "$w/cli"
install -m 0600 "$TEST_OS_REPORT_CURRENT" "$w/current.json"
install -m 0600 "$TEST_OS_REPORT_OLD" "$w/old.json"
for dir in /tmp /run /var/log /var/local/emhttp /boot/config; do mount -t tmpfs -o mode=0755,nosuid,nodev tmpfs "$dir"; done
chmod 1777 /tmp
mkdir -p /tmp/plugins /boot/config/plugins/dynamix /var/log/plugins
cp /etc/unraid-version /var/local/emhttp/var.ini
ln -s /usr/local/emhttp/plugins/unRAIDServer/unRAIDServer.plg /var/log/plugins/unRAIDServer.plg
[[ $(stat -fc %T /tmp) == tmpfs && $(stat -fc %T /boot/config) == tmpfs ]]
# The cache contains the publisher's JSON plus only the public branch and
# current_version parameters sent in the original HTTPS request.
install_report() {
    local input=$1 version=$2
    mkdir -p /tmp/unraidcheck
    chmod 0755 /tmp/unraidcheck
    jq -e --arg v "$version" '.version=="7.4.1" and .isEligible==true and .isNewer==($v=="7.4.0") and .sha256=="3372cf69676d28c31e9e92e2d6f9ebfe51b8fdabfe23d965a059a090a516c3b7"' "$input" >/dev/null
    jq --arg v "$version" '. + {params:{branch:"stable",current_version:$v}}' "$input" >/tmp/unraidcheck/result.json
    php -d short_open_tag=1 -r '
      $_SERVER["DOCUMENT_ROOT"]="/usr/local/emhttp";
      require "/usr/local/emhttp/plugins/dynamix.plugin.manager/include/UnraidCheck.php";
      $a=(new UnraidOsCheck())->getUnraidOSCheckResult();
      if ($a["version"]!=="7.4.1" || $a["params"]["current_version"]!==$argv[1] || $a["isNewer"]!==($argv[1]==="7.4.0")) exit(1);
    ' -- "$version"
}
unset HTTP_PROXY HTTPS_PROXY ALL_PROXY http_proxy https_proxy all_proxy
export NO_PROXY=127.0.0.1 no_proxy=127.0.0.1 SSL_CERT_FILE=$w/ca.crt
endpoint=https://127.0.0.1:19449
admin() { "$w/agent" --state-dir "$w/state" "$@"; }
admin token init >/dev/null
admin policy set --only-write-domain software >/dev/null
admin token issue --actions software.os_update.check,software.os_update.refresh,software.os_update.prepare,software.os_update.cancel --targets host --out "$w/operator" >/dev/null
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj '/CN=report' -addext 'subjectAltName=IP:127.0.0.1' \
    -keyout "$w/key" -out "$SSL_CERT_FILE" >/dev/null 2>&1
"$w/agent" --adapters native --state-dir "$w/state" --listen 127.0.0.1:19449 \
    --tls-cert "$SSL_CERT_FILE" --tls-key "$w/key" >"$w/agent.log" 2>&1 &
pid=$!
trap 'kill "$pid" 2>/dev/null || :; wait "$pid" 2>/dev/null || :' EXIT
for ((i=0;i<80;i++)); do
    kill -0 "$pid"
    code=$(curl -s --max-time 2 --cacert "$SSL_CERT_FILE" -o /dev/null -w '%{http_code}' "$endpoint/api/v2/openapi.json") || :
    [[ $code != 401 ]] || break
    sleep .1
done
[[ $code == 401 ]]
cli() { "$w/cli" --json --server "$endpoint" --token-file "$w/operator" "$@"; }
stage=no-pending-update
# This test version is only an input for the missing-transition guard. The
# guest has not staged an update and no release manifest or image is created.
if /sbin/mount | grep -F '/boot/previous/bz' >/dev/null; then exit 1; fi
if cli plan software.os_update.cancel --input '{"from_version":"7.4.1","to_version":"7.4.2"}' >"$w/cancel-plan" 2>"$w/cancel.err"; then exit 1; fi
grep -q 'HTTP 502' "$w/cancel.err"
[[ ! -e /tmp/plugins/unRAIDServer.plg ]]
echo 'PASS cancellation preflight rejected absence of a staged update on the unchanged installed boot'
stage=empty
cli call software.os_update.check | jq -e '.values.status=="no cached update" and .values.report_status=="not_checked"' >/dev/null
stage=official-publisher-reports
install_report "$w/current.json" 7.4.1
cli call software.os_update.check >"$w/current-check"
jq -e '.values | .report_status=="up_to_date" and .report_version=="7.4.1" and .report_current_version=="7.4.1" and .report_branch=="stable" and .report_eligible=="true" and .report_available=="false"' "$w/current-check" >/dev/null
if grep -Eqi 'changelog|update_exp|<html' "$w/current-check"; then exit 1; fi
stage=prepare-current
selection=$(jq -c '{sha256}' "$w/current.json")
if cli plan software.os_update.prepare --input "$selection" >"$w/prepared" 2>"$w/prepare.err"; then exit 1; fi
grep -q 'HTTP 502' "$w/prepare.err"
[[ ! -e /tmp/plugins/unRAIDServer.plg ]]
echo 'PASS selected release preflight rejected the authentic equal-version report and left the native OS manifest cache absent'
stage=older-capture
install_report "$w/old.json" 7.4.0
cli call software.os_update.check | jq -e '.values.status=="no cached update" and .values.report_status=="stale"' >/dev/null
echo 'PASS original public publisher responses read by the stock GUI cache reader and scoped HTTPS CLI; the earlier-release query is stale on the installed guest'
stage=disconnected-refresh
req=$(cat /proc/sys/kernel/random/uuid)
cli call software.os_update.refresh --apply --request-id "$req" >"$w/receipt" 2>"$w/refresh.err"
jq -e --arg req "$req" '
  .request_id==$req and .action=="software.os_update.refresh" and .status=="failed" and .targets==["host"] and
  (.results|length)==1 and .results[0].target=="host" and .results[0].status=="failed" and
  .results[0].evidence.ref=="os-release:7.4.1:failed" and .results[0].evidence.values=={
    installed:"7.4.1",report_current_version:"7.4.1",report_branch:"stable",report_status:"failed"}' "$w/receipt" >/dev/null
jq -e '.error=="Release check failed" and .params=={branch:"stable",current_version:"7.4.1"}' /tmp/unraidcheck/result.json >/dev/null
cli call software.os_update.check | jq -e '.values.report_status=="failed" and .values.status=="no cached update"' >/dev/null
cli run lookup "$req" >"$w/lookup"
jq -es '.[0]==.[1]' "$w/receipt" "$w/lookup" >/dev/null
echo 'PASS disconnected stock release check recorded its actual error, CLI refresh returned a failed receipt and lookup preserved it'
