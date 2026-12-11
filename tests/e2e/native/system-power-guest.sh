# Invoked through the dedicated SSH helper by system-power.py.
set -euo pipefail
umask 077
verb=$1
nonce=$2
shift 2
[[ $nonce =~ ^[a-f0-9]{32}$ ]]
if [[ $verb == boot-ready ]] && ! mountpoint -q /boot; then exit 75; fi
grep -qx 'version="7.4.1"' /etc/unraid-version
grep -q -- '-Unraid$' /proc/sys/kernel/osrelease
serials=$(lsblk -dn -o SERIAL)
grep -qx DEVBOOT1 <<<"$serials"
grep -qx DEVDATA1 <<<"$serials"

# The installed guest's persistent boot dataset is on the virtual NVMe. Verify
# its physical backing before creating, updating or deleting any test file.
[[ $(findmnt -n -o SOURCE,FSTYPE -T /boot | xargs) == 'flash/boot zfs' ]]
mapfile -t leaves < <(zpool status -LP flash | awk '$1 ~ /^\/dev\// {print $1}')
[[ ${#leaves[@]} == 1 && -b ${leaves[0]} ]]
backing=$(lsblk -snro TYPE,SERIAL,TRAN "${leaves[0]}" | awk '$1=="disk" {print $2,$3}')
[[ $backing == 'DEVBOOT1 nvme' ]]

dir="/boot/.unraid-cli-power-$nonce"
if [[ $verb == init && ! -e $dir ]]; then
    grep -Fxq 'fsState="Stopped"' /var/local/emhttp/var.ini
    grep -Fxq 'mdState="STOPPED"' /var/local/emhttp/var.ini
    mkdir -m 0700 -- "$dir"
    printf '%s\n' "$nonce" > "$dir/owner"
fi
[[ -d $dir && ! -L $dir && $(stat -c '%a:%u' "$dir") == 700:0 ]]
[[ -f $dir/owner && ! -L $dir/owner && $(cat "$dir/owner") == "$nonce" ]]
cd "$dir"
status() {
    grep -Fxq 'fsState="Stopped"' /var/local/emhttp/var.ini &&
        grep -Fxq 'mdState="STOPPED"' /var/local/emhttp/var.ini
}
owns_process() {
    [[ -f agent.pid ]] && [[ $(cat agent.pid) =~ ^[1-9][0-9]*$ ]] &&
        [[ $(readlink "/proc/$(cat agent.pid)/exe" 2>/dev/null) == "$dir/agent" ]]
}
listener() { ss -Hlnpt sport = :19445; }
ready() {
    owns_process && listener | grep -F '127.0.0.1:19445' | grep -qF "pid=$(cat agent.pid),"
}
start_agent() {
    if ! ready; then
        [[ -z $(listener) ]] && ! owns_process || { echo 'private port or PID already active' >&2; exit 1; }
        [[ ! -e /boot/config/plugins/unraid-cli/recovery/management/active ]]
        nohup "$dir/agent" --adapters native --state-dir "$dir/state" --listen 127.0.0.1:19445 \
            --tls-cert "$dir/cert.pem" --tls-key "$dir/key.pem" </dev/null >>"$dir/agent.log" 2>&1 &
        echo "$!" >agent.pid
        for _ in {1..100}; do ready && break; sleep .1; done
        ready
    fi
}
cli() {
    SSL_CERT_FILE="$dir/cert.pem" "$dir/cli" --server https://127.0.0.1:19445 --json --token-file "$dir/operator" "$@"
}
case $verb in
init) status; cat /proc/sys/kernel/random/boot_id ;;
install)
    status
    [[ $# == 2 && $1 =~ ^[a-f0-9]{64}$ && $2 =~ ^[a-f0-9]{64}$ ]]
    if [[ ! -f installed ]]; then
        stage=$(mktemp -d "$dir/upload.XXXXXXXX")
        trap 'rm -rf -- "$stage"' EXIT
        # The archive is generated locally with exactly these two member names.
        tar xfz - -C "$stage" agent cli
        printf '%s  %s\n' "$1" "$stage/agent" "$2" "$stage/cli" | sha256sum --check --status
        chmod 700 "$stage/agent" "$stage/cli"
        mv "$stage/agent" "$stage/cli" "$dir/"
        printf '%s\n%s\n' "$1" "$2" >installed
    else
        # Consume the stream to allow a retry after a lost SSH response.
        cat >/dev/null
    fi
    printf '%s  agent\n%s  cli\n' "$1" "$2" | sha256sum --check --status
    if [[ ! -f operator ]]; then
        ./agent --state-dir "$dir/state" policy set --only-write-domain system >/dev/null
        ./agent --state-dir "$dir/state" token issue --out "$dir/operator" --label power-acceptance \
            --actions system.reboot,system.shutdown --targets host >/dev/null
    fi
    [[ $(stat -c %a operator) == 600 ]]
    if [[ ! -f cert.pem || ! -f key.pem ]]; then
        openssl req -x509 -nodes -newkey rsa:2048 -days 30 -keyout key.pem -out cert.pem \
            -subj /CN=localhost -addext subjectAltName=IP:127.0.0.1 >/dev/null 2>&1
    fi
    [[ $(stat -c %a key.pem) == 600 ]]
    start_agent
    cli info >/dev/null
    ;;
boot-ready)
    if ! status; then exit 75; fi
    cat /proc/sys/kernel/random/boot_id
    ;;
boot) cat /proc/sys/kernel/random/boot_id ;;
resume) status; start_agent; cli info >/dev/null; cat /proc/sys/kernel/random/boot_id ;;
clock|clock-restore)
    [[ $# == 1 && $(cat /proc/sys/kernel/random/boot_id) == "$1" ]]
    status
    ready
    if [[ ! -f clock-operator ]]; then
        ./agent --state-dir "$dir/state" token issue --out "$dir/clock-operator" --label clock-acceptance \
            --actions system.time.set,system.time.settings.update --targets host >/dev/null
    fi
    [[ $(stat -c %a clock-operator) == 600 ]]
    # Source the coordinator's clock phase only after this guest's identity,
    # persistent volume and exclusive Agent process have been established.
    source /dev/stdin
    ;;
plan|apply)
    action=$1
    prior=$2
    [[ $action == reboot || $action == shutdown ]]
    [[ $(cat /proc/sys/kernel/random/boot_id) == "$prior" ]]
    status
    ready
    input=$(printf '{"confirm":"%s"}' "$action")
    if [[ $verb == plan ]]; then
        cli plan "system.$action" --input "$input"
    else
        [[ $# == 4 && $3 =~ ^[a-f0-9-]{36}$ && $4 =~ ^[a-f0-9-]{36}$ ]]
        cli call "system.$action" --input "$input" --apply --plan "$3" --request-id "$4"
    fi
    ;;
lookup)
    [[ $# == 1 && $1 =~ ^([a-f0-9-]{36}|[a-f0-9]{64})$ ]]
    ready
    cli run lookup "$1"
    ;;
cleanup)
    if owns_process; then
        kill -TERM "$(cat agent.pid)"
        for _ in {1..50}; do owns_process || break; sleep .1; done
        if owns_process; then exit 1; fi
    fi
    [[ -z $(listener) ]]
    cd /
    rm -rf -- "$dir"
    [[ ! -e $dir ]]
    ;;
*) exit 2 ;;
esac
