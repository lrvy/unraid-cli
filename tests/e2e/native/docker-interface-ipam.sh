#!/bin/bash
# Run on the designated installed 7.4.1 development VM with TEST_AGENT, TEST_CLI
# and UNRAID_DOCKER_INTERFACE_IPAM_E2E=1. Runtime files, Engine and interfaces
# live in a private root and namespaces. No array or physical device is exposed.
set +x
set -Eeuo pipefail
umask 077
export LC_ALL=C
stage=identity
trap 'printf "FAIL Docker IPAM acceptance at %s, line %s\n" "$stage" "$LINENO" >&2' ERR
[[ ${UNRAID_DOCKER_INTERFACE_IPAM_E2E:-} == 1 && $EUID == 0 ]]

isolated_links() {
    # The release kernel may instantiate its dormant fallback tunnels in every
    # new network namespace. Prove that there is no physical or active link.
    ip -d -j link show | jq -e '
        any(.[]; .ifname=="lo") and all(.[];
          (.flags|index("UP"))==null and (.ifname=="lo" or
          (.linkinfo.info_kind|IN("ipip","sit","ip6tnl","gre","gretap","erspan","ip6gre","ip6gretap","vti","vti6"))))
    ' >/dev/null
}

if [[ $# == 0 ]]; then
    : "${TEST_AGENT:?candidate agent required}" "${TEST_CLI:?matching CLI required}"
    [[ -x $TEST_AGENT && -x $TEST_CLI && $(uname -r) == 6.18.64-Unraid ]]
    grep -qx 'version="7.4.1"' /etc/unraid-version
    for serial in DEVBOOT1 DEVDATA1; do
        lsblk -ndo SERIAL | awk -v s="$serial" '$1==s{n++}END{exit !(n==1)}'
    done
    grep -Eq '^mdState="?STOPPED"?$' /var/local/emhttp/var.ini
    snapshot() {
        if [[ -f /boot/config/docker.cfg ]]; then sha256sum /boot/config/docker.cfg; else echo absent-config; fi
        stat -c '%d:%i' /var/run/emhttpd.socket
        if [[ -S /var/run/docker.sock ]]; then stat -c '%d:%i' /var/run/docker.sock; else echo absent-engine; fi
        ip -j link show | jq -c '[.[]|{ifindex,ifname,address,master}]'
        ip -j addr show | jq -c '[.[]|{ifname,addr:[.addr_info[]|{family,local,prefixlen}]}]'
        for family in -4 -6; do ip -j "$family" route show table main | jq -c '[.[]|{dev,dst,gateway,metric,protocol}]'; done
    }
    before=$(snapshot)
    scratch=$(mktemp -d /var/tmp/unraid-ipam.XXXXXXXX)
    trap 'rmdir -- "$scratch"' EXIT
    exec 7</proc/self/ns/net 8</proc/self/ns/mnt
    rc=0
    unshare --mount --net --pid --uts --ipc --fork --kill-child=KILL --mount-proc --propagation private \
        /bin/bash "$(realpath "$0")" --isolate "$scratch" || rc=$?
    [[ $(snapshot) == "$before" ]]
    (( rc == 0 )) || exit "$rc"
    echo 'PASS guest Docker configuration, service sockets, interfaces, addresses and routing tables retained'
    echo DOCKER_INTERFACE_IPAM_ACCEPTANCE_PASS
    exit 0
fi

if [[ $1 == --isolate ]]; then
    stage=isolation
    [[ $# == 2 && $$ == 1 && $2 == /var/tmp/unraid-ipam.* ]]
    for ns in net mnt; do
        fd=7; [[ $ns != mnt ]] || fd=8
        [[ $(readlink /proc/self/fd/"$fd") == "$ns:"* && $(readlink /proc/self/ns/"$ns") != "$(readlink /proc/self/fd/"$fd")" ]]
    done
    exec 7<&- 8<&-
    [[ $(findmnt -n -o PROPAGATION -T "$2") == private ]]
    isolated_links
    j=$2
    mount -t tmpfs -o mode=0755 tmpfs "$j"
    mkdir -p "$j"/{bin,sbin,lib,lib64,usr,dev,proc,sys,mnt,run,root,tmp,etc/rc.d,etc/docker,etc/ssl,boot/config/plugins,var/local/emhttp,var/lib/docker,var/log,var/tmp,work}
    chmod 1777 "$j/tmp"
    ln -s /run "$j/var/run"
    for p in /bin /sbin /lib /lib64 /usr; do
        mount --bind "$p" "$j$p"; mount -o remount,bind,ro "$j$p"
    done
    for p in /etc/{passwd,group,nsswitch.conf,ld.so.cache,unraid-version,os-release,php.ini,ssl/openssl.cnf,rc.d/rc.runlog,rc.d/rc.docker}; do
        [[ ! -f $p ]] || cp -L -- "$p" "$j$p"
    done
    for p in /etc/php.d /etc/httpd; do
        [[ ! -d $p ]] || { mkdir -p "$j$p"; mount --bind "$p" "$j$p"; mount -o remount,bind,ro "$j$p"; }
    done
    printf '127.0.0.1 localhost ipam-devlab\n' >"$j/etc/hosts"
    : >"$j/etc/resolv.conf"
    mount -t proc -o nosuid,nodev,noexec proc "$j/proc"
    mount -t sysfs -o ro,nosuid,nodev,noexec sysfs "$j/sys"
    # No container is launched. The isolated Engine only needs to read cgroups.
    mount -t cgroup2 -o ro,nosuid,nodev,noexec cgroup2 "$j/sys/fs/cgroup"
    mount -t tmpfs -o mode=0755 tmpfs "$j/dev"
    for d in null zero random urandom; do touch "$j/dev/$d"; mount --bind "/dev/$d" "$j/dev/$d"; done
    ln -s /proc/self/fd "$j/dev/fd"
    name=(stdin stdout stderr)
    for n in 0 1 2; do ln -s "/proc/self/fd/$n" "$j/dev/${name[$n]}"; done
    install -m 0700 "$TEST_AGENT" "$j/work/agent"
    install -m 0700 "$TEST_CLI" "$j/work/cli"
    install -m 0700 "$0" "$j/work/test"
    cat /proc/sys/kernel/random/uuid >"$j/work/nonce"
    [[ -n $(cat "$j/work/nonce") && $(stat -f -c %t "$j/boot") == 1021994 ]]
    hostname ipam-devlab
    cd "$j"
    mount --move . /
    exec chroot . /bin/bash /work/test --trial
fi

stage=private-root
[[ $# == 1 && $1 == --trial && $$ == 1 && -s /work/nonce && $(hostname) == ipam-devlab ]]
[[ / -ef /proc/1/root && $(stat -f -c %t /boot) == 1021994 && ! -e /dev/sda && ! -e /dev/nvme0n1 ]]
[[ ! -S /var/run/emhttpd.socket && ! -S /var/run/docker.sock ]]
isolated_links
export PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin HOME=/root TMPDIR=/tmp
unset HTTP_PROXY HTTPS_PROXY ALL_PROXY http_proxy https_proxy all_proxy DOCKER_HOST DOCKER_CONTEXT DOCKER_CONFIG
export no_proxy=127.0.0.1 NO_PROXY=127.0.0.1
cd /work
stage=private-interfaces
ip link set lo up
for dev in br4 br5; do ip link add "$dev" type bridge; ip link set "$dev" up; done
# Keep carrier on both private bridges. No link enters the guest's network.
for i in 4 5; do
    ip link add "port$i" type veth peer name "peer$i"
    ip link set "port$i" master "br$i"
    ip link set "port$i" up
    ip link set "peer$i" up
done
ip addr add 192.0.2.9/24 dev br4
ip -6 addr add fd02:4::9/64 dev br4 nodad
ip -4 route add default via 192.0.2.1 dev br4
ip -6 route add default via fd02:4::1 dev br4
for i in {1..100}; do [[ -n $(ip -6 -o address show tentative) ]] || break; sleep .1; done
[[ -z $(ip -6 -o address show tentative) ]]
cat >/boot/config/docker.cfg <<'CFG'
# Independent setting, order and whitespace retained through every stage.
DOCKER_ENABLED="no"
DOCKER_NETWORK_TYPE="1"
DOCKER_AUTO_BR4="no"
DOCKER_CUSTOM_NETWORKS="br7 "
DOCKER_SUBNET_BR7="203.0.113.0/24"
DOCKER_GATEWAY_BR7="203.0.113.1"
CFG
cfg=/boot/config/docker.cfg
unselected() { grep -Ev '^DOCKER_(CUSTOM_NETWORKS|(AUTO|GATEWAY6?|DHCP|RANGE|SUBNET6?)_BR[45])=' "$cfg"; }
unselected >unselected.cfg
metadata=$(stat -c '%u:%g:%a' "$cfg")
printf '[eth4]\nPROTOCOL:0="ipv4+ipv6"\n[eth5]\nPROTOCOL:0="ipv4+ipv6"\n' >/var/local/emhttp/network.ini
: >/boot/config/network.cfg
printf 'fsState="Stopped"\nmdState="STOPPED"\ncsrf_token="%s"\n' "$(openssl rand -hex 24)" >/var/local/emhttp/var.ini
key() { php -n -r '$c=parse_ini_file($argv[1],false,INI_SCANNER_RAW); if(!is_array($c))exit(2); echo $c[$argv[2]]??"";' "$cfg" "$1"; }
stage=apply-receiver
# emcmd is the release executable. The proprietary emhttpd dispatcher is
# replaced by a Unix receiver that authenticates and counts only cmdStatus=Apply.
# Its response carries no native values. Native IPAM is checked with rc.docker.
cat >receiver.php <<'PHP'
<?php
$socket=stream_socket_server('unix:///var/run/emhttpd.socket',$no,$error);
if (!$socket) exit(1);
while ($c=stream_socket_accept($socket,-1)) {
    stream_set_timeout($c,5);
    $ok=trim((string)fgets($c,1024))==='POST /update HTTP/1.1';
    $len=0;
    for ($i=0;$i<24 && ($line=fgets($c,1024))!==false;++$i) {
        if ($line==="\r\n") break;
        if (preg_match('/^Content-Length: ([0-9]{1,4})\r\n$/i',$line,$m)) $len=(int)$m[1];
    }
    $body='';
    while ($ok && $len>0 && $len<=1024 && strlen($body)<$len) {
        $v=fread($c,$len-strlen($body)); if ($v===false||$v==='') break; $body.=$v;
    }
    parse_str($body,$form);
    $state=parse_ini_file('/var/local/emhttp/var.ini',false,INI_SCANNER_RAW);
    $ok=$ok && $len===strlen($body) && count($form)===2 && ($form['cmdStatus']??'')==='Apply'
        && hash_equals($state['csrf_token'],$form['csrf_token']??'') && !file_exists('/var/run/docker.sock');
    if ($ok) file_put_contents('/work/applied',"1\n",FILE_APPEND|LOCK_EX);
    $msg=$ok?'':'unexpected private Apply form';
    fwrite($c,'HTTP/1.1 '.($ok?'200 OK':'400 Bad Request')."\r\nConnection: close\r\nContent-Length: ".strlen($msg)."\r\n\r\n".$msg);
    fclose($c);
}
PHP
: >applied
php -n receiver.php >receiver.log 2>&1 & receiver=$!
for i in {1..50}; do [[ ! -S /var/run/emhttpd.socket ]] || break; kill -0 "$receiver"; sleep .1; done
[[ -S /var/run/emhttpd.socket ]]
stage=agent
action=docker.settings.ipam.update
endpoint=https://127.0.0.1:19483
export SSL_CERT_FILE=/work/ca.pem
openssl req -x509 -nodes -newkey rsa:2048 -days 1 -subj /CN=ipam-devlab -addext 'subjectAltName=IP:127.0.0.1' -keyout cert.key -out "$SSL_CERT_FILE" >/dev/null 2>&1
admin() { ./agent --state-dir /work/state "$@"; }
admin token init >/dev/null
admin policy set --only-write-domain docker >/dev/null
admin token issue --actions "$action" --targets docker-interface:br4,docker-interface:br5 --out token >/dev/null
./agent --adapters native --state-dir /work/state --listen 127.0.0.1:19483 --tls-cert "$SSL_CERT_FILE" --tls-key cert.key >agent.log 2>&1 & agent=$!
for i in {1..100}; do
    kill -0 "$agent" "$receiver"
    [[ $(curl -s --max-time 1 --cacert "$SSL_CERT_FILE" -o /dev/null -w '%{http_code}' "$endpoint/api/v2/openapi.json") != 401 ]] || break
    sleep .1
done
call() { ./cli --json --server "$endpoint" --token-file token "$@"; }
call workflow describe "${action%.*}" >/dev/null
change() {
    local body=$1 target plan req count
    target=docker-interface:$(jq -r .target <<<"$body")
    count=$(wc -l <applied)
    call plan "$action" --input "$body" >plan.json
    plan=$(jq -er --arg target "$target" 'select(.targets==[$target])|.id' plan.json)
    req=$(cat /proc/sys/kernel/random/uuid)
    call call "$action" --input "$body" --plan "$plan" --apply --request-id "$req" >result.json 2>cli.log
    jq -e --arg action "$action" --arg target "$target" --arg req "$req" '
        .action==$action and .status=="succeeded" and .request_id==$req and .targets==[$target] and
        (.results|length)==1 and .results[0].target==$target and .results[0].status=="succeeded" and (.results[0].evidence.ref|test("^[0-9a-f]{64}$"))
    ' result.json >/dev/null
    call plan "$action" --input "$body" >after.json
    jq -en --arg t "$target" --slurpfile read after.json --slurpfile run result.json \
        '$read[0].versions[$t] == $run[0].results[0].evidence.ref' >/dev/null
    unselected | cmp -s - unselected.cfg
    [[ $(stat -c '%u:%g:%a' "$cfg") == "$metadata" ]]
    call run lookup "$req" >lookup.json
    call call "$action" --input "$body" --apply --request-id "$req" >replay.json 2>cli.log
    jq -es '.[0]==.[1] and .[0]==.[2]' result.json lookup.json replay.json >/dev/null
    [[ $(wc -l <applied) == $((count+1)) && ! -S /var/run/docker.sock ]]
    [[ $(key DOCKER_ENABLED) == no && $(key DOCKER_SUBNET_BR7) == 203.0.113.0/24 && $(key DOCKER_GATEWAY_BR7) == 203.0.113.1 ]]
}
reject_plan() {
    local body=$1 code=$2 count digest
    count=$(wc -l <applied); digest=$(sha256sum "$cfg")
    if call plan "$action" --input "$body" >rejected 2>reason; then echo 'unexpected accepted plan' >&2; return 1; fi
    grep -Eq "HTTP $code([ :]|$)" reason
    [[ $(sha256sum "$cfg") == "$digest" && $(wc -l <applied) == "$count" ]]
}
stage=denied
reject_plan '{"target":"br7","family":"ipv4","enabled":false}' 403
stage=automatic
auto4='{"target":"br4","family":"ipv4","enabled":true,"pool":"192.0.2.128/26"}'
auto6='{"target":"br4","family":"ipv6","enabled":true}'
manual4='{"target":"br5","family":"ipv4","enabled":true,"subnet":"198.51.100.0/24","gateway":"198.51.100.1","pool":"198.51.100.128/26"}'
manual6='{"target":"br5","family":"ipv6","enabled":true,"subnet":"fd02:5::/64","gateway":"fd02:5::1"}'
change "$auto4"
[[ $(key DOCKER_AUTO_BR4) == 4 && $(key DOCKER_DHCP_BR4) == 192.0.2.128/26 ]]
change "$auto6"
[[ $(key DOCKER_AUTO_BR4) == 46 && $(key DOCKER_SUBNET_BR4) == '' ]]
stage=manual
change "$manual4"
[[ $(key DOCKER_SUBNET_BR5) == 198.51.100.0/24 && $(key DOCKER_GATEWAY_BR5) == 198.51.100.1 && $(key DOCKER_RANGE_BR5) == 198.51.100.128/26 ]]
change "$manual6"
[[ $(key DOCKER_SUBNET6_BR5) == fd02:5::/64 && $(key DOCKER_GATEWAY6_BR5) == fd02:5::1 ]]
[[ $(key DOCKER_CUSTOM_NETWORKS) == 'br7 br5 ' ]]
echo 'PASS TLS CLI automatic and manual IPv4/IPv6 settings, scoped denial, receipts and replay'

stage=native-script
# The rc script has no network-only public subcommand. Load the installed
# definitions verbatim through the top-level dispatcher boundary. This keeps
# the separate service/container start and array paths out of the trial.
awk '/^case "\$1" in$/{dispatcher=1;exit} {print} END{exit !dispatcher}' /etc/rc.d/rc.docker >rc-network-functions
grep -qx 'docker_network_start(){' rc-network-functions
grep -q '^docker_status(){' rc-network-functions
private_engine() {
    [[ ! -S /var/run/docker.sock && $(stat -f -c %t /var/lib/docker) == 1021994 ]]
    jq -n --arg label "devlab.ipam=$(cat nonce)" '{
        hosts:["unix:///var/run/docker.sock"], "data-root":"/var/lib/docker/ipam", "exec-root":"/run/ipam-exec",
        "storage-driver":"vfs", features:{"containerd-snapshotter":false}, bridge:"none", iptables:false, ip6tables:false,
        "ip-forward":false, "ip-masq":false, "exec-opts":["native.cgroupdriver=cgroupfs"],labels:[$label]
    }' >/etc/docker/daemon.json
    dockerd --config-file=/etc/docker/daemon.json >engine.log 2>&1 & engine=$!
    for i in {1..100}; do
        kill -0 "$engine"
        if docker info >info 2>/dev/null; then break; fi
        sleep .2
    done
    [[ $(docker info --format '{{.DockerRootDir}}') == /var/lib/docker/ipam && $(docker version --format '{{.Server.Version}}') == 29.8.2 ]]
    docker info --format '{{json .Labels}}' | jq -e --arg label "devlab.ipam=$(cat nonce)" 'index($label)!=null' >/dev/null
    [[ -z $(docker ps -aq) ]]
}
native_networks() {
    /bin/bash -c '
        . /work/rc-network-functions
        . /boot/config/docker.cfg
        declare -F docker_network_start >/dev/null || exit 1
        docker_network_start
        # rc.runlog can return false when it has no attached terminal.
        # The caller independently verifies each network in the Engine.
        exit 0
    ' >rc-network.log 2>&1
}
verify() {
    local dev=$1 sub=$2 gw=$3 pool=$4 v6=$5 gw6=$6 aux=$7
    docker network inspect "$dev" >inspect.json
    jq -e --arg dev "$dev" --arg sub "$sub" --arg gw "$gw" --arg pool "$pool" \
        --arg v6 "$v6" --arg gw6 "$gw6" --arg aux "$aux" '
        length==1 and (.[0] | .Name==$dev and .Driver=="ipvlan" and .Options.parent==$dev and .Scope=="local" and
          .EnableIPv6==($v6!="") and (.IPAM.Config |
            length==(if $v6=="" then 1 else 2 end) and
            any(.[]; .Subnet==$sub and .Gateway==$gw and .IPRange==$pool and ((.AuxiliaryAddresses.server // "")==$aux)) and
            ($v6=="" or any(.[]; .Subnet==$v6 and .Gateway==$gw6))))
    ' inspect.json >/dev/null
}
stop_engine() {
    kill -TERM "$engine"
    for i in {1..150}; do kill -0 "$engine" 2>/dev/null || break; sleep .2; done
    ! kill -0 "$engine" 2>/dev/null
    wait "$engine"
    [[ ! -S /var/run/docker.sock ]]
}

stage=engine-dual-stack
private_engine
# The real daemon's Unix socket is now available. Planning another edit must
# fail before either writing docker.cfg or dispatching an Apply request.
reject_plan '{"target":"br4","family":"ipv6","enabled":false}' 502
native_networks
verify br4 192.0.2.0/24 192.0.2.1 192.0.2.128/26 fd02:4::/64 fd02:4::1 192.0.2.9
verify br5 198.51.100.0/24 198.51.100.1 198.51.100.128/26 fd02:5::/64 fd02:5::1 ""
stop_engine
echo 'PASS stock rc.docker and Engine ipvlan parents, dual-stack subnets, IPv4 allocation ranges, gateways and automatic server reservation'

stage=disable-ipv6
change '{"target":"br4","family":"ipv6","enabled":false}'
change '{"target":"br5","family":"ipv6","enabled":false}'
[[ $(key DOCKER_AUTO_BR4) == 4 && $(key DOCKER_SUBNET6_BR5) == '' && $(key DOCKER_GATEWAY6_BR5) == '' ]]
[[ $(key DOCKER_CUSTOM_NETWORKS) == 'br7 br5 ' && $(wc -l <applied) == 6 ]]
private_engine
native_networks
verify br4 192.0.2.0/24 192.0.2.1 192.0.2.128/26 "" "" 192.0.2.9
verify br5 198.51.100.0/24 198.51.100.1 198.51.100.128/26 "" "" ""
stop_engine
echo 'PASS both IPv6 removals, retained IPv4/manual membership, stable neighbor and six private authenticated Apply calls'
printf 'Native rc.docker SHA-256 %s\n' "$(sha256sum /etc/rc.d/rc.docker | cut -d' ' -f1)"
echo 'SCOPE installed release emcmd and stock rc.docker network function, real private Docker Engine and kernel networks, private emhttpd Apply receiver and emhttp protocol metadata fixture'
