#!/bin/bash
# Run only on the designated installed guest. Supply one absolute directory
# containing unraid-agent, unraid-cli, live.test, native.test and fixture-root.tar.
set -euo pipefail
umask 077
trap 'echo "private Engine setup failed at line $LINENO" >&2' ERR
self=$(readlink -f "$0")
bundle=$(readlink -f "${1:?guest bundle directory required}")
mode=${2:-outer}
[[ $EUID == 0 && $bundle == /tmp/unraid-engine-* ]]
[[ $(cat /etc/unraid-version) == 'version="7.4.1"' && $(uname -r) == '6.18.64-Unraid' ]]
[[ $(lsblk -ndo SERIAL /dev/nvme0n1 | xargs) == DEVBOOT1 && $(lsblk -ndo SERIAL /dev/sda | xargs) == DEVDATA1 ]]
for file in unraid-agent unraid-cli live.test native.test; do [[ -x "$bundle/$file" ]]; done
[[ -s $bundle/fixture-root.tar && -x /usr/bin/dockerd && -x /usr/bin/docker ]]
if [[ $mode == outer ]]; then
    work=$(mktemp -d /tmp/unraid-engine-ns.XXXXXXXX)
    export work
    nonce=$(cat /proc/sys/kernel/random/uuid)
    export nonce
    cg=/sys/fs/cgroup/unraid-engine-"$nonce"
    export cg
    mkdir "$cg"
    enabled=()
    for ns in mnt net pid cgroup uts; do readlink /proc/self/ns/"$ns" >"$work/$ns"; done
    cleanup() {
        # Limit all cgroup and temporary-file removal to this invocation.
        if [[ -e $cg/cgroup.kill ]]; then echo 1 >"$cg/cgroup.kill"; fi
        for ((i=0;i<20;i++)); do
            find "$cg" -depth -type d -exec rmdir {} \; 2>/dev/null || true
            [[ -d $cg ]] || break
            sleep .2
        done
        for ctrl in "${enabled[@]}"; do echo "-$ctrl" >/sys/fs/cgroup/cgroup.subtree_control; done
        rm -rf -- "$work"
    }
    trap cleanup EXIT
    current=" $(cat /sys/fs/cgroup/cgroup.subtree_control) "
    for ctrl in cpuset cpu io memory pids; do
        if [[ $current != *" $ctrl "* ]]; then
            echo "+$ctrl" >/sys/fs/cgroup/cgroup.subtree_control
            enabled+=("$ctrl")
        fi
    done
    (
        echo "$BASHPID" >"$cg/cgroup.procs"
        exec unshare --cgroup -- "$self" "$bundle" delegated
    )
    exit
fi
[[ $nonce =~ ^[0-9a-f-]{36}$ && $cg == /sys/fs/cgroup/unraid-engine-"$nonce" && $work == /tmp/unraid-engine-ns.* ]]
if [[ $mode == delegated ]]; then
    mkdir "$cg/launcher"
    echo "$BASHPID" >"$cg/launcher/cgroup.procs"
    echo '+cpuset +cpu +io +memory +pids' >"$cg/cgroup.subtree_control"
    exec unshare --mount --propagation private --net --pid --fork --kill-child --mount-proc --uts -- "$self" "$bundle" isolated
fi
[[ $mode == isolated ]]
for ns in mnt net pid cgroup uts; do [[ $(readlink /proc/self/ns/"$ns") != "$(cat "$work/$ns")" ]]; done
ip link set lo up
ip -o link show up | awk -F': ' '$2=="lo"{lo++} $2!="lo"{other++} END{exit !(lo==1 && !other)}'
hostname unraid-private-engine
r=$work/root
mkdir "$r"
mount -t tmpfs -o mode=0755 tmpfs "$r"
(umask 022; mkdir -p "$r"/{release-bin,bin,sbin,lib,lib64,usr,dev,proc,sys,run,tmp,root,etc/docker,boot/config/plugins/dockerMan/templates-user,var/lib/docker,var/local/emhttp,tests})
mkdir -p "$r/run/user/0"
chmod 0700 "$r/root" "$r/run/user/0"
chmod 1777 "$r/tmp"
for src in /bin /sbin /lib /lib64 /usr; do
    dst=$r$src; [[ $src != /bin ]] || dst=$r/release-bin
    mount --bind "$src" "$dst"
    mount -o remount,bind,ro "$dst"
done
for path in /bin/*; do ln -s "/release-bin/${path##*/}" "$r/bin/${path##*/}"; done
[[ -e $r/bin/docker ]] || ln -s /usr/bin/docker "$r/bin/docker"
for path in passwd group nsswitch.conf ld.so.cache unraid-version os-release; do
    [[ ! -f /etc/$path ]] || cp -L -- "/etc/$path" "$r/etc/$path"
done
printf '127.0.0.1 localhost unraid-private-engine\n' >"$r/etc/hosts"
: >"$r/etc/resolv.conf"
ln -s /run "$r/var/run"
mount -t proc proc "$r/proc"
mount -t sysfs -o ro sysfs "$r/sys"
mount -t cgroup2 cgroup2 "$r/sys/fs/cgroup"
[[ $(findmnt -n -o FSROOT --target "$r/sys/fs/cgroup") == */unraid-engine-"$nonce" || $(cat "$r/sys/fs/cgroup/cgroup.procs") == "" ]]
[[ -d $r/sys/fs/cgroup/launcher && ! -d $r/sys/fs/cgroup/unraid-engine-"$nonce" ]]
mount -t tmpfs -o mode=0755 tmpfs "$r/dev"
for dev in null zero full tty random urandom; do touch "$r/dev/$dev"; mount --bind "/dev/$dev" "$r/dev/$dev"; done
mkdir -p "$r/dev"/{pts,shm}
mount -t devpts -o newinstance,ptmxmode=0666,mode=0620 devpts "$r/dev/pts"
ln -s pts/ptmx "$r/dev/ptmx"
ln -s /proc/self/fd "$r/dev/fd"
mount -t tmpfs -o mode=1777 tmpfs "$r/dev/shm"
mount --bind "$bundle" "$r/tests"
mount -o remount,bind,ro "$r/tests"
ln -s /tests/fixture-root.tar "$r/fixture-root.tar"
proof=$r/run/unraid-cli-private-engine
mkdir "$proof"
printf '%s\n' "$nonce" >"$proof/id"
printf '%s\n' "$nonce" >"$proof/root-id"
cp "$proof/root-id" "$r/boot/private-engine-id"
for ns in mnt net pid cgroup uts; do cp "$work/$ns" "$proof/$ns"; done
cat >"$r/etc/docker/daemon.json" <<DAEMON
{"data-root":"/var/lib/docker/private-$nonce","storage-driver":"vfs","features":{"containerd-snapshotter":false},"iptables":false,"ip6tables":false,"ip-forward":false,"ip-masq":false,"exec-opts":["native.cgroupdriver=cgroupfs"],"labels":["unraid-cli.private-devlab=$nonce"]}
DAEMON
# An authorization regression must not reach the guest array. Keep the native
# executable capability visible, count any invocation, and fail the test.
mkdir -p "$r/guard"
cat >"$r/guard/array-write" <<'ARRAY'
#!/bin/sh
echo attempted >>/run/unraid-cli-private-engine/array-write-attempts
exit 126
ARRAY
chmod 0755 "$r/guard/array-write"
for tool in /usr/local/sbin/emcmd /usr/local/sbin/mdcmd; do
    [[ ! -e $tool ]] || mount --bind "$r/guard/array-write" "$r$(readlink -f "$tool")"
done
# Give dockerd and OCI helpers a real namespace root. Their nested setns
# operations must see the same root as PID 1.
# The release boots from rootfs, which cannot be the old root of pivot_root.
# Move the prepared mount over / in this private namespace and replace PID 1.
cd "$r"
mount --move . /
exec chroot . /bin/bash -s -- "$nonce" <<'INSIDE'
set -euo pipefail
trap 'echo "private Engine test setup failed at line $LINENO" >&2' ERR
nonce=$1
unset XDG_RUNTIME_DIR SSH_AUTH_SOCK DOCKER_HOST DOCKER_CONTEXT DOCKER_CONFIG
export PATH=/tests:/bin:/sbin:/usr/bin:/usr/sbin:/usr/local/bin:/usr/local/sbin HOME=/root TMPDIR=/tmp LC_ALL=C
proof=/run/unraid-cli-private-engine
[[ $$ == 1 && / -ef /proc/1/root && / -ef /proc/self/root ]]
[[ $(findmnt -rn -o FSTYPE --target /) == tmpfs && -e /boot/private-engine-id ]]
dockerd --host=unix:///var/run/docker.sock --config-file=/etc/docker/daemon.json > /tmp/private-dockerd.log 2>&1 &
pid=$!
trap 'kill "$pid" 2>/dev/null || true; wait "$pid" 2>/dev/null || true' EXIT
echo "$pid" >"$proof/dockerd.pid"
ready=
for ((i=0;i<150;i++));do
    if docker info >/dev/null 2>&1; then ready=1;break; fi
    if ! kill -0 "$pid" 2>/dev/null; then break; fi
    sleep .2
done
if [[ -z $ready ]]; then tail -12 /tmp/private-dockerd.log >&2; exit 1; fi
[[ $(docker info --format '{{.DockerRootDir}}') == /var/lib/docker/private-"$nonce" ]]
docker version --format 'Private Engine {{.Server.Version}} API {{.Server.APIVersion}}'
[[ -z $(docker ps -aq) ]]
# The built-in bridge and the custom fixture bridges share only this private
# network namespace. Check both the Engine record and its Linux interface.
[[ $(docker network inspect bridge --format '{{index .Options "com.docker.network.bridge.name"}}') == docker0 ]]
[[ -d /sys/class/net/docker0/bridge ]]
docker import /fixture-root.tar cli-test-image:local >/dev/null
case "${UNRAID_ENGINE_SUITE:-all}" in
    all|readme)
        /bin/bash /tests/readme-quickstart.sh /tests
        [[ ! -s $proof/array-write-attempts ]]
        echo 'INSTALLED_PRIVATE_ENGINE_README_PASS'
        [[ ${UNRAID_ENGINE_SUITE:-all} != readme ]] || exit 0
        ;;
    ca)
        /bin/bash /tests/software-ca-container.sh
        [[ ! -s $proof/array-write-attempts ]]
        echo 'INSTALLED_PRIVATE_ENGINE_CA_PASS'
        exit 0
        ;;
    docker|catalog|ipv6|a4-response) ;;
    *) echo 'UNRAID_ENGINE_SUITE must be all, docker, ipv6, a4-response, catalog, ca or readme' >&2; exit 2 ;;
esac
label=com.unraid-cli.acceptance=docker
docker volume create --label "$label" cli-fixture-keep >/dev/null
docker run --pull=never --network=none --label "$label" --name codex-cli-target --cpuset-cpus 0-1 --mount type=volume,source=cli-fixture-keep,target=/stored -d cli-test-image:local /fixture >/dev/null
docker run --pull=never --network=none --label "$label" --name codex-cli-sibling -d cli-test-image:local /fixture >/dev/null
# This helper exists in the test image only. Verify non-root OCI exec can
# locate it by its absolute in-container path before using the gateway.
probe=""
if probe=$(docker exec --user 65534:65534 codex-cli-target /usr/bin/fixture-check nonzero 2>&1); then
    echo 'Unexpected success from fixture-check' >&2
    exit 1
else
    status=$?
fi
[[ $status == 7 && $probe == 'fixture exit seven' ]]
if [[ ${UNRAID_ENGINE_SUITE:-all} == a4-response ]]; then
    /tests/live.test -test.v -test.timeout=3m -test.run '^TestDockerAcceptedWriteLostResponse$' | tee "$proof/a4-response.log"
    for scenario in inspect_available inspect_unavailable; do
        grep -Fq -- "--- PASS: TestDockerAcceptedWriteLostResponse/$scenario (" "$proof/a4-response.log"
    done
    [[ ! -s $proof/array-write-attempts ]]
    echo 'INSTALLED_PRIVATE_ENGINE_A4_RESPONSE_PASS'
    exit 0
fi
if [[ ${UNRAID_ENGINE_SUITE:-all} == catalog ]]; then
    /tests/live.test -test.v -test.timeout=2m -test.run '^TestDockerLiveProcessTLS$/^dockerman$/^catalog$'
    [[ ! -s $proof/array-write-attempts ]]
    echo 'INSTALLED_PRIVATE_ENGINE_CATALOG_PASS'
    exit 0
fi
if [[ ${UNRAID_ENGINE_SUITE:-all} == ipv6 ]]; then
    networks=$(docker network ls --no-trunc --format '{{.ID}} {{.Name}}' | sort)
    /tests/live.test -test.v -test.timeout=4m -test.run '^TestDockerLiveProcessTLS$/^(networks|image_update_networks)$/^dual_stack$' | tee "$proof/ipv6.log"
    for workflow in networks image_update_networks; do
        grep -Fq -- "--- PASS: TestDockerLiveProcessTLS/$workflow/dual_stack (" "$proof/ipv6.log"
    done
    [[ $(docker network ls --no-trunc --format '{{.ID}} {{.Name}}' | sort) == "$networks" ]]
    [[ ! -s $proof/array-write-attempts ]]
    echo 'INSTALLED_PRIVATE_ENGINE_IPV6_PASS'
    exit 0
fi
export UNRAID_CLI_A3_WAIT_EXPIRY=1
/tests/live.test -test.v -test.timeout=16m -test.run '^TestDockerLiveProcessTLS$'
[[ ! -s $proof/array-write-attempts ]]
echo 'INSTALLED_PRIVATE_ENGINE_ACCEPTANCE_PASS'
INSIDE
