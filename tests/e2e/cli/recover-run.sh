#!/bin/bash
# Recovery runbook: start the lab VM, redeploy the guest tools and run the
# remaining acceptance suites in order. Run from the Hermes container.
set -uo pipefail
WIN=admin@100.91.194.53
WKEY=/opt/data/.ssh/windows_ed25519
GKEY=/opt/data/.ssh/macos_ed25519
VMX='C:\UnraidLab\unraid-cli-lab.vmx'
REPO=$(cd "$(dirname "$0")/../../.." && pwd)
PORT=22022
gssh() { ssh -i "$GKEY" -o BatchMode=yes -o StrictHostKeyChecking=no -o UserKnownHostsFile=/tmp/gh9 -o ConnectTimeout=10 -p "$PORT" "root@127.0.0.1" "$@"; }
wssh() { ssh -i "$WKEY" -o BatchMode=yes -o StrictHostKeyChecking=no -o UserKnownHostsFile=/tmp/wh9 -o ConnectTimeout=10 "$WIN" "$@"; }

echo "== windows =="
wssh 'hostname' || { echo "WINDOWS_UNREACHABLE"; exit 1; }

echo "== start vm (nogui) =="
cat > /tmp/vmstart3.ps1 <<'PS'
$vmrun = "D:\Program Files\VMware\VMware Workstation\vmrun.exe"
$vmx = "C:\UnraidLab\unraid-cli-lab.vmx"
& $vmrun list 2>&1
$state = (& $vmrun list 2>&1) -join "`n"
if ($state -notmatch [regex]::Escape($vmx)) {
  & $vmrun -T ws start $vmx nogui 2>&1
  Write-Output "start rc=$LASTEXITCODE"
}
Start-Sleep -Seconds 3
& $vmrun list 2>&1
PS
scp -i "$WKEY" -o BatchMode=yes -o StrictHostKeyChecking=no -o UserKnownHostsFile=/tmp/wh9 /tmp/vmstart3.ps1 "$WIN:C:/UnraidLab/vmstart3.ps1" >/dev/null 2>&1
wssh 'powershell -NoProfile -ExecutionPolicy Bypass -File C:\UnraidLab\vmstart3.ps1' 2>&1 | tail -5

echo "== guest ip =="
cat > /tmp/vmip.ps1 <<'PS'
Get-NetNeighbor -InterfaceAlias "VMware Network Adapter VMnet8" -ErrorAction SilentlyContinue | Where-Object {$_.State -eq "Reachable" -or $_.State -eq "Stale"} | Select-Object -ExpandProperty IPAddress
PS
scp -i "$WKEY" -o BatchMode=yes -o StrictHostKeyChecking=no -o UserKnownHostsFile=/tmp/wh9 /tmp/vmip.ps1 "$WIN:C:/UnraidLab/vmip.ps1" >/dev/null 2>&1
GIP=$(wssh 'powershell -NoProfile -ExecutionPolicy Bypass -File C:\UnraidLab\vmip.ps1' 2>/dev/null | tr -d '\r' | grep -E '^192\.168\.81\.' | head -1)
echo "guest ip: ${GIP:-unknown}"
[ -z "$GIP" ] && { echo "NO_GUEST_IP"; exit 1; }

echo "== tunnel =="
pkill -f "L $PORT:" 2>/dev/null || true
sleep 1
(ssh -i "$WKEY" -o BatchMode=yes -o StrictHostKeyChecking=no -o UserKnownHostsFile=/tmp/wh9 -o ServerAliveInterval=30 -o ExitOnForwardFailure=yes -N -L "$PORT:$GIP:22" "$WIN" >/tmp/tun.log 2>&1 &) 
for i in $(seq 1 30); do gssh 'echo GUEST_UP' 2>/dev/null | grep -q GUEST_UP && break; sleep 2; done
gssh 'echo GUEST_UP' 2>/dev/null | grep -q GUEST_UP || { echo "GUEST_SSH_FAIL"; exit 1; }
echo "guest reachable"

echo "== redeploy =="
gssh '/etc/rc.d/rc.unraid-cli status | tail -1; /usr/local/sbin/unraid-agent --version' 2>&1 | tail -2
scp -i "$GKEY" -o BatchMode=yes -o StrictHostKeyChecking=no -o UserKnownHostsFile=/tmp/gh9 -P "$PORT" "$REPO/dist/unraid-cli" "root@127.0.0.1:/root/unraid-cli.new" >/dev/null 2>&1
gssh 'if [ -f /root/unraid-cli.new ]; then mv /root/unraid-cli.new /usr/local/sbin/unraid-cli; chmod 755 /usr/local/sbin/unraid-cli; fi; /usr/local/sbin/unraid-cli --version 2>&1 | head -1' 2>&1 | tail -2
for f in newconfig.sh identity-suite.sh; do
  scp -i "$GKEY" -o BatchMode=yes -o StrictHostKeyChecking=no -o UserKnownHostsFile=/tmp/gh9 -P "$PORT" "/opt/data/cache/scratch/$f" "root@127.0.0.1:/root/$f" >/dev/null 2>&1
done
scp -i "$GKEY" -o BatchMode=yes -o StrictHostKeyChecking=no -o UserKnownHostsFile=/tmp/gh9 -P "$PORT" "$REPO/tests/e2e/cli/parity-pool-domain.sh" "$REPO/tests/e2e/cli/vm-domain.sh" "root@127.0.0.1:/root/" >/dev/null 2>&1
gssh 'ls /root/*.sh 2>/dev/null | tr "\n" " "; echo' 2>&1 | tail -1

echo "== suites =="
gssh 'for s in newconfig identity-suite parity-pool-domain vm-domain; do echo "### $s"; bash /root/$s.sh 2>&1 | tail -6; done' 2>&1 | tail -40
