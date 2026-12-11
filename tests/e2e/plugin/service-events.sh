#!/bin/bash
# Exercise the installed event scripts with private mounts, PID and network
# namespaces. TEST_RC may point to a staged service script for regression runs.
set -euo pipefail
umask 077
: "${TEST_BOOT_DISK:?}" "${TEST_BOOT_SERIAL:?}"
[[ -b $TEST_BOOT_DISK && $(lsblk -ndo SERIAL "$TEST_BOOT_DISK" | xargs) = "$TEST_BOOT_SERIAL" ]]
grep -qx 'version="7.4.1"' /etc/unraid-version
if [[ $# = 0 ]]; then
    exec unshare --mount --propagation private --net --pid --fork --mount-proc /bin/bash "$0" --inside
fi
[[ $# = 1 && $1 = --inside && $$ = 1 ]]
[[ $(findmnt -no PROPAGATION --target /boot/config/plugins) = private ]]
ip link set lo up
rc=/etc/rc.d/rc.unraid-cli
if [[ -n ${TEST_RC:-} ]]; then mount --bind "$TEST_RC" "$rc"; fi
for path in /var/run /var/log /mnt /boot/config/plugins; do
    mount -t tmpfs -o mode=0755 tmpfs "$path"
done
root=$(mktemp -d)
trap 'rm -rf -- "$root"' EXIT
plugin=/boot/config/plugins/unraid-cli
mkdir -p "$plugin" /mnt/user
cfg=$plugin/unraid-cli.cfg
cat >"$cfg" <<'CONFIG'
SERVICE="enable"
STATE_DIR="/mnt/user/appdata/unraid-cli/state"
LISTEN="127.0.0.1:19454"
TLS_CERT=""
TLS_KEY=""
UNRAID_GRAPHQL_API_KEY_FILE=""
CONFIG
events=/usr/local/emhttp/plugins/unraid-cli/event
pidfile=/var/run/unraid-cli.pid
instance=/var/run/unraid-cli.instance
state=/mnt/user/appdata/unraid-cli/state/state.json
"$events/started/unraid-cli"
[[ ! -e $state && ! -e $pidfile ]]
mount -t tmpfs -o mode=0755 tmpfs /mnt/user
"$events/started/unraid-cli"
"$rc" status >/dev/null
pid=$(cat "$pidfile")
[[ -s $state && $(cut -d' ' -f1 "$instance") = "$pid" ]]
"$rc" start
[[ $(cat "$pidfile") = "$pid" ]]
"$events/stopping_svcs/unraid-cli"
[[ ! -e $pidfile && ! -e $instance && ! -e /proc/$pid && -s $state ]]
echo 'PASS start waited for shared storage, repeated events kept one process and array stop retained state'

# A different Agent can receive a former PID. A stale tick or an unrelated
# previous-format numeric record must never authorize terminating that Agent.
agent=/usr/local/sbin/unraid-agent
"$agent" --state-dir "$root/other" --listen 127.0.0.1:19455 >"$root/other.log" 2>&1 &
other=$!
for ((i=0; i<50; i++)); do
    [[ $(ss -lntpH 'sport = :19455') == *"pid=$other,"* ]] && break
    sleep 0.1
done
[[ $(ss -lntpH 'sport = :19455') == *"pid=$other,"* ]]
printf '%s\n' "$other" >"$pidfile"
printf '%s 0\n' "$other" >"$instance"
if "$rc" status >/dev/null; then exit 1; fi
"$rc" stop
kill -0 "$other"
printf '%s\n' "$other" >"$pidfile"
"$rc" stop
kill -0 "$other"
kill "$other"; wait "$other" || true
"$rc" start
# Simulate the previous numeric pidfile format during package upgrade.
rm -- "$instance"
"$rc" stop
[[ ! -e $pidfile && -z $(ss -lntH 'sport = :19454') ]]
echo 'PASS stale or unrelated Agent PIDs survived stop, and a managed legacy service stopped'
