#!/bin/bash
# Exercise docker.settings.update on the installed development guest. Hold the
# guest's exclusive emcmd test window throughout, including restoration.
set -Eeuo pipefail
trap 'printf "Docker settings check failed at line %s\n" "$LINENO" >&2' ERR
umask 077
export LC_ALL=C
: "${TEST_AGENT:?candidate Agent required}" "${TEST_CLI:?matching CLI required}"
[[ ${UNRAID_DOCKER_SETTINGS_E2E:-} == 1 && $EUID == 0 && -x $TEST_AGENT && -x $TEST_CLI ]]
grep -qx 'version="7.4.1"' /etc/unraid-version
[[ $(lsblk -dnro SERIAL /dev/nvme0n1 | xargs) == DEVBOOT1 && $(lsblk -dnro SERIAL /dev/sda | xargs) == DEVDATA1 ]]
cfg=/boot/config/docker.cfg
native=/usr/local/sbin/emcmd
[[ -x $native && -S /var/run/emhttpd.socket && $(realpath -e "$cfg") == "$cfg" && -s $cfg ]]
[[ $(findmnt -n -o SOURCE -T "$cfg") == flash/boot ]]
host_docker_stopped() {
    [[ ! -S /var/run/docker.sock ]] || return 1
    local pid root nonce ns
    for pid in $(pgrep -x dockerd || :); do
        root=/proc/$pid/root
        [[ -d $root ]] || continue
        # A separately scheduled Engine fixture has its own PID/mount/network
        # namespaces, private boot marker, daemon socket and verified data root.
        for ns in pid mnt net; do
            [[ $(readlink "/proc/$pid/ns/$ns") != "$(readlink "/proc/1/ns/$ns")" ]] || return 1
        done
        [[ -f $root/run/unraid-cli-private-engine/id && -S $root/run/docker.sock ]] || return 1
        nonce=$(cat "$root/run/unraid-cli-private-engine/id")
        [[ $nonce =~ ^[0-9a-f-]{36}$ && $(cat "$root/boot/private-engine-id") == "$nonce" ]] || return 1
        jq -e --arg n "$nonce" '.["data-root"]==("/var/lib/docker/private-"+$n) and (.labels|index("unraid-cli.private-devlab="+$n))!=null' "$root/etc/docker/daemon.json" >/dev/null || return 1
    done
}
stopped_once() {
    grep -qx 'mdState="STOPPED"' /var/local/emhttp/var.ini &&
    grep -qx 'fsState="Stopped"' /var/local/emhttp/var.ini &&
    [[ $(mdcmd status | awk -F= '$1=="mdState"{print $2}') == STOPPED ]] &&
    host_docker_stopped
}
stopped() {
    # emhttp refreshes var.ini during Apply; a private test daemon may also
    # be starting or exiting. Observe complete, consistent snapshots.
    local n
    for n in {1..30}; do
        if stopped_once; then return 0; fi
        sleep .1
    done
    echo 'Could not confirm stopped array and stopped host Docker service' >&2
    return 1
}
stopped
base=/var/tmp/unraid-cli-build
[[ $(findmnt -n -o SOURCE -T "$base") == flash/cli-test-build ]]
work=$(mktemp -d "$base/docker-settings.XXXXXXXX")
cd "$work"
cp -p -- "$cfg" original.cfg
meta=$(stat -c '%u:%g:%a' original.cfg)
agent= launcher= staged= watcher= recovery=0
cfg_meta() { stat -c '%u:%g:%a' "$cfg"; }
hash_with() { { cat -- "$1"; printf '%s' "$2"; } | sha256sum | cut -d' ' -f1; }

# Restore only the exact trial generation. Checkpoint replacement retains the
# original bytes even when the setting was implicit or originally unquoted.
checkpoint_restore() {
    local expected
    if cmp -s candidate.cfg "$cfg"; then expected=candidate.cfg
    elif cmp -s api-restored.cfg "$cfg"; then expected=api-restored.cfg
    else return 1; fi
    stopped || return 1
    staged=$(mktemp /boot/config/.unraid-cli-docker-restore.XXXXXXXX) || return 1
    cp -p -- original.cfg "$staged" && cmp -s "$expected" "$cfg" && mv -f -- "$staged" "$cfg" || return 1
    staged=
    timeout 40 "$native" cmdStatus=Apply >checkpoint-apply.log 2>&1 &&
    cmp -s original.cfg "$cfg" && [[ $(cfg_meta) == "$meta" ]] && stopped
}
finish() {
    local rc=$?
    trap - ERR EXIT INT TERM HUP
    set +e
    if (( recovery )) && ! cmp -s original.cfg "$cfg"; then
        if ! checkpoint_restore; then
            printf 'Docker settings recovery requires the retained checkpoint %s\n' "$work" >&2
            rc=1
        fi
    fi
    if [[ -n $watcher ]]; then kill "$watcher" 2>/dev/null; wait "$watcher" 2>/dev/null; fi
    [[ -z $agent ]] || kill "$agent" 2>/dev/null
    [[ -z $launcher ]] || wait "$launcher" 2>/dev/null
    rm -rf -- state
    rm -f -- token cert-key.pem agent.log exec.trace agent.pid
    [[ -z $staged ]] || rm -f -- "$staged"
    if (( recovery )) && cmp -s original.cfg "$cfg" && [[ $(cfg_meta) != "$meta" ]]; then
        chown --reference=original.cfg "$cfg" && chmod --reference=original.cfg "$cfg"
        echo 'Docker settings write changed boot configuration metadata' >&2
        rc=1
    fi
    if cmp -s original.cfg "$cfg" && [[ $(cfg_meta) == "$meta" ]]; then
        cd / && rm -rf -- "$work"
    else
        printf 'Original Docker config checkpoint retained at %s\n' "$work" >&2
        rc=1
    fi
    exit "$rc"
}
trap finish EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
trap 'exit 129' HUP

# Use the release's stop fallback of 10 when docker.cfg omits DOCKER_TIMEOUT.
# Compute an independent candidate, preserving every unrelated byte.
make_config() {
    awk -v n="$1" '
      { k=$0; sub(/=.*/, "", k); gsub(/^[[:space:]]+|[[:space:]]+$/, "", k)
        if (index($0,"=") && k=="DOCKER_TIMEOUT") {count++; print "DOCKER_TIMEOUT=\"" n "\""}
        else print }
      END {if(count>1)exit 1; if(!count)print "DOCKER_TIMEOUT=\"" n "\""}
    ' original.cfg
}
initial=$(awk '
    /^[[:space:]]*DOCKER_TIMEOUT[[:space:]]*=/ {
        count++; v=$0; sub(/^[^=]*=/,"",v); gsub(/^[[:space:]]+|[[:space:]]+$/, "", v)
        if(v ~ /^".*"$/)v=substr(v,2,length(v)-2)
    }
    END {if(count>1)exit 1; if(!count || v=="")print "absent";else print v}
' original.cfg)
if [[ $initial == absent ]]; then
    baseline=10
    trial=11
else
    [[ $initial =~ ^[1-9][0-9]{0,3}$ ]]
    trial=$((initial == 9999 ? 9998 : initial+1))
    baseline=$initial
fi
make_config "$baseline" >api-restored.cfg
make_config "$trial" >candidate.cfg
if cmp -s candidate.cfg original.cfg; then exit 1; fi

admin() { "$TEST_AGENT" --state-dir "$work/state" "$@"; }
admin policy set --only-write-domain docker >/dev/null
admin token issue --actions docker.settings.update --targets host --out token >/dev/null
port=19469
[[ -z $(ss -Hlnpt "sport = :$port") ]]
export SSL_CERT_FILE=$work/cert.pem
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj /CN=docker-settings -addext 'subjectAltName=IP:127.0.0.1' -keyout cert-key.pem -out cert.pem >/dev/null 2>&1
args=("$TEST_AGENT" --state-dir "$work/state" --adapters native --listen "127.0.0.1:$port" --tls-cert cert.pem --tls-key cert-key.pem)
traced=0
if command -v strace >/dev/null && strace -qq -e trace=execve -P "$native" -o exec.trace true 2>/dev/null; then
    traced=1
    strace -f -qq -e trace=execve -P "$native" -o exec.trace /bin/bash -c 'echo "$$" >agent.pid; exec "$@"' _ "${args[@]}" >agent.log 2>&1 &
    launcher=$!
    for i in {1..50}; do [[ -s agent.pid ]] && break; kill -0 "$launcher"; sleep .1; done
    agent=$(cat agent.pid)
else
    "${args[@]}" >agent.log 2>&1 & agent=$!; launcher=$agent
fi
for i in {1..90}; do ss -Hlnpt "sport = :$port" | grep -Fq "pid=$agent," && break; kill -0 "$agent"; sleep .1; done
ss -Hlnpt "sport = :$port" | grep -Fq "pid=$agent,"
cli() { "$TEST_CLI" --json --server "https://127.0.0.1:$port" --token-file token "$@"; }
action=docker.settings.update
input() { jq -cn --argjson value "$1" '{target:"host",stop_timeout:$value}'; }
plan() {
    cli plan "$action" --input "$(input "$1")" >plan.json
    jq -er --arg hash "$(hash_with "$2" ':no:Stopped')" --arg action "$action" '
        select(.action==$action and .targets==["host"] and .versions.host==$hash) | .id | select(length>0)
    ' plan.json
}
apply_timeout() {
    local value=$1 before=$2 after=$3 prefix=$4 plan_id
    stopped && cmp -s "$before" "$cfg" && [[ $(cfg_meta) == "$meta" ]] || return 1
    plan_id=$(plan "$value" "$before") || return 1
    # Observe the unmodified release helper opening during this dispatch.
    # Its shipped PHP entrypoint posts the native Apply to emhttpd.socket.
    if (( ! traced )); then
        : >"$prefix.watch"
        inotifywait -t 45 -e open --format '%e' "$(realpath "$native")" >"$prefix.event" 2>"$prefix.watch" & watcher=$!
        for i in {1..80}; do grep -Fq 'Watches established.' "$prefix.watch" && break; kill -0 "$watcher" || return 1; sleep .025; done
        grep -Fq 'Watches established.' "$prefix.watch" || return 1
    fi
    cli call "$action" --apply --plan "$plan_id" --input "$(input "$value")" >"$prefix.json" 2>"$prefix.request" || return 1
    if (( ! traced )); then
        wait "$watcher" || return 1
        watcher=
        grep -qx OPEN "$prefix.event" || return 1
        printf 'Observed installed emcmd script open while Agent applied %s seconds\n' "$value"
    fi
    jq -e --arg hash "$(hash_with "$after" ':no')" --arg action "$action" --arg req "$(cat "$prefix.request")" '
        .action==$action and .status=="succeeded" and .targets==["host"] and .request_id==$req and
        (.results|length)==1 and .results[0].target=="host" and .results[0].status=="succeeded" and .results[0].evidence.ref==$hash
    ' "$prefix.json" >/dev/null || return 1
    cmp -s "$after" "$cfg" && [[ $(cfg_meta) == "$meta" ]] && stopped
}
recovery=1
apply_timeout "$trial" original.cfg candidate.cfg changed
printf 'PASS real Docker stop timeout %s -> %s; full config and receipt hash matched, dockerd and array stayed stopped\n' "$initial" "$trial"
apply_timeout "$baseline" candidate.cfg api-restored.cfg restored
printf 'PASS Agent restored effective timeout to %s seconds and verified the stopped service\n' "$baseline"
expected_calls=2
if ! cmp -s original.cfg api-restored.cfg; then checkpoint_restore; fi
original_restored() { cmp -s original.cfg "$cfg" && [[ $(cfg_meta) == "$meta" ]] && stopped; }
original_restored
plan "$trial" original.cfg >/dev/null
cli run lookup "$(cat changed.request)" >lookup.json
cli call "$action" --apply --request-id "$(cat changed.request)" --input "$(input "$trial")" >replayed.json 2>replayed.request
cmp -s changed.request replayed.request
for receipt in lookup.json replayed.json; do jq -en --slurpfile a changed.json --slurpfile b "$receipt" '$a==$b' >/dev/null; done
original_restored
if (( traced )); then
    count=$(grep -E -c 'execve\("/usr/local/sbin/emcmd", \["/usr/local/sbin/emcmd", "cmdStatus=Apply"\].*= 0$' exec.trace || true)
    [[ $count == "$expected_calls" ]]
    printf 'Observed %s native emcmd Apply executions by the Agent\n' "$count"
fi
printf 'PASS original config SHA-256 %s, owner/group/mode %s; stopped state, restored preflight and idempotent replay verified\n' "$(sha256sum "$cfg" | cut -d' ' -f1)" "$meta"
echo DOCKER_SETTINGS_STOPPED_ACCEPTANCE_PASS
