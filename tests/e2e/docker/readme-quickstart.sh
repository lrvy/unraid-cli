#!/bin/bash
# Run inside the installed-private.sh guest namespace after its local image import.
set -euo pipefail
umask 077
bundle=$(readlink -f "${1:?supply the private bundle with both READMEs and binaries}")
proof=/run/unraid-cli-private-engine
nonce=$(cat "$proof/id")
[[ $nonce =~ ^[0-9a-f-]{36}$ && $(cat /boot/private-engine-id) == "$nonce" ]]
[[ $(cat /etc/unraid-version) == 'version="7.4.1"' ]]
for ns in mnt net pid cgroup uts; do
    [[ $(readlink "/proc/self/ns/$ns") != "$(cat "$proof/$ns")" ]]
done
unset DOCKER_HOST DOCKER_CONTEXT DOCKER_CONFIG
[[ $(docker info --format '{{.DockerRootDir}}') == "/var/lib/docker/private-$nonce" ]]
[[ $(docker info --format '{{json .Labels}}' | jq -r --arg n "$nonce" 'index("unraid-cli.private-devlab="+$n) != null') == true ]]
export UNRAID_BIN_DIR=$bundle QUICKSTART_PORT=19449
[[ -z $(ss -lntH "sport = :$QUICKSTART_PORT") ]]
root=$(mktemp -d)
fixture=
cleanup_test() {
    if [[ -n $fixture && $(docker inspect --format '{{index .Config.Labels "com.unraid-cli.readme"}}' "$fixture") == "$nonce" ]]; then
        docker rm -f "$fixture" >/dev/null
    fi
    rm -rf -- "$root"
}
trap cleanup_test EXIT
uuid='^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$'
assert_no_secret() {
    local token
    for token in "$lab/"*.token; do
        [[ -s $token && $(stat -c %a "$token") == 600 ]]
        if grep -qFf "$token" "$case_dir/"*.out "$case_dir/"*.err; then return 1; fi
    done
}
for file in README.md README.zh-CN.md; do
    case_dir=$root/$file
    mkdir "$case_dir"
    awk -v dir="$case_dir" '
        /^## (Quick start|快速开始)$/ { section=1; next }
        section && /^## / { exit }
        section && /^```bash$/ { block++; open=1; next }
        section && /^```$/ { open=0; next }
        open { print > (dir "/" block ".sh") }
        END { if (!section || open || block != 6) exit 1 }
    ' "$bundle/$file"
    export QUICKSTART_CONTAINER=a8-$(cat /proc/sys/kernel/random/uuid)
    fixture=$(docker run --pull=never --network=none --name "$QUICKSTART_CONTAINER" \
        --label "com.unraid-cli.readme=$nonce" -d cli-test-image:local /fixture)
    [[ $fixture =~ ^[0-9a-f]{64}$ ]]
    started=$(docker inspect --format '{{.State.StartedAt}}' "$fixture")
    (
        # Source the published commands in a single Bash, exactly as a reader does.
        trap 'printf "A8 check failed for %s at %s:%d\n" "$file" "${BASH_SOURCE[0]##*/}" "$LINENO" >&2' ERR
        source "$case_dir/1.sh" >"$case_dir/1.out" 2>"$case_dir/1.err"
        echo "$lab" >"$case_dir/lab-path"
        [[ ! -s $case_dir/1.out && ! -s $case_dir/1.err ]]
        # The temporary certificate must actually be needed.
        if env -u SSL_CERT_FILE "$bin/unraid-cli" --server "$agent" --token-file "$lab/reader.token" info >"$case_dir/tls.out" 2>"$case_dir/tls.err"; then exit 1; fi
        [[ ! -s $case_dir/tls.out ]]
        grep -q 'TLS' "$case_dir/tls.err"
        before=$(date +%s)
        source "$case_dir/2.sh" >"$case_dir/2.out" 2>"$case_dir/2.err"
        after=$(date +%s)
        [[ ! -s $case_dir/2.err ]]
        jq -se 'length==3 and .[0].api=="v2" and .[1].workflows==["system.time"] and (.[2].time|type)=="string"' "$case_dir/2.out" >/dev/null
        stamp=$(date -d "$(jq -sr '.[2].time' "$case_dir/2.out")" +%s)
        (( before <= stamp && stamp <= after ))
        wrong=$(jq -cn --arg id "$fixture" '{target:$id}')
        if client "$lab/reader.token" call docker.lifecycle.stop --apply --input "$wrong" >"$case_dir/denied.out" 2>"$case_dir/denied.err"; then exit 1; fi
        [[ ! -s $case_dir/denied.out && $(cat "$case_dir/denied.err") == 'unknown or unauthorized action' ]]
        [[ $(docker inspect --format '{{.State.Running}}' "$fixture") == true ]]
        source "$case_dir/3.sh" >"$case_dir/3.out" 2>"$case_dir/3.err"
        [[ $id == "$fixture" && ! -s $case_dir/3.err ]]
        [[ $(wc -l <"$lab/request.id") -eq 1 && $(cat "$lab/request.id") =~ $uuid ]]
        jq -se --arg id "$fixture" --arg start "$started" --arg req "$(cat "$lab/request.id")" '
          length==2 and .[0].id==$id and .[0].state=="running" and .[0].started_at==$start
          and (.[1] | .action=="docker.lifecycle.stop" and .request_id==$req and .status=="succeeded"
          and .targets==[$id] and (.results|length)==1 and .results[0].evidence.id==$id and .results[0].evidence.state=="exited")' "$case_dir/3.out" >/dev/null
        [[ $(docker inspect --format '{{.State.Status}}' "$fixture") == exited ]]
        source "$case_dir/4.sh" >"$case_dir/4.out" 2>"$case_dir/4.err"
        [[ ! -s $case_dir/4.err ]]
        cmp "$lab/request.id" "$lab/replay.id"
        jq -se --slurpfile original "$case_dir/3.out" 'length==2 and all(.[]; . == $original[1])' "$case_dir/4.out" >/dev/null
        runs=("$lab"/state/runs/*.json)
        [[ ${#runs[@]} == 1 && -s ${runs[0]} ]]
        [[ $(docker events --since "$started" --until "$(date -u +%Y-%m-%dT%H:%M:%S.%NZ)" --filter "container=$fixture" --filter event=stop --format '{{.Actor.ID}}') == "$fixture" ]]
        source "$case_dir/5.sh" >"$case_dir/5.out" 2>"$case_dir/5.err"
        [[ ! -s $case_dir/5.out && ! -s $case_dir/5.err ]]
        for token in "$lab"/{reader,operator}.token; do
            if client "$token" info >"$case_dir/revoked.out" 2>"$case_dir/revoked.err"; then exit 1; fi
            [[ ! -s $case_dir/revoked.out && $(cat "$case_dir/revoked.err") == 'agent returned HTTP 401' ]]
        done
        admin policy get | jq -e '.mode=="read_only"' >/dev/null
        assert_no_secret
        source "$case_dir/6.sh"
    )
    [[ ! -e $(cat "$case_dir/lab-path") && -z $(ss -lntH "sport = :$QUICKSTART_PORT") ]]
    docker rm "$fixture" >/dev/null
    fixture=
    echo "PASS $file six literal blocks, TLS trust, scoped clock, JSON, one Engine stop, UUID replay and revocation"
done
echo README_QUICKSTART_ACCEPTANCE_PASS
