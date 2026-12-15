# Action coverage

[Current acceptance by action](ACCEPTANCE.md) includes tested scope and remaining work. [Identity permissions](IDENTITY-ACCESS.md) and [boot backups](FLASH-BACKUP.md) describe their prerequisites.

The installed guest verified management-port migration and watchdog recovery, TLS replacement, SSH and FTP transitions, native SMB and NFS service changes with SMB3 and NFSv4.1 clients, static addressing and VLAN traffic on two emulated Ethernet devices, bridge and bond changes, persistent PCI interface naming across three boots, dual-stack route recovery and remote-client protection, include/exclude changes to WebUI listeners, proxy forwarding, AD join and leave against a disposable domain controller, WireGuard handshakes and Tailscale installation through its native plugin manager. Each result identifies the native components and test fixtures used. [Network evidence](NETWORK-COVERAGE.md)

[The 7.4.1 operation inventory](INVENTORY.md) tracks all 217 handoff rows, their expected native observations and additional management surfaces found during source review.

The VM evidence table includes power transitions, external snapshot chains, driver media and the limits of the native fixtures. The array and pool table lists every disk participating in each topology operation and its required grant. [Virtual machines](VM-COVERAGE.md) · [Array, slot and pool operations](STORAGE-TOPOLOGY.md)

See the [per-action Docker scope](DOCKER-COVERAGE.md). The [Docker Engine E2E suite](../tests/e2e/docker/README.md) exercises the release kernel, dockerd, DockerMan files and CLI over TLS. Whole-system plugin installation and array-dependent workflows have separate acceptance evidence.

The following table retains the early milestone cases and selected hardware updates. The [complete acceptance table](ACCEPTANCE.md) records later observations for every domain.

| Domain | Action ID | Effect | Target | Backend | Mock-tested | Real-NAS-tested |
| --- | --- | --- | --- | --- | --- | --- |
| docker | `docker.inspect.get` | read | full container ID | Docker Engine inspect | yes | no |
| docker | `docker.lifecycle.start` | write | full container ID(s) | Engine start + inspect running state | yes | no |
| docker | `docker.lifecycle.stop` | write | full container ID(s) | Engine stop + inspect exited state | yes | no |
| docker | `docker.lifecycle.restart` | write | full container ID(s) | Engine restart + inspect running state and changed start time | yes | no |
| system | `system.exec.host` | exec | host | exact local argv allowlist + bounded Linux process | yes | no |
| system | `system.info.get` | read | host | GraphQL or local OS hostname and uptime; agent build version | yes | no |
| hardware | `hardware.sensors.get` | read | host | hwmon input readings and explicit absence | yes | 7.4.1 VM, one hwmon reading |
| hardware | `hardware.usb.get` | read | host | USB vendor/product identifiers and explicit absence | yes | 7.4.1 VM, two virtual USB controller/root-hub records |
| hardware | `hardware.ups.get` | read | host | NUT upsc on localhost, or local apcupsd PID and apcaccess status | yes | 7.4.1 VM, absent service and [stock apcaccess with a loopback NET test UPS](../tests/e2e/native/hardware-power.sh) |
| hardware | `hardware.ups.config.update` | write | host | APC plugin configuration, daemon identity, shutdown hook and UPS status when enabled | yes | [7.4.1 VM, stock APC scripts and running NET driver with an isolated test UPS](../tests/e2e/native/hardware-power.sh) |
| hardware | `hardware.cpu.governor.update` | write | host | Saved powermode and scaling governor for each observed CPU | yes | preflight only, 7.4.1 VM with no CPU frequency driver |
| hardware | `hardware.power.button.update` | write | host | Power-button behavior read back from the powermode section in dynamix.cfg | yes | 7.4.1 VM, saved ignore setting and verified restoration in a private namespace |
| hardware | `hardware.cpu.isolation.update` | write | host | Normal boot entries, kernel command line and effective isolated CPUs in sysfs, verified against the new boot ID | yes | [7.4.1 VM, CPU 1 confirmed after reboot and original state restored after cold boot](../tests/e2e/native/hardware-isolation.sh) |
| hardware | `hardware.cpu.pinning.update` | write | full container ID or vm:UUID | Docker CPU set and managed template, or persistent libvirt definition and active vCPU pins | yes | [7.4.1 private Engine, cgroup pinning, inheritance and restoration](../tests/e2e/docker/cpuinherit_test.go) |
| hardware | `hardware.pci.devices.get` | read | host | Per-address PCI identifiers, class, IOMMU group and live driver from sysfs | yes | 7.4.1 VM, PCI devices matched sysfs |
| hardware | `hardware.pci.vfio.update` | write | pci:BDF | Boot binding configuration and observed driver. A pending binding requires a new boot ID | yes | 7.4.1 VM, preflight refused initially absent IOMMU and later a dedicated PF in configured bond membership |
| hardware | `hardware.sriov.update` | write | pci:BDF | PF count and VF identities, or one VF driver and MAC. Readback includes saved settings | yes | [7.4.1 VM, PF created VF0 and saved count 1. Bond membership blocked VF driver/MAC preflight](../tests/e2e/native/hardware-pci.sh) |
| hardware | `hardware.drivers.get` | read | host | modules.order, modules.builtin and currently loaded modules from /proc/modules | yes | 7.4.1 VM, module indices and live driver list matched |
| hardware | `hardware.drivers.rebuild` | write | host | Stock SysDriversInit.php rebuilds the driver index. A freshly written and parsed index supplies the count and digest | yes | [7.4.1 VM, stock PHP builder rebuilt 1,600 verified module records in a private cache](../tests/e2e/native/hardware-drivers.sh) |
| hardware | `hardware.processes.get` | read | host | PID, process name and state from /proc/*/status | yes | 7.4.1 VM, PID 1 and 2 matched procfs |
| hardware | `hardware.hardware_profile.get` | read | host | Locally collected and parsed lshw -xml -sanitize -quiet output | yes | 7.4.1 VM, 33 sanitized lshw nodes in 13 classes |
| identity | `identity.credential.set` | write | user | passwd identity check + scoped ephemeral credential vault | yes | no |
| identity | `identity.share_access.update` | write | user and each share | staged share cfg generation + atomic exchange | yes | no |
| identity | `identity.users.get` | read | user | /etc/passwd (names only) | yes | no |
| network | `network.interfaces.get` | read | host | ip -j address | yes | no |
| network | `network.routes.get` | read | host | ip -j route | yes | no |
| network | `network.settings.get` | read | host | ident.cfg and emhttp network.ini | yes | no |
| network | `network.settings.update` | write | host | ident.cfg and emhttp network.ini | yes | no |
| shares | `shares.config.get` | read | share | allowed fields in share cfg | yes | no |
| shares | `shares.config.update` | write | share | allowed fields in share cfg | yes | no |
| shares | `shares.files.list` | read | share | opened share root under /mnt/user | yes | no |
| shares | `shares.list.get` | read | share | share config directory | yes | no |
| software | `software.language.check_updates` | write | plugin | language manager refreshes cached XML; versions and SHA-256 in receipt | yes | no |
| software | `software.os_update.check` | read | host | installed version + local update cache | yes | no |
| software | `software.plugin.check_updates` | write | plugin | plugin manager refreshes cached manifest; versions and SHA-256 in receipt | yes | no |
| software | `software.plugin.install` | write | plugin | digest-pinned local manifest + plugin manager | yes | no |
| software | `software.plugin.remove` | write | plugin | digest-pinned local manifest + plugin manager | yes | no |
| software | `software.plugins.get` | read | plugin | installed plugin manifests | yes | no |
| storage | `storage.array.status.get` | read | host | emhttp var.ini | yes | no |
| storage | `storage.disk.list.get` | read | disk | disks.ini + smartctl JSON | yes | no |
| storage | `storage.disk.spinup` | exec | stable disk ID | emcmd on the resolved slot and disks.ini standby readback | yes | no |
| storage | `storage.disk.spindown` | exec | stable disk ID | emcmd on the resolved slot and disks.ini standby readback | yes | no |
| storage | `storage.disk.settings.update` | write | stable disk ID, pool and affected members for a pool disk | Bound slot index and serial, emcmd changeDisk, and configuration readback from disks.ini | yes | no |
| storage | `storage.disk.smart.test.start` | write | stable disk ID | ATA, SCSI or NVMe identity and observed short or long self-test activity | yes | no |
| storage | `storage.disk.smart.test.abort` | write | stable disk ID | Self-test abort and matching native log evidence | yes | no |
| storage | `storage.disk.smart.settings.update` | write | host or stable disk ID | Persistent monitor attributes, controller options and per-disk temperature thresholds | yes | no |
| storage | `storage.disk.settings.global.update` | write | host | Saved disk and display policy plus runtime readback for emhttp-managed fields | yes | no |
| storage | `storage.trim.run` | exec | named SSD pool | Filesystem identity, worker exit, and FITRIM byte count or new ZFS completion for each device | yes | no |
| storage | `storage.trim.settings.update` | write | host | Saved Dynamix settings, generated SSD TRIM schedule and installed root cron entries | yes | 7.4.1 VM, weekly and disabled |
| storage | `storage.parity.schedule.update` | write | host | Saved Dynamix settings, generated parity check and optional pause and resume cron entries | yes | 7.4.1 VM, weekly non-correcting and disabled |
| storage | `storage.parity.start` | write | host | mdcmd check / nocheck / status | yes | no |
| storage | `storage.parity.status` | read | host | mdcmd check / nocheck / status | yes | no |
| storage | `storage.parity.stop` | write | host | mdcmd check / nocheck / status | yes | no |
| storage | `storage.disk.btrfs.scrub.start` | exec | disk | Scoped foreground scrub worker and filesystem status | yes | no |
| storage | `storage.disk.btrfs.scrub.cancel` | exec | disk | Scoped cancel and scrub status | yes | no |
| storage | `storage.disk.btrfs.balance.start` | exec | disk | Scoped foreground balance worker and filesystem status | yes | no |
| storage | `storage.disk.btrfs.balance.cancel` | exec | disk | Scoped cancel and balance status | yes | no |
| storage | `storage.disk.zfs.scrub.start` | exec | disk | Foreground zpool scrub and pool scan readback | yes | no |
| storage | `storage.disk.zfs.scrub.cancel` | exec | disk | Scoped cancel and canceled scan record | yes | no |
| storage | `storage.disk.zfs.upgrade` | write | disk | Explicit confirmation and feature-state readback | yes | no |
| storage | `storage.pool.maintenance.start` | exec | pool or disk | Selected filesystem workflow with run-bound worker evidence | yes | no |
| storage | `storage.pool.maintenance.stop` | exec | pool or disk | Verified termination on the selected filesystem | yes | no |
| storage | `storage.pool.maintenance.status` | read | pool or disk | Current filesystem job and native progress | yes | no |
| system | `system.diagnostics.export` | read | host | selected system files + protected artifact store | yes | no |
| system | `system.notifications.list` | read | host | local notification records / notify script | yes | no |
| system | `system.notifications.send` | external | host | local notification records / notify script | yes | no |
| system | `system.time.get` | read | host | OS clock; date -s + readback | yes | no |
| system | `system.time.set` | write | host | OS clock; date -s + readback | yes | no |
| vm | `vm.lifecycle.start` | write | vm | virsh start / shutdown + domstate | yes | no |
| vm | `vm.lifecycle.stop` | write | vm | virsh start / shutdown + domstate | yes | no |
| vm | `vm.list.get` | read | vm | virsh list --all --uuid | yes | no |
| vm | `vm.snapshot.create` | write | vm | virsh snapshot-create-as + snapshot-list | yes | no |

**Evidence.** `internal/server/domains_test.go` exercises all 34 M2a actions through authenticated HTTP using stateful fakes, including target denial before adapter invocation, validation, preflight, write evidence and replay. Dedicated cases cover atomic batch failure, path escapes, credential scope and diagnostic downloads. `internal/adapters/native_files_test.go` uses temporary files to check config generations, symlink confinement and plugin approvals. `internal/adapters/native_tools_test.go` checks argv and readback using scripted tool replies, not real host tools.

The M1 tests also exercise a compiled CLI over TLS, a synthetic Docker socket and harmless local subprocesses. These are workflow and adapter tests, not an audit of every native management action. The two GraphQL reads have been exercised against a live Unraid 7.4.1 API; no plugin installation or full action audit has been validated on a NAS.

### Storage maintenance evidence

`TestNativeTrimDurableCompletion` exercises XFS, Btrfs and ZFS fixtures, including replacement disks, rotating media and mismatched completion evidence. `TestNativeStorageSchedules` compares saved settings, generated job files and installed cron entries. SMART and disk-setting fixtures verify stable identities and native configuration readback. The authenticated HTTP cases cover target denial, stale plans, idempotent execution and TRIM observation across an agent restart.

In the installed 7.4.1 VM, `TestNativeStorageSchedules` ran the CLI against the agent over HTTPS. The TRIM and non-correcting parity flows each installed a future weekly job and verified the resulting root crontab. Both were then disabled and the previous crontab was verified. No scheduled parity check or TRIM job ran during the test. To repeat on a disposable installed VM, build the native report test binary and set `UNRAID_NATIVE_SCHEDULE_E2E=1` with the same loopback URL, CLI and token-file environment. Run `-test.run ^TestNativeStorageSchedules$ -test.v` with a host token that allows the two schedule actions. The test skips existing active schedules and locally customized crontabs.

### Hardware evidence and remaining surfaces

The `TestDomainActions/hardware` HTTP cases cover all 15 inventory actions. The native adapter fixtures in `TestNativeHardware*`, `TestNativePower*`, `TestNativePCI*` and `TestNativeUPS` cover observations, unavailable devices and readback. For CPU isolation and VFIO, a pending run stays unknown until a later boot supplies matching evidence. A multi-endpoint VFIO request names every affected non-bridge function through `members`. Preflight binds the group and each target, and later lookups report the observed driver for each member.

Clearing an existing Docker CPU affinity requires the original container ID, an empty `cpus`, `recreate: true`, and the DockerMan template's container name in `template`. Authorization covers the pinning action on the old ID and `template:<name>`, plus `docker.container.update` on the old ID. The agent stages a replacement with the same image and mounts, checks the inherited cgroup mask, then records the old and new IDs and the template, mount and sibling digests. A changed writable layer, an unverified network or an unavailable cgroup prevents preflight. The old ID remains the authorization target for looking up the receipt.

The installed 7.4.1 VM ran `TestNativeReports` over HTTPS. It matched PCI devices, PID 1 and PID 2, one sensor reading and two virtual USB records. The 6.18.64-Unraid driver report matched 1,268 available modules, 299 built-ins and 34 loaded modules. The UPS reported that no device was available. Physical USB peripheral and UPS operations still need separate tests.

The whole-system hardware profile matched an independent `lshw -xml -sanitize -quiet` run for all 33 nodes across 13 classes. The test compared node classes, IDs, bus locations, vendors and products, checked serial redaction, and received HTTP 403 without the host grant. Preflight returned HTTP 502 with the agent's `backend` code for the governor, VFIO and SR-IOV changes. Guest sysfs showed no cpufreq governor, no IOMMU groups and no SR-IOV capacity on the selected PCI function. The private agent created zero action runs. [Read-only hardware test](../tests/e2e/native/hardware-readonly.sh)

The 7.4.1 Power Mode page offers the CPU driver's available choices from `powersave`, `ondemand` or `balance_power`, and `performance`. The agent saves the requested governor in the WebGUI configuration and checks every exposed CPU policy after the stock helper runs. The installed test VM exposed no scaling governor. A positive transition still needs a CPU frequency driver. [Upstream choices](https://github.com/unraid/webgui/blob/6ed056248a1ffa5d99f1bf4339aab43d50bddd68/emhttp/plugins/dynamix/PowerModeCpu.page#L47) · [Stock helper](https://github.com/unraid/webgui/blob/6ed056248a1ffa5d99f1bf4339aab43d50bddd68/emhttp/webGui/scripts/powermode) · [Boot-time settings](https://github.com/unraid/webgui/blob/6ed056248a1ffa5d99f1bf4339aab43d50bddd68/etc/rc.d/rc.cpufreq#L50)

In a later run the installed guest received a dedicated Intel 82576 physical function. The CLI created one virtual function and independently verified reciprocal PCI links and the saved and live counts. The configured management bond listed both interface names. VF driver and MAC preflight returned HTTP 502, the VF retained its native driver, and the only recorded run was the count change. The private NET UPS run exercised the stock daemon and scripts with a loopback test device. Physical UPS interaction still needs matching hardware. [PCI stages](../tests/e2e/native/hardware-pci.sh) · [UPS assertions](../tests/e2e/native/hardware-power.sh)

Additional 7.4.1 surfaces include the external hardware-profile upload and status flow in `HardwareProfile.page`, and disk temperature alarm settings in `DeviceInfo.page`. The hardware-profile row covers local collection. External delivery still needs separate evidence. The storage SMART settings and global disk settings rows cover per-disk and default temperature alerts.

## M2b backend and capability matrix

These are selection rules, not grants. The gateway checks authorization independently. A directory, socket or executable passing its probe does not prove the requested resource exists or the operation will succeed.

| Action(s) | Backend | Required snapshot keys / selection rule |
| --- | --- | --- |
| `system.info.get` | `auto`: GraphQL or local | Prefer a registered read with `graphql` available at API `4.37.12` or later on the verified API major. Use local for an unreachable service or an observed, unsupported API version. A missing observation, a reachable but rejected probe, or a failed selected query is not a reason to retry locally. |
| `docker.inspect.get`, `docker.lifecycle.*` | local Engine | `docker_socket` |
| `vm.*` | local libvirt | `virsh` |
| `storage.parity.*` | local | `mdcmd` |
| `storage.array.status.get`, `network.settings.get`, `system.notifications.list` | local | `/var/local/emhttp` |
| `storage.disk.list.get` | local | `/var/local/emhttp`, `smartctl` |
| `storage.pool.maintenance.*`, `storage.disk.btrfs.*`, `storage.disk.zfs.*` | local filesystem tools | Mounted-device records, findmnt and lsblk. Btrfs uses filesystem show and operation status. ZFS uses GUID, member, feature and scan readback. |
| `software.plugin.*`, `software.plugins.get` | local | `/boot/config/plugins` |
| Other actions | Action-specific | See the generated action’s `x-unraid-requires` and `x-unraid-backend`. Some reads can report absent hardware, including an unavailable UPS. |

Every non-read action also requires an available, versioned backend. Preflight stores `backend`, `native_version` (the local OS boot-generation digest) and the versions of the required capability keys, separately from per-target `versions`. First execution refreshes those facts. A missing requirement (`capability_unavailable` with `missing` keys), a different backend (`backend_changed`), or a changed backend or required-key version (`native_version_changed`) returns HTTP 422 before target dispatch. A probe timestamp alone does not invalidate a plan. Plans without a binding are rejected with 422; pre-M2b plan files are not migrated in v0.1.

### GraphQL operation evidence — Unraid 7.4.1 / official API 4.37.12

| Operation | Fields / evidence | Status |
| --- | --- | --- |
| `AgentVersion` (internal probe, not a public action) | `info.versions.core.api` | Implemented; synthetic version-response fixture and a live probe against 7.4.1 (`4.37.12+023a3ca0`). |
| `AgentSystemInfo` (`system.info.get`) | `info.os.hostname`, `info.time`, `info.os.uptime`; elapsed seconds derived from the two timestamps | Implemented; synthetic host-response fixture and a live query against 7.4.1. The response's `version` remains the agent build version. |
| Docker inspect and lifecycle | The tagged schema lacks the full Engine inspect evidence needed to bind the native resource version and verify start-time changes. | Inspect stays local; lifecycle changes and readback also use the Engine. No verified GraphQL equivalent. |
| Official key, SSO and onboarding actions | The identity backend defines fixed version-specific queries and mutations and checks the caller’s grants. | Key creation, one-time claim, permission update, deletion and provider listing have installed-guest evidence. [Identity evidence](IDENTITY-ACCESS.md) |
| Array, disk and VM status | The native adapters read emhttp, disk tools or libvirt for each resource. | The acceptance table identifies the adapter and independent observations for each action. |

`internal/backends/graphql/queries/7.4/` contains the two fixed documents; `testdata/7.4/` in that package contains their synthetic replies. `client_test.go` checks requests and translation; `internal/server/backend_test.go` checks selection, persisted pins and zero dispatch on drift. The two reads were also exercised against the installed Unraid 7.4.1 API (`4.37.12+023a3ca0`).

## Packaging and contract evidence (pre-release)

| Check | Evidence |
| --- | --- |
| A7 version gate | `make package-test` rejects Unraid `7.4.0` and installs `7.4.1` and `7.4.10` in a temporary root. |
| A7 install lifecycle | The installed plugin manager removed v0.1.0, installed a v0.0.0 test fixture, upgraded to v0.1.0 and reinstalled it. The Agent binary matched the candidate and the configuration and state digests survived. [Installed tests](../tests/e2e/plugin/README.md) |
| Package integrity | `dist/SHA256SUMS` records the package, plugin manifest, CA template, Linux executables and license notices. The package tests validate the local candidate before publication. |
| A8 OpenAPI | The installed guest passed OpenAPI 3.0.3 validation for 587 offline paths and 293 actions. The same token received 11 paths and one action in read-only mode and 16 paths and three actions in read/write mode. Earlier candidates had 577 paths and 288 actions, and 559 paths and 276 actions. [Document digests](ACCEPTANCE.md#environment-and-acceptance-gates) |
| A8 CLI and agent processes | An isolated Linux/amd64 guest running the 7.4.1 kernel used a test CA and a simulated Docker Engine Unix socket. Separate native agent and CLI processes verified host discovery, scoped stop, sibling isolation, rejection of an untrusted certificate, durable lookup after restarting the agent, and immediate token revocation. |
| Local policy administration | Agent command tests exercise concurrent token and policy changes, policy output, and plan invalidation. The TLS process test switched to Docker-only write access through the local policy command. |
| Manifests | The `.plg`, CA template and `ca_profile.xml` parse as XML in the offline package test. |
| Release gate | Packaging, tagging and publishing remain blocked until every in-scope action has implementation, simulated acceptance and the required real-NAS evidence. |



### Filesystem maintenance evidence

The maintenance endpoints accept a stable disk serial or an Unraid pool name. A request that names both needs both grants. Multi-device filesystems require a pool grant. Preflight binds the mount ID, filesystem UUID or pool GUID, member device paths and emhttp serials. The adapter repeats these checks before dispatch.

A start returns a durable run ID. A detached supervisor runs the native command in the foreground, captures its terminal status and records its exit code in the private run directory. Run lookup verifies the same pool and boot generation. The status action reports native progress for the currently selected filesystem. Btrfs balance uses full balance, and ZFS feature upgrades require explicit confirmation.

The local tests cover scoped HTTP requests, stale plans, member authorization, both scrub implementations, Btrfs balance, ZFS feature changes and operations whose native output cannot confirm success. The installed 7.4.1 guest ran native Btrfs scrub, cancellation, balance and conversion on two temporary loop devices with an isolated emhttp index. A release-kernel guest ran native ZFS mirror scrub and feature upgrade and verified the pool GUID, members and file digest. Live emhttp-managed mounts and installed-guest ZFS still need acceptance. [Per-action results and transcript digests](ACCEPTANCE.md#environment-and-acceptance-gates) [Native fixtures](../internal/adapters/native_storage_pool_test.go) · [Authenticated workflow tests](../internal/server/storage_pool_test.go) · [Upstream device operations](https://github.com/unraid/webgui/blob/6ed056248a1ffa5d99f1bf4339aab43d50bddd68/emhttp/plugins/dynamix/DeviceInfo.page)

| Additional 7.4.1 operation | Native evidence | Development VM |
| --- | --- | --- |
| `storage.pool.balance.convert.start` | Member-count check and fixed data/metadata conversion options, capture of all final block-group profiles under the run ID | Installed guest, two private Btrfs members, RAID1 data and metadata verified |
| `storage.pool.btrfs.balance.schedule.update` | Pool-bound native schedule, usage filter and installed cron row | Installed guest, hourly enable/disable and native installed root cron entry. Private two-device mount and fixture emhttp index. |
| `storage.pool.btrfs.scrub.schedule.update` | Pool-bound read-only scrub schedule, native configuration and installed cron row | Installed guest, weekly enable/disable and native installed root cron entry. Private two-device mount and fixture emhttp index. |
| `storage.pool.zfs.scrub.schedule.update` | Pool-bound native ZFS scrub schedule, native configuration and installed cron row | Release-kernel guest enabled, checked and disabled the monthly schedule, with sibling cron preserved. Installed guest pending. |

Conversion tests include member and profile changes between preflight and dispatch, an active balance reported with native exit code 1, and rejection of a partially converted filesystem. Schedule tests exercise apply, disable, stale configuration and a mismatch between the generated and installed cron entry. [Conversion fixtures](../internal/adapters/native_pool_convert_test.go) · [Schedule fixtures](../internal/adapters/native_pool_schedule_test.go)


### System workflows on Unraid 7.4.1

These checks ran through the CLI and native Agent over guest-loopback HTTPS on an installed Unraid 7.4.1 development VM.

| Actions | Independent observation |
| --- | --- |
| `system.info.get`, `system.time.get` | Official API 4.37.12+023a3ca0 returned the running guest release, hostname and uptime. The guest clock bounded the CLI timestamp. A private network namespace also exercised the local backend when the official API was unreachable. |
| `system.time.set`, `system.time.settings.update` | The installed guest switched from NTP to manual time, advanced 59.853 seconds against Linux monotonic time, restored the initial trajectory within 0.177 seconds, and re-enabled the original NTP service and peers. All four CLI receipts succeeded. |
| `system.identification.update` | The installed guest changed and restored the server description through the native management daemon. Both CLI receipts matched authenticated run lookups. The original configuration bytes, server name, model, kernel hostname and stopped array were verified. |
| `system.notifications.list`, `hide`, `archive`, `delete` | Native browser-only delivery created a unique record. The test observed its unread mode change, unchanged archive bytes after archive, and absence after deletion. |
| `system.tasks.list`, `get`, `log`, `clear`, `dismiss`, `cancel` | Native TaskQueue rows and logs matched scoped reads. Clearing two rows preserved a third. Cancelling a running sleep task removed its process group and produced a persistent confirmed receipt on lookup and replay. |
| `system.logs.list`, `get`, `delete` | The CLI returned exact sizes and the last 128 KiB of plain and gzip fixture logs. Deletion removed a test-owned WebGUI download ZIP. |
| `system.diagnostics.export` | The CLI downloaded a native ZIP containing the guest release, host PID 1 and host interfaces. The temporary-file canary, Nginx PID and flash archive inventory were preserved. A second subject with the same action and target grant received HTTP 403 for the first subject's artifact. |

Additional checks ran in private guest namespaces with the installed WebGUI helpers, private configuration mounts, and their own processes.

| Actions | Observed setting or service |
| --- | --- |
| `system.display.settings.update`, `system.language.update` | The saved display unit changed and selecting the default language cleared the locale override. |
| `system.notifications.settings.update`, `system.notifications.agents.update`, `system.smtp.update` | The generated cron schedule was installed and removed. The helper enabled and disabled the test's notification agent. The generated SMTP configuration contained the requested mailhub, port and TLS mode. |
| `system.php.settings.update`, `system.syslog.settings.update` | A live PHP-FPM worker returned the new setting over FastCGI after reload. A private rsyslogd delivered the test message to a loopback UDP listener. |
| `system.time.settings.update`, `system.console.settings.update` | PTP mode and clock-source settings were saved with synchronization disabled. The PTP service reported stopped. Bash history persistence created the expected boot-config file and link, then restored a local history file when disabled. |

The diagnostic archive identifies collection limits. USB reporting uses cached sysfs descriptors. SMART reporting covers direct PCI NVMe and ATA devices and skips standby ATA disks. External lookups, daemon socket calls and third-party diagnostic scripts are disabled. The installed guest synchronized with a private unicast NTP source and reached PTP SLAVE with an identified private grandmaster and software timestamps. External UTC accuracy, hardware PTP timestamps, and changing the server name or model remain open. [Peer assertions](../tests/e2e/native/system-time-peers.sh) With NTP running, a timezone round trip verified native date offset, the localtime link and the restored configuration bytes. [Timezone assertions](../tests/e2e/native/system-timezone.sh) On native tty0/tty1, keyboard layout and screen blanking round trips were verified through kernel readbacks. The installed guest verified a reboot with a QMP reset, a new boot ID and a succeeded original receipt. Shutdown produced a QMP shutdown and process exit. After cold boot from the same overlay, the Agent retained its original unknown shutdown receipt. [Power assertions](../tests/e2e/native/system-power.py) External notification delivery has separate receipt tests. [System acceptance commands and tests](../tests/e2e/native/README.md#system-workflows-on-the-installed-development-guest)
