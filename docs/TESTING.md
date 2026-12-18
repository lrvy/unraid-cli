# unraid-cli test environments and guest acceptance procedure

This is the reproducible design for validating an `unraid-cli` build. It covers
the three environments, what each can prove, the exact guest setup procedure,
the acceptance run order with its env vars, how to classify a failure, and the
rule for recording the result.

## 1. Environments

| Environment | Where | What it proves | What it cannot prove |
| --- | --- | --- | --- |
| Agent container (dev) | tower `/opt/data` (host network) | offline gates: `go vet`, `go test`, `check_acceptance.py`, `check-release.py`; production **read-only** against tower | installed plugin, write actions, array state |
| VirtualBox lab VM `unraid-cli` | Windows lab host `p3650` (Tailscale `100.91.194.53`), VirtualBox 7.2.22, BIOS (no EFI) | installed plugin, agent service, token/policy/OpenAPI, package lifecycle, all non-array domains | array start, running-array rows, GraphQL-backed reads — **no licensed flash** |
| VMware lab VM `unraid-cli` (trial guest) | same Windows host, VMware Workstation, physical SanDisk pass-through | running array (`disk1` XFS), parity/pool/mover, shares on an active array | anything requiring a reboot-proof host (it has a host-drop history, see §7) |

The tower host itself is **never** a test target for writes. Production gets
read-only checks only.

## 2. Access recipes

### 2.1 Agent container (offline gates)

```sh
export PATH=/opt/data/tools/go/bin:$PATH TMPDIR=/tmp GOTOOLCHAIN=local GOPROXY=https://goproxy.cn,direct
cd /workspace/personal/unraid-cli
gofmt -l .
go vet ./...
go test ./internal/server/
python3 scripts/test_check_acceptance.py
python3 scripts/check_acceptance.py
python3 scripts/check-release.py --dist dist
```

`GOTMPDIR` must stay unset (`t.TempDir` follows it and breaks the private-mount
test). `check_openapi.py` needs `openapi-spec-validator` (currently not
installed in the container — record it as a missing tool, not a pass).

### 2.2 Windows lab host p3650

```sh
ssh -i /opt/data/.ssh/windows_ed25519 admin@100.91.194.53 '<command>'
```

- VBoxManage: `"C:\Program Files\Oracle\VirtualBox\VBoxManage.exe" <args>`
  (quote the whole path inside the PowerShell/cmd string).
- Start a VM detached from the SSH session; a `vmrun start` spawned by OpenSSH
  dies with the job object.

### 2.3 VirtualBox guest (ssh 22022 -> guest 22)

```sh
ssh -i /opt/data/.ssh/windows_ed25519 \
    -o ProxyCommand="ssh -i /opt/data/.ssh/windows_ed25519 -W %h:%p admin@100.91.194.53" \
    -i /opt/data/.ssh/hermes_ha -p 22022 root@127.0.0.1 '<cmd>'
```

Guest is `Tower`, Unraid 7.4.1, kernel `6.18.64-Unraid`, root shell, `/root` is
a RAM disk (wiped by every reboot).

### 2.4 VMware trial guest

`vmrun -T ws start <vmx> nogui`; guest address comes from VMnet8 neighbours if
the NAT forward drops (`Get-NetNeighbor -InterfaceAlias "VMware Network Adapter VMnet8"`),
then `ssh -L 22022:<guest-ip>:22 admin@100.91.194.53`. Snapshot before anything
destructive: `vmrun snapshot <vmx> acceptance-green-<n>`.

## 3. Reproducible guest baseline (VirtualBox VM)

Run this after any boot, and before every acceptance run.

| Step | Check | Expected |
| --- | --- | --- |
| 1 | `/etc/unraid-version` | `version="7.4.1"` |
| 2 | `lsblk -ndo SERIAL /dev/sda` | boot disk serial (the suites assert it) |
| 3 | `grep -E 'mdState\|flashGUID\|regCheck' /var/local/emhttp/var.ini` | `mdState="STOPPED"`, `flashGUID=""`, `regCheck="ENOFLASH4"` on this VM |
| 4 | `/usr/local/sbin/unraid-cli --version` and `/usr/local/sbin/unraid-agent --version` | both equal the candidate version |
| 5 | `rc.unraid-cli status` | `Agent is listening (PID …)` |
| 6 | `cat /boot/config/plugins/unraid-cli/unraid-cli.cfg` | `LISTEN`, `STATE_DIR`, `TLS_CERT=""` |
| 7 | `ls /var/log/plugins/` | one `unraid-cli*.plg` link (see §6) |

The guest baseline that the scripts rely on:

- `TEST_BOOT_DISK=/dev/sda`, `TEST_BOOT_SERIAL=$(lsblk -ndo SERIAL /dev/sda | xargs)`
- `TEST_STATE_DIR` = the `STATE_DIR` from the cfg (this VM: `/boot/config/plugins/unraid-cli/state`)
- `TEST_CLI=/usr/local/sbin/unraid-cli`, `AGENT=/usr/local/sbin/unraid-agent`
- `EXPECTED_VERSION` from `make -s version`

## 4. Acceptance run order

All four installed-guest suites live in `tests/e2e/plugin/` and must be copied
to the guest (`/tmp`) per run; `/root` does not survive a reboot.

### 4.1 Package staging (on the build host)

```sh
stage=$(mktemp -d)
candidate=$(make -s version)
for version in v0.0.0 "$candidate"; do
    make VERSION="$version" package
    mkdir "$stage/$version"
    cp dist/unraid-cli.plg dist/unraid-agent dist/unraid-cli \
        "dist/unraid-cli-${version#v}-x86_64-1.txz" "$stage/$version/"
done
```

Copy `$stage/v0.0.0` to the guest as `TEST_OLD_PACKAGE_DIR` and `$stage/$candidate`
as `TEST_PACKAGE_DIR`.

### 4.2 Suites, in order

| # | Suite | Env | Proves |
| --- | --- | --- | --- |
| 1 | `service-events.sh` | `TEST_BOOT_DISK`, `TEST_BOOT_SERIAL` | start waits for shared storage; repeated events keep one process; stop retains state; stale PIDs handled |
| 2 | `scoped-openapi.sh` | + `TEST_CLI`, `TEST_OPENAPI_OUT` (empty dir) | HTTPS discovery, global/domain filtering, 403 preflights, CLI read, revocation |
| 3 | `package-lifecycle.sh` | + `TEST_OLD_PACKAGE_DIR`, `TEST_PACKAGE_DIR`, `EXPECTED_VERSION` | uninstall removes service+listener, upgrade, forced reinstall, config/state preserved |
| 4 | `guest-auth.sh` | + `TEST_STATE_DIR`, `SSL_CERT_FILE`, `EXPECTED_VERSION` | versions, pinned TLS, scoped discovery, seven native reads, artifact round trip, revocation |

Exact commands as run on 2026-12-18 (the 2 FAILs are script-side, see §6):

```sh
TEST_BOOT_DISK=/dev/sda TEST_BOOT_SERIAL=<serial> bash /tmp/service-events.sh
TEST_BOOT_DISK=/dev/sda TEST_BOOT_SERIAL=<serial> TEST_CLI=/usr/local/sbin/unraid-cli \
  TEST_OPENAPI_OUT=/tmp/openapi-out bash /tmp/scoped-openapi.sh
TEST_BOOT_DISK=/dev/sda TEST_BOOT_SERIAL=<serial> TEST_OLD_PACKAGE_DIR=/tmp/pkg-stage-old \
  TEST_PACKAGE_DIR=/tmp/pkg-stage EXPECTED_VERSION=<ver> bash /tmp/package-lifecycle.sh
TEST_BOOT_DISK=/dev/sda TEST_BOOT_SERIAL=<serial> \
  TEST_STATE_DIR=/boot/config/plugins/unraid-cli/state \
  SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt TEST_CLI=/usr/local/sbin/unraid-cli \
  EXPECTED_VERSION=<ver> bash /tmp/guest-auth.sh
```

Run each suite in its own turn, capture rc and stderr, and keep the output as
evidence (the report in `docs/ACCEPTANCE.md` cites per-case transcripts).
Add `TEST_MANIFEST` when the installed manifest has a build basename, and
`TEST_ENDPOINT` (`http://127.0.0.1:19443` on this lab VM) when the agent has no
TLS cert:

### 4.3 After the suites

- Re-check `mdState`/`var.ini`, the plugin manifest, and the agent PID.
- Revoke every token the suites issued (`unraid-agent --state-dir … token revoke <id>`),
  confirm `token list` is empty, and delete scratch dirs on the guest.
- Record PASS/FAIL/env-limited counts in `docs/ACCEPTANCE.md`; a suite that
  fails is recorded as FAIL, never flipped to pass.

## 5. What each environment can and cannot close

- **Array rows** need `mdState=STARTED`, which needs a licensed flash
  (`regTy="Trial"`). Only the VMware trial guest has one. On the VirtualBox VM
  the array is `STOPPED` by design and stays that way.
- **Capability-hidden reads**: `system.info.get` is behind the GraphQL probe
  (`keys.graphql`); the guest's GraphQL key file is not wired into the agent
  cfg (`UNRAID_GRAPHQL_API_KEY_FILE` empty) so that action is hidden. Fixing
  the cfg entry is environment work, not a code defect.
- **Docker/VM domain** need a running engine / libvirt; those are environment
  limits on the lab VMs unless enabled first (see the skill's pitfalls).

## 6. Known traps (do not re-derive)

- **manifest basename**: the Unraid plugin manager stores the installed
  manifest under its build name (`/boot/config/plugins/unraid-cli-0006.plg`),
  not `unraid-cli.plg`. `package-lifecycle.sh` now overrides the path with
  `TEST_MANIFEST` and otherwise falls back to the first
  `/boot/config/plugins/unraid-cli-*.plg` it finds, so the `plugin remove`
  step and the manifest snapshot both follow the real file. Set `TEST_MANIFEST`
  explicitly when more than one build manifest is left on the stick.
- **endpoint scheme/port**: `guest-auth.sh` defaults to
  `https://127.0.0.1:9443`; the VirtualBox guest agent listens
  `http://127.0.0.1:19443` with `TLS_CERT=""`. Override with
  `TEST_ENDPOINT=http://127.0.0.1:19443` (or whatever `LISTEN` in the cfg
  reports) instead of editing the script.
- **token store is RAM**: re-issue tokens after a reboot.
- **`/boot` is vfat**: no `RENAME_EXCHANGE`, no hardlinks, `chown` EPERM; any
  publish path must branch on the FAT magic.
- **USB pass-through on this VirtualBox** (7.2.22): enabling xHCI makes the USB3
  root hub appear, a vendor/product filter and `usbattach` both leave the
  device `Captured`, but VBox.log shows no attach and the guest never
  enumerates it. Closing that needs the VMware trial guest, not more filter
  tweaking. After powering off, the stick can stay held by VBox (Windows sees
  it `Unknown`); a physical replug returns it.

## 7. Windows lab host hazards

- `vmrun start` without `nogui`, or started from an OpenSSH session, can wedge
  the host or drop it off the network for a while (TCP22 unreachable, host
  otherwise alive). Probe reachability before retrying, and treat a single
  closed port as a service problem.
- Snapshot the VMware guest first; a broken array/config is rolled back by
  `vmrun revertToSnapshot <vmx> acceptance-green-20261212`, not rebuilt.
- The physical SanDisk is shared between the VMware and VirtualBox guests —
  only one can hold it at a time.

## 8. Reporting rule

Guest evidence is written into `docs/ACCEPTANCE.md` under a dated section with
the guest identity (VM, OS, kernel, hostname), the commit under test, both
binary sha256 sums, the suite table (command, exit, verdict, what it showed),
and the environment-limit list. A summary line must state
`Guest gate: PARTIAL — n PASS / n FAIL / n env-limited` or `FULL`. The same
counts go into the kanban card and `/workspace/personal/cross-im/task-status.md`.
