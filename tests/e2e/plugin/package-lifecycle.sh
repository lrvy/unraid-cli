#!/bin/bash
# Run only on a dedicated installed 7.4.1 test guest with a running plugin.
# Each supplied directory contains the corresponding manifest and local txz.
#
# The candidate version is not a fixed literal. EXPECTED_VERSION (for example
# v2026.12.17.0006) is used when set, otherwise it is read from the FILE Name
# entry in TEST_PACKAGE_DIR/unraid-cli.plg. The resolved version must match the
# installed Agent and names the candidate package. It has to be a v version:
# vMAJOR.MINOR.PATCH or vYYYY.MM.DD.NNNN. The older fixture stays v0.0.0.
set -euo pipefail
umask 077
: "${TEST_BOOT_DISK:?}" "${TEST_BOOT_SERIAL:?}" "${TEST_OLD_PACKAGE_DIR:?}" "${TEST_PACKAGE_DIR:?}"
[[ $EUID = 0 && -b $TEST_BOOT_DISK && -n $TEST_BOOT_SERIAL ]]
[[ $(lsblk -ndo SERIAL "$TEST_BOOT_DISK" | xargs) = "$TEST_BOOT_SERIAL" ]]
grep -qx 'version="7.4.1"' /etc/unraid-version
installed=/usr/local/sbin/unraid-agent
cfg=/boot/config/plugins/unraid-cli/unraid-cli.cfg
cache=${cfg%/*}
manifest=${TEST_MANIFEST:-/boot/config/plugins/unraid-cli.plg}
if [[ ! -f $manifest ]]; then
    # The Unraid plugin manager keeps the manifest under its installed
    # basename (unraid-cli-<build>.plg); older fixtures used unraid-cli.plg.
    for candidate_manifest in /boot/config/plugins/unraid-cli-*.plg; do
        [[ -f $candidate_manifest ]] && manifest=$candidate_manifest && break
    done
fi
old=unraid-cli-0.0.0-x86_64-1.txz
rc=/etc/rc.d/rc.unraid-cli
version=${EXPECTED_VERSION:-}
version_pattern='^v([0-9]+\.[0-9]+\.[0-9]+|[0-9]{4}\.[0-9]{2}\.[0-9]{2}\.[0-9]{4})$'
if [[ -n $version ]]; then
    [[ $version =~ $version_pattern ]]
else
    candidate=$(sed -n 's/.*<FILE Name="[^"]*\/unraid-cli-\([^"/]*\)-x86_64-1\.txz">.*/\1/p' "$TEST_PACKAGE_DIR/unraid-cli.plg")
    [[ -n $candidate ]]
    version=v$candidate
    [[ $version =~ $version_pattern ]]
fi
current="unraid-cli-${version#v}-x86_64-1.txz"
[[ $("$installed" --version) = "$version" ]]
"$rc" status >/dev/null
mapfile -t service < <("$installed" service-config)
[[ ${#service[@]} = 6 && ${service[2]} = 127.0.0.1:* ]]
state=${service[1]}/state.json
[[ -f $state && -f $cfg ]]
tmp=$(mktemp -d)
restore=0
install_local() {
    local src=$1 pkg=$2
    install -m 0600 "$src/$pkg" "$cache/$pkg.tmp" &&
        mv -f "$cache/$pkg.tmp" "$cache/$pkg" &&
        plugin install "$src/unraid-cli.plg" "${@:3}"
}
cleanup() {
    if ((restore)); then
        if ! install_local "$tmp" "$current" forced >"$tmp/restore.log" 2>&1 || ! "$rc" status >/dev/null; then
            printf 'Original plugin recovery requires the retained directory %s\n' "$tmp" >&2
            return 1
        fi
    fi
    rm -rf -- "$tmp"
}
trap cleanup EXIT
verify_archive() {
    local dir=$1 pkg=$2 digest
    digest=$(sha256sum "$dir/$pkg" | cut -d' ' -f1)
    grep -Fqx "<SHA256>$digest</SHA256>" "$dir/unraid-cli.plg"
    grep -Fqx "<FILE Name=\"/boot/config/plugins/unraid-cli/$pkg\">" "$dir/unraid-cli.plg"
}
verify_archive "$TEST_OLD_PACKAGE_DIR" "$old"
verify_archive "$TEST_PACKAGE_DIR" "$current"
cp -- "$manifest" "$cache/$current" "$tmp/"
verify_archive "$tmp" "$current"
sha256sum "$state" "$cfg" >"$tmp/before"
port=${service[2]##*:}
[[ $port =~ ^[0-9]+$ ]]
restore=1
plugin remove unraid-cli.plg >"$tmp/remove.log" 2>&1
[[ ! -e $installed && ! -e $rc && ! -e /var/log/packages/${current%.txz} ]]
[[ -z $(ss -ltnH "sport = :$port") ]]
sha256sum -c "$tmp/before" >/dev/null
echo 'PASS native uninstall removed the service and listener and preserved the configured state'
install_local "$TEST_OLD_PACKAGE_DIR" "$old" >"$tmp/install.log" 2>&1
[[ $("$installed" --version) = v0.0.0 && -f /var/log/packages/${old%.txz} ]]
"$rc" status >/dev/null
install_local "$TEST_PACKAGE_DIR" "$current" >"$tmp/upgrade.log" 2>&1
[[ $("$installed" --version) = "$version" && -f /var/log/packages/${current%.txz} && ! -e /var/log/packages/${old%.txz} ]]
cmp "$installed" "$TEST_PACKAGE_DIR/unraid-agent"
"$rc" status >/dev/null
echo 'PASS native upgrade replaced the older test package with the candidate'
install_local "$TEST_PACKAGE_DIR" "$current" forced >"$tmp/reinstall.log" 2>&1
"$rc" status >/dev/null
cmp "$installed" "$TEST_PACKAGE_DIR/unraid-agent"
sha256sum -c "$tmp/before" >/dev/null
if grep -Eqi 'tput:|expr: (syntax error|non-integer argument)' "$tmp/upgrade.log" "$tmp/reinstall.log"; then
    echo 'Package tools failed to format non-interactive output' >&2
    exit 1
fi
restore=0
echo 'PASS native reinstall retained the configuration, state and candidate executable'
