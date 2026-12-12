# Native hardware and system reports

These tests run the built CLI over HTTPS and compare its output with observations made inside the same Unraid guest. The agent and CLI run as separate processes. The read suite covers hostname, uptime, clock, process identities, PCI, kernel modules, sensors, USB and the absent-UPS response.

## Disposable release-kernel guest

Run both commands at the repository root after installing the [Docker acceptance prerequisites](../docker/README.md). Supply the official Unraid 7.4.1 x86_64 release ZIP through `UNRAID_ZIP`.

```sh
python3 tests/e2e/docker/run.py --device-fixture absent --log native-absent.log
python3 tests/e2e/docker/run.py --device-fixture present --log native-present.log
```

The absent run boots without the test peripherals. The present run adds a virtual USB keyboard and a virtual NVMe controller with a SMART temperature sensor. The controller has no disk image or namespace. The test matches the keyboard and controller by their fixture serials, then compares the CLI results with the guest's sysfs observations. The kernel's built-in driver index comes from the verified release archive. Loaded driver names come from the running kernel.

The same disposable guest exercises `hardware.cpu.pinning.update` on a container that starts with two available CPUs. The test restricts it to one CPU, then restores both. It checks the target's cgroup, Docker's configuration, the DockerMan template and the sibling's unchanged CPU mask.

## Set and restore the clock in a diskless release-kernel guest

Run from the repository root with Go, Python 3.11+, 7-Zip, OpenSSL and QEMU installed. The runner verifies the Unraid 7.4.1 ZIP and boots the official kernel and `/bin/date` in a new 512 MiB guest with a private RTC. Supply the local ZIP path.

```sh
python3 tests/e2e/native/system-clock.py --archive /path/to/unRAIDServer-7.4.1-x86_64.zip
```

The guest checks its PID 1, QEMU identity, release, boot marker and RAM root before starting the native Agent. A loopback TLS CLI requests a 40-second advance and restores the original realtime plus elapsed monotonic time. The test compares both changes with independent `clock_gettime`, `/bin/date` and `system.time.get` samples. Emhttp's `var.ini` and Dynamix's `[PTP]` settings are explicit test fixtures. With each synchronization setting enabled separately, a fresh plan and application of an earlier plan must both fail while the realtime clock continues normally.

## Read reports on an installed test VM

Use a test VM with an agent listening on guest loopback with a trusted TLS certificate, and a token scoped to target `host`. Grant reads for `system.info.get`, `system.time.get`, `hardware.pci.devices.get`, `hardware.processes.get`, `hardware.drivers.get`, `hardware.sensors.get`, `hardware.usb.get` and `hardware.ups.get`.

Build the test binary from the same checkout as the agent and CLI.

```sh
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go test -c -tags integration -o native-reports.test ./tests/e2e/native
```

Copy the binary into the approved test VM. Run it there with the CLI on PATH. Set `SSL_CERT_FILE` when the guest uses a private test CA.

```sh
UNRAID_NATIVE_E2E=1 \
UNRAID_NATIVE_URL=https://127.0.0.1:9443 \
UNRAID_NATIVE_TOKEN_FILE=/path/to/operator.token \
./native-reports.test -test.v -test.run '^TestNativeReports$'
```

Process checks include PID 1, the test parent (or test process when started directly by init), and any running Docker daemon. The release-kernel Docker suite requires dockerd. This invocation reads the existing configuration. The VM's kernel, procfs and sysfs provide the comparison data. USB and sensor results describe the hardware actually present. The absent-UPS check skips when it sees an active UPS service. A physical UPS or real drive requires its own measurements.

## One-shot host execution on the installed guest

Run `bash tests/e2e/native/host-exec.sh` as root inside the disposable Unraid 7.4.1 VM. Set `TEST_BOOT_DISK` and `TEST_BOOT_SERIAL` to the guest's boot device and its expected serial, and `TEST_CLI` to the matching CLI executable. The script starts the installed Agent executable with isolated test state and an ephemeral loopback TLS listener.

The fixture records each actual launch and verifies UID, GID and supplementary groups. The script checks both streams, exit 7, a deadline with no observed exit code, 64 KiB output truncation, and one launch after an identical retry. The read-only, insufficient-grant and unapproved-argv cases also send a direct HTTPS request and check for HTTP 403 and zero launches. The A5 success marker is `HOST_EXEC_ACCEPTANCE_PASS`. The subsequent cases check one native launch under concurrent and conflicting requests, then disconnect the client, interrupt the private Agent process, and recover the original unknown receipt after restart.


## Notification delivery on the installed guest

Copy `notification-receipt.sh` and `notification-recipient.php` from this directory to the same directory on the disposable VM. Run `bash notification-receipt.sh` there with the same `TEST_BOOT_DISK`, `TEST_BOOT_SERIAL` and `TEST_CLI` variables as the host execution test. The script creates a private mount namespace for notification settings and a network namespace with only loopback. Inside that environment, Unraid’s native notifier delivers events to a test inbox. The suite verifies pending delivery while the inbox is offline, then correlates accepted and rejected messages with their Agent receipts. The success marker is `NOTIFICATION_RECEIPT_ACCEPTANCE_PASS`.

## XFS check on an installed test VM

Run `TestNativeDiskFilesystemCheck` on the isolated 7.4.1 VM with its disposable XFS data disk already unmounted and the array started in maintenance mode. Use the local agent and matching CLI, and a token granting `storage.disk.filesystem.check.start` and `storage.disk.filesystem.check.cancel` for that disk's stable serial. The completed case compares the CLI's terminal receipt with the native checker exit and log fingerprint. The cancellation case requires a filesystem large enough for the checker to remain active through the cancel request. It verifies worker exit and refreshes the original run.

Set `TEST_BOOT_DISK` and `TEST_BOOT_SERIAL` to the expected guest boot device and serial. Set `UNRAID_NATIVE_FSCHECK_DISK` to the separate data disk's stable ID, then run the native test binary with the same HTTPS origin, token file and test CA as the read suite.

```sh
UNRAID_NATIVE_FSCHECK_E2E=1 ./native-reports.test -test.v -test.run '^TestNativeDiskFilesystemCheck$'
```

## Local profile and unavailable-hardware preflight

The installed 7.4.1 guest can run the following additional checks using a private agent on guest loopback. Supply the absolute path to its matching CLI. The script reads the sanitized hardware profile through HTTPS, compares the nodes with native lshw, and checks a denied read. It requests a governor, VFIO or SR-IOV plan only when sysfs shows the corresponding hardware is absent. The script checks the private run store is empty before removing its temporary state.

```sh
UNRAID_HARDWARE_READ_E2E=1 TEST_CLI=/path/to/unraid-cli bash tests/e2e/native/hardware-readonly.sh
```

## System workflows on the installed development guest

The system suite uses the dedicated Unraid 7.4.1 VM with disks identified by serials `DEVBOOT1` and `DEVDATA1`. Start its native Agent with a private state directory and a test certificate on guest loopback port 19445. The policy grants writes only to the system domain. For the official host read, configure the Agent's `UNRAID_GRAPHQL_API_KEY_FILE` with a private key file granting `INFO:READ_ANY`.

Issue an operator token for `system.info.get`, `system.time.get`, `system.logs.{list,get,delete}`, `system.notifications.{list,hide,archive,delete}`, `system.tasks.{list,get,log,cancel,dismiss,clear}` and `system.diagnostics.export`. Each brace entry denotes a separate action ID. Notification and task targets are generated during the test. Build the native test executable using the command above. Run this inside the guest with the installed CLI and its test CA.

```sh
export UNRAID_NATIVE_SYSTEM_E2E=1
export UNRAID_NATIVE_URL=https://127.0.0.1:19445
export UNRAID_NATIVE_CLI=/path/to/unraid-cli
export UNRAID_NATIVE_TOKEN_FILE=/path/to/system-test.token
export SSL_CERT_FILE=/path/to/test-ca.pem
./native-reports.test -test.v -test.run '^TestNativeSystem(Management|TaskCancel|DiagnosticsIsolation)$' -test.timeout 10m
```

For the time-zone round trip, issue a token scoped to `system.time.settings.update` on `host`. With NTP running and the same environment variables, run `bash system-timezone.sh` during a dedicated settings window. It checks the operating system's civil offset, the zoneinfo link, saved and active zone, monotonic time, unchanged NTP peers, receipt replay and restoration of the original configuration bytes.

The suite creates a browser-only notification, temporary logs and its own native tasks. It checks file contents and modes, process-group exit, cancellation replay, and the downloaded diagnostic ZIP. Run it when the native task queue has no active work or terminal tasks approaching upstream expiry. [Management](system_management_test.go) · [Cancellation](system_task_cancel_test.go) · [Diagnostics](system_diagnostics_test.go)

The settings test creates an Agent in its own guest mount, network and PID namespaces. It exercises installed helpers and temporary instances of rsyslogd and PHP-FPM. It verifies local UDP delivery, a FastCGI response after reload and the outer configuration files. Run it inside the same guest with absolute paths to the executables.

```sh
UNRAID_NATIVE_SYSTEM_E2E=1 \
UNRAID_NATIVE_AGENT=/path/to/unraid-agent \
UNRAID_NATIVE_CLI=/path/to/unraid-cli \
bash system-private-settings.sh
```

The credential file permission check runs separately on an 80 MiB temporary FAT32 image. Build the test with `CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go test -trimpath -c -tags=integration -o disk.test ./internal/disk`. On the isolated guest run `UNRAID_SETTINGS_FAT_E2E=1 TEST_DISK_BINARY="$PWD/disk.test" bash settings-fat.sh`. The same candidate must preserve the existing bytes on a group-readable mount and publish the new bytes on an owner-only mount.

## Storage with the installed array stopped

Run `storage-stopped.sh` as root on the disposable 7.4.1 guest with its two fixture serials, an unassigned and unsigned 8 GiB ATA disk, an empty parity slot, and no existing per-disk SMART settings file. It also accepts the four named virtual storage test disks and checks their SMART identities against the native inventory. Supply the candidate binaries by absolute guest path.

```sh
UNRAID_STORAGE_STOPPED_E2E=1 TEST_AGENT=/path/to/unraid-agent TEST_CLI=/path/to/unraid-cli bash tests/e2e/native/storage-stopped.sh
```

The script compares HTTPS reports with emhttp, mdcmd, smartctl and the native parity history. It issues non-destructive ATA extended and short self-tests and verifies each new native history record. It changes and restores the shutdown timeout and a SMART alert threshold. The test creates an empty two-slot pool, assigns and releases the scratch disk, changes and restores its pool comment, then removes the pool. It also assigns and releases the same disk on the empty parity selector while the filesystems remain stopped. The suite verifies the original disk settings, neighbor assignments, sector-write counters, disk signatures and boundary bytes. Missing native prerequisites must reject the negative plans. The success marker is `STORAGE_STOPPED_ACCEPTANCE_PASS`.

### Array lifecycle on a registered guest

`storage-array-lifecycle.sh` requires the licensed disposable 7.4.1 internal-boot guest with one initialized XFS data disk (`CLIDATA2` in slot `disk1`), no parity or data pool assignments, and a clean stopped array. Configure the TLS CA, loopback CLI origin, binary and token through `SSL_CERT_FILE`, `UNRAID_NATIVE_URL`, `UNRAID_NATIVE_CLI` and `UNRAID_NATIVE_TOKEN_FILE`. Grant `storage.array.start`, `storage.array.stop` and `storage.array.maintenance_mode.start` on the host and grant maintenance mode on the assigned disk ID. Run `UNRAID_ARRAY_LIFECYCLE_E2E=1 bash tests/e2e/native/storage-array-lifecycle.sh`. The test checks native md and emhttp state, the XFS mount, the boot pool and each receipt, then stops the array again. This installed sequence is awaiting trial registration.

## Coordinated clock, reboot and poweroff on the dedicated VM

Run `python3 tests/e2e/native/system-power.py PHASE --lab "$TEST_LAB" --run-dir "$TEST_RUN"` from the Mac checkout. Use a dedicated private run directory under the lab directory. The lab supplies `guest-access/local-ssh`, a root SSH helper bound to the guest's forwarded loopback port, and `dev-monitor.sock`, the QMP socket. The running QEMU must use writable qcow2 drives `osdisk` and `data` backed by `dev-internal-boot.qcow2` and `dev-storage.qcow2` in that directory. The installed 7.4.1 guest must report `DEVBOOT1` and `DEVDATA1`, with the `flash/boot` dataset on its virtual NVMe boot drive. Reserve guest loopback port 19445. Keep the array stopped across boots. For release acceptance, pass `--package-dir /path/to/dist` to `prepare` so the tested Agent and CLI match the packaged checksums. Subsequent phases reuse those bytes.

1. Run `prepare` to build the matching CLI and Agent and create private state on the guest boot dataset. It writes the candidate binary hashes and guest boot ID to the host journal.
2. For manual clock acceptance, wait for all other tests, outstanding plans, credential operations and monitored jobs on this VM to finish. Run `clock` before the power phases. The driver records the original NTP mode, active daemon state, peer digest and wall clock relative to Linux's monotonic clock. It uses the CLI to switch to manual mode where needed, advance by 60 seconds, restore the original clock trajectory and restore NTP. After a lost session use `clock-restore` on the same boot. Native emergency restoration is recorded as a failed acceptance attempt.
3. Run `reboot` once the exclusive guest window begins. After the guest returns, run `after-reboot`. It reopens the original private state and checks the request ID, run ID and both real boot fingerprints.
4. Run `shutdown`. Wait for it to record the guest-initiated QMP shutdown and the terminal power state. The coordinator can then cold-start the same VM with the same qcow2 files and firmware state. Run `after-coldboot` once SSH returns. The Agent preserves the original shutdown receipt as `unknown`. The host journal supplies the external poweroff observation and the new guest boot ID.
5. Run `cleanup` after the last verified power transition. A run dedicated to reboot can finish after `after-reboot`. It removes the dedicated guest Agent, token and state. The host journal retains the results. `status` shows the recorded phase and receipts.

A power dispatch records the request before invoking the CLI. If it loses the event, the journal stays incomplete and blocks a second dispatch. A fresh run directory represents a separate acceptance attempt.

## Signature removal from a disposable data disk

`storage-wipe-slot.sh` requires the designated six-disk 7.4.1 guest, stopped filesystems and the completely zero-filled 2 GiB `CLIDATA2` among the unassigned devices. Check the QEMU disk backing files against the lab manifest before running it. The wrapper checks serials, sizes and kernel disk generations, exposes an empty data slot through the stock Slots selector if needed, then assigns the fixture through the CLI. The inner `storage-wipe.sh` rechecks the complete inventory and the assigned emhttp slot. It stages one 4 KiB swap header, calls `storage.disk.wipe` with a disk-scoped token, independently checks `wipefs` and `blkid`, then restores and compares all 2 GiB with zero. It compares neighbor assignments, configuration and each non-boot neighbor's write and discard counters.

```sh
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -o wipe-page ./tests/e2e/native/testdata/wipe-page
# Copy the helper, binaries, and the three storage-wipe*.sh scripts to the six-disk guest.
UNRAID_STORAGE_WIPE_E2E=1 TEST_AGENT=/path/to/unraid-agent TEST_CLI=/path/to/unraid-cli TEST_WIPE_PAGE=/path/to/wipe-page bash tests/e2e/native/storage-wipe-slot.sh
```

The wrapper collects CLI receipts for assignment, signature removal and unassignment. It restores the original slot count, assignments and disk configuration before printing `STORAGE_WIPE_SLOT_ACCEPTANCE_PASS` and exiting zero. If a dispatched wipe cannot be confirmed terminal, inspect the reported recovery page and request ID before any further disk operation.

### ACPI power-button policy

On the designated installed guest, supply absolute paths to the tested Agent and CLI in `TEST_AGENT` and `TEST_CLI`. In an exclusive power-management window, run `UNRAID_ACPI_BUTTON_E2E=1 bash hardware-power-button.sh run UUID` with a fresh UUID. The test saves the original Dynamix file on the guest’s persistent test filesystem, verifies the installed event route and handler, and obtains a scoped CLI receipt for `ignore`.

The controller waits for `READY_ACPI_IGNORE UUID BOOT_ID`, independently checks the guest identity and effective ignore setting, and then sends one short ACPI power-button event to that VM. The runner compares the kernel-facing acpid event stream, the native handler’s syslog message and its debounce stamp, checks the boot ID and WebUI, and restores the default and original file bytes and metadata. If the run exits after announcing readiness with an uncertain outcome, finish disarming the controller, then run `UNRAID_ACPI_BUTTON_E2E=1 UNRAID_ACPI_BUTTON_DISARMED=1 bash hardware-power-button.sh restore UUID`. The recovery command checks the complete configuration against the expected test files before restoration. [Guest assertions](hardware-power-button.sh)
