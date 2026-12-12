#!/bin/bash
# Read-only guest-side verification for the single dedicated QEMU 82576.
# TEST_MANAGEMENT_MAC must come from the coordinator's QEMU manifest.
# Invoke directly for inventory. hardware-pci.sh sources the same checks
# before each phase and supplies the validated baseline after a VFIO reboot.
set -eEuo pipefail
shopt -s nullglob inherit_errexit
pf_mac=52:54:00:74:02:10
vf_test_mac=02:74:01:00:00:f1
port=0000:00:08.0
pci=/sys/bus/pci/devices
pci_fail() { printf 'PCI fixture unavailable: %s\n' "$*" >&2; exit 1; }
pci_driver() {
    if [[ -L $pci/$1/driver ]]; then basename "$(readlink -e "$pci/$1/driver")"; fi
}
pci_idle_link() {
    local nic=$1 net=/sys/class/net/$1 flag
    flag=$(<"$net/flags")
    [[ $flag =~ ^0x[[:xdigit:]]+$ ]] && (( (flag & 1) == 0 )) || pci_fail 'test interface is administratively up'
    local uppers=("$net"/upper_*)
    [[ ! -e $net/master && ${#uppers[@]} == 0 ]] || pci_fail 'test interface is attached to a master'
    ip -j address show dev "$nic" | jq -e 'length==1 and (.[0].addr_info|length)==0' >/dev/null
    ip -j -4 route show table all dev "$nic" | jq -e 'length==0' >/dev/null
    ip -j -6 route show table all dev "$nic" | jq -e 'length==0' >/dev/null
}
pci_routes_from() {
    local dev=$1 depth=$2 upper
    (( depth < 7 )) || pci_fail 'unexpected network topology'
    printf '%s\n' "$dev"
    for upper in /sys/class/net/"$dev"/upper_*; do
        pci_routes_from "$(basename "$(readlink -e "$upper")")" "$((depth+1))"
    done
}
# Restrict-mode slirp can serve a forwarded SSH connection without installing
# a default route. Bind its exact IPv4 socket to this invocation's sshd tree.
pci_ssh_socket() {
    local local_ep=$1 peer_ep=$2 sockets ancestor=$BASHPID parent name
    sockets=$(ss -H -n -4 -t -p state established |
        awk -v src="$local_ep" -v dst="$peer_ep" '{for(i=1;i<NF;i++) if ($i==src && $(i+1)==dst) print}') || return 1
    [[ -n $sockets && $sockets != *$'\n'* ]] || return 1
    while (( ancestor > 1 )); do
        name=$(<"/proc/$ancestor/comm") || return 1
        if [[ $name == sshd || $name == sshd-session || $name == sshd-auth ]]; then
            [[ $sockets != *"pid=$ancestor,"* ]] || return 0
        fi
        parent=$(awk '$1=="PPid:" {print $2}' "/proc/$ancestor/status") || return 1
        [[ $parent =~ ^[0-9]+$ && $parent != "$ancestor" ]] || return 1
        ancestor=$parent
    done
    return 1
}
pci_management_route() {
    local nic=$1 defaults routed peer client_port local_ip ssh_port extra
    defaults=$(ip -j -4 route show default) || pci_fail 'cannot inspect default routes'
    if ! jq -e 'type=="array" and length==0' <<<"$defaults" >/dev/null; then
        routed=$(jq -er 'select(type=="array")|map(.dev)|unique|select(length==1)|.[0]|strings|select(length>0)' <<<"$defaults") || pci_fail 'default management route is ambiguous'
        pci_routes_from "$nic" 0 | grep -Fx "$routed" >/dev/null || pci_fail 'management interface does not back the default route'
        printf '%s\n' "$routed"
        return
    fi

    [[ $nic == eth0 && $TEST_MANAGEMENT_MAC == 52:54:00:12:34:56 ]] || pci_fail 'wrong restrict-mode management NIC'
    [[ -d /sys/class/net/bond0/bonding && -d /sys/class/net/br0/bridge &&
       $(readlink -e /sys/class/net/eth0/master) == "$(readlink -e /sys/class/net/bond0)" &&
       $(readlink -e /sys/class/net/bond0/master) == "$(readlink -e /sys/class/net/br0)" ]] || pci_fail 'management bond or bridge differs'
    read -r peer client_port local_ip ssh_port extra <<<"${SSH_CONNECTION:-}"
    [[ -z $extra && $peer == 10.0.2.2 && $ssh_port == 22 && $client_port =~ ^[1-9][0-9]{0,4}$ && $client_port -le 65535 && $local_ip =~ ^([0-9]{1,3}\.){3}[0-9]{1,3}$ ]] || pci_fail 'missing management SSH connection tuple'
    ip -j -4 address show dev br0 | jq -e --arg local_ip "$local_ip" '
        length==1 and .[0].ifname=="br0" and any(.[0].addr_info[]; .family=="inet" and .local==$local_ip)' >/dev/null || pci_fail 'SSH local address is not assigned to br0'
    ip -j -4 route get 10.0.2.2 | jq -e --arg local_ip "$local_ip" '
        length==1 and .[0].dst=="10.0.2.2" and .[0].dev=="br0" and .[0].prefsrc==$local_ip and .[0].gateway==null' >/dev/null || pci_fail 'slirp reply route does not match the SSH ingress address'
    pci_ssh_socket "$local_ip:$ssh_port" "$peer:$client_port" || pci_fail 'current sshd does not own the established management connection'
    printf '%s\n' br0
}
pci_group() {
    local id=$1 member links=("$pci/$1/iommu_group"/devices/*)
    [[ -L $pci/$id/iommu_group && ${#links[@]} -gt 0 ]] || pci_fail 'IOMMU group absent'
    for member in "${links[@]}"; do
        case ${member##*/} in "$id"|"$port") ;; *) pci_fail 'IOMMU group contains another endpoint';; esac
    done
}
pci_no_vfio_users() {
    local id=$1 g groupnode dev paths
    g=$(basename "$(readlink -e "$pci/$id/iommu_group")")
    [[ $g =~ ^[0-9]+$ ]] || pci_fail 'unknown IOMMU group'
    groupnode=/dev/vfio/$g
    paths=("$groupnode")
    for dev in "$pci/$id"/vfio-dev/vfio*; do paths+=("/dev/vfio/devices/${dev##*/}"); done
    for dev in "${paths[@]}"; do
        [[ -e $dev ]] || continue
        command -v fuser >/dev/null || pci_fail 'cannot inspect VFIO device users'
        if fuser -s "$dev"; then pci_fail 'VFIO device is open'; else [[ $? == 1 ]]; fi
    done
}
pci_inventory() {
    local baseline=${1:-} d candidate root_path block link management_path routed active
    [[ $EUID == 0 && $(< /etc/unraid-version) == 'version="7.4.1"' && $(uname -r) == *-Unraid ]] || pci_fail 'requires the 7.4.1 test guest'
    [[ $(lsblk -dnro SERIAL /dev/nvme0n1) == DEVBOOT1 && $(lsblk -dnro SERIAL /dev/sda) == DEVDATA1 ]] || pci_fail 'development disk identity mismatch'
    [[ $(findmnt -no SOURCE -T /boot) == flash/boot ]] || pci_fail 'development flash mount mismatch'
    grep -qx 'mdState="STOPPED"' /var/local/emhttp/var.ini
    [[ ${TEST_MANAGEMENT_MAC:?supply physical management MAC from the QEMU manifest} =~ ^([0-9a-f]{2}:){5}[0-9a-f]{2}$ && $TEST_MANAGEMENT_MAC != "$pf_mac" && $TEST_MANAGEMENT_MAC != "$vf_test_mac" ]]
    root_path=$(readlink -e "$pci/$port") || pci_fail 'dedicated root port absent'
    [[ ${root_path%/*} == /sys/devices/pci0000:00 && $(<"$pci/$port/class") == 0x060400 ]] || pci_fail 'expected bridge on the root bus'
    local cap
    cap=$(setpci -s "$port" CAP_EXP+02.w)
    [[ $cap =~ ^[[:xdigit:]]{4}$ ]] && (( ((16#$cap >> 4) & 15) == 4 )) || pci_fail 'bridge is not a PCIe root port'
    local pfs=() mgmt=()
    for d in "$pci"/*; do
        if [[ $(<"$d/vendor") == 0x8086 && $(<"$d/device") == 0x10c9 ]]; then pfs+=("${d##*/}"); fi
    done
    [[ ${#pfs[@]} == 1 ]] || pci_fail 'requires exactly one 8086:10c9 physical function'
    pf=${pfs[0]}
    local physical
    physical=$(readlink -e "$pci/$pf")
    [[ ${physical%/*} == "$root_path" && $(<"$pci/$pf/class") == 0x020000 && ! -e $pci/$pf/physfn ]] || pci_fail 'wrong physical function or port'
    for d in "$pci"/*; do
        candidate=$(readlink -e "$d")
        if [[ $candidate == "$root_path/"* && ${d##*/} != "$pf" ]]; then
            [[ -L $d/physfn && $(readlink -e "$d/physfn") == "$physical" && $(<"$d/vendor") == 0x8086 && $(<"$d/device") == 0x10ca ]] || pci_fail 'another PCI endpoint shares the root port'
        fi
    done
    for block in /sys/class/block/*; do
        link=$(readlink -e "$block")
        [[ $link != "$root_path/"* ]] || pci_fail 'dedicated port backs a block device'
    done
    for d in /sys/class/net/*; do
        if [[ -e $d/device && $(<"$d/address") == "$TEST_MANAGEMENT_MAC" ]]; then mgmt+=("${d##*/}"); fi
    done
    [[ ${#mgmt[@]} == 1 ]] || pci_fail 'physical management interface is ambiguous'
    management_path=$(readlink -e "/sys/class/net/${mgmt[0]}/device")
    [[ $management_path != "$root_path/"* ]] || pci_fail 'root port carries the management interface'
    routed=$(pci_management_route "${mgmt[0]}") || pci_fail 'management route or session failed verification'
    management_id="${mgmt[0]}:$management_path:$routed"
    local nics=("$pci/$pf"/net/*)
    pf_driver=$(pci_driver "$pf"); pf_nic=
    case $pf_driver in
        igb)
            [[ ${#nics[@]} == 1 ]] || pci_fail 'physical NIC missing'
            pf_nic=${nics[0]##*/}
            [[ $(<"/sys/class/net/$pf_nic/address") == "$pf_mac" && $(ethtool -P "$pf_nic") == "Permanent address: $pf_mac" ]] || pci_fail 'permanent or current PF MAC mismatch'
            pci_idle_link "$pf_nic"
            [[ $(<"$pci/$pf/sriov_totalvfs") =~ ^[1-9][0-9]*$ ]] || pci_fail 'SR-IOV capability unavailable';;
        vfio-pci)
            [[ -n $baseline && -f $baseline/identity && ${#nics[@]} == 0 ]] || pci_fail 'VFIO-bound PF lacks a previously authenticated MAC'
            pci_no_vfio_users "$pf";;
        *) pci_fail 'unexpected or absent PF driver';;
    esac
    identity="$pf|$pf_mac|$port|$TEST_MANAGEMENT_MAC|$management_id"
    if [[ -n $baseline ]]; then [[ $(<"$baseline/identity") == "$identity" ]] || pci_fail 'PCI or management identity changed'; fi
    local children=("$pci/$pf"/virtfn*)
    vf=
    if [[ $pf_driver == igb ]]; then
        [[ $(<"$pci/$pf/sriov_numvfs") == "${#children[@]}" ]] || pci_fail 'VF count differs from sysfs associations'
    fi
    [[ ${#children[@]} -le 1 ]] || pci_fail 'unexpected existing VFs'
    if [[ ${#children[@]} == 1 ]]; then
        [[ ${children[0]##*/} == virtfn0 ]] || pci_fail 'unexpected VF index'
        vf=$(basename "$(readlink -e "${children[0]}")")
        [[ $(readlink -e "$pci/$vf/physfn") == "$physical" && $(<"$pci/$vf/vendor") == 0x8086 && $(<"$pci/$vf/device") == 0x10ca && $(<"$pci/$vf/class") == 0x020000 ]] || pci_fail 'unexpected VF identity'
        for d in "$pci/$vf"/net/*; do pci_idle_link "${d##*/}"; done
    else
        pci_group "$pf"
    fi
    if [[ -S /var/run/libvirt/libvirt-sock ]]; then
        active=$(virsh --readonly -c qemu:///system list --uuid) || pci_fail 'cannot inspect active guests'
        [[ -z $active ]] || pci_fail 'nested VM is active'
    fi
}
if [[ ${BASH_SOURCE[0]} == "$0" ]]; then
    pci_inventory
    printf 'Observed dedicated 82576 PF %s, root port %s, native driver %s, VF0 %s\n' "$pf" "$port" "$pf_driver" "${vf:-absent}"
fi
