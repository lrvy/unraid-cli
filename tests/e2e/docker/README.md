# Docker Engine acceptance on Unraid 7.4.1

From the repository root, point the runner at the official x86_64 release ZIP. It builds the agent and CLI from the checkout, boots a disposable guest and runs the CLI against the agent over TLS.

```sh
UNRAID_ZIP=/path/to/unRAIDServer-7.4.1-x86_64.zip python3 tests/e2e/docker/run.py --log docker-acceptance.log
```

Install Python 3.11 or later, the Go version in `go.mod`, 7-Zip with SquashFS and Zstandard support (`7zz` or `7z`), and `qemu-system-x86_64` with its matching firmware. Once those and the release ZIP are available locally the runner works offline. Use `QEMU` for a custom emulator executable and `QEMU_DATA_DIR` for its firmware directory. A custom QEMU build may also need its host shared libraries on the loader path.

The ZIP SHA-256 is `3372cf69676d28c31e9e92e2d6f9ebfe51b8fdabfe23d965a059a090a516c3b7`. The runner verifies the ZIP and its kernel and archive members. It extracts eight Docker runtime executables and the LLC, STP, bridge and veth kernel modules. It verifies each extracted executable and module against a pinned digest. This release includes kernel `6.18.64-Unraid`, Docker Engine `29.8.2`, containerd `2.3.6` and runc `1.5.2`. [Official release metadata](https://releases.unraid.net/json?includePublic=1)

The guest uses two virtual CPUs, 1280 MiB RAM and an initramfs. QEMU attaches no host disks, shared filesystems or network adapters. Guest loopback carries the agent TLS connection and a temporary read-only OCI registry. Docker uses its Unix socket, the VFS storage driver, two labeled test containers and a named volume. All test credentials and Docker state live in guest memory.

The dual-stack image replacement test runs in a private mount namespace so it can record the Engine’s start response for the failing candidate. The rest of the suite connects directly to the daemon, including the tests that read Docker exec output streams.

| Area | What the test verifies |
| --- | --- |
| Container reads | Inspect, stdout and stderr logs, stats and size for the selected container. |
| Container command | Check successful and nonzero exit, capped output, enforced deadline and process termination. Count native exec events for scoped grants and denied requests. |
| Container lifecycle | Pause, unpause, stop, start, restart and removal. A scoped token cannot stop a sibling. Receipt replay preserves later native state, and the named volume survives removal. |
| Images | Pull from the guest-local registry, list by ID and remove the expected image. A sibling image survives. |
| Networks | Create local IPv4 and dual-stack bridges, check Engine-assigned and explicit IPv6 pools against the kernel, retain isolation on partial updates and restore the previous pool after a conflicting replacement. |
| Batch operations | Stop, start, pause and unpause both fixture containers. A single-target grant is denied before either container changes. |
| Container deployment | Create a running instance and apply two rebuilds. An omitted CPUset preserves the runtime pin. An empty CPUset restores the guest's effective CPUs. Verify both through Engine and procfs, and check preservation of restart policy, memory and the observed swap limit. Pull a new image and apply a cached update at the expected digest. |
| Image updates on multiple bridges | Update an image on two dual-stack bridges. Check that one endpoint retains its fixed IPv4, IPv6 and MAC addresses while the other receives Engine-assigned addresses. Compare Engine membership with the process interfaces and gateway routes, and verify that a peer on both bridges keeps its endpoints through replacement and rollback. Exercise the built-in bridge plus a custom bridge, scoped refusals and receipt replay. The release guest checks the failed Engine start response for the candidate’s immutable ID and missing executable, then verifies that the previous image is running with its attachments. The installed-private check reads the candidate’s native inspect error during rollback. |
| Volumes | Scope creation, list, and non-forced removal to a separate named volume. Verify its creation label and the original fixture volume. |
| DockerMan configuration | Save, list and delete a user template. Enable, delay and disable autostart for a real container. Read back native configuration files created in the guest. |

The [native report suite](../native/README.md) compares hardware and system reads with procfs and sysfs in the same guest. Use `--device-fixture present` to add an emulated USB keyboard and a diskless NVMe temperature sensor. The default `absent` run checks the empty-device responses. Both runs verify CPU pinning through Engine, cgroup and DockerMan template readback.

Select an accelerator with `--accel auto|hvf|kvm|tcg`. Automatic selection uses HVF on Intel macOS, KVM on x86_64 Linux when accessible, and TCG otherwise. TCG emulates the guest CPU in software and takes longer. [QEMU system accelerators](https://www.qemu.org/docs/master/system/introduction.html#virtualisation-accelerators)

The runner exits successfully only when the guest reports `DOCKER_ACCEPTANCE_PASS`. Pass a new filename to `--log` to retain the serial transcript. The evidence covers the native Engine and DockerMan file formats in this disposable boot. Validating array-backed persistence, DockerMan startup after reboot, or the installed WebGUI requires a separate full Unraid VM.


## Installed 7.4.1 development guest

Build the Linux binaries and the offline container image on the host. The output directory must be new. The builder prints a SHA-256 manifest for the bundle.

```sh
PYTHONDONTWRITEBYTECODE=1 python3 tests/e2e/docker/installed-build.py /path/to/new-bundle
```

Transfer the bundle contents into a new directory matching `/tmp/unraid-engine-bundle.*` on the installed development guest. From that directory, run the following as root.

```sh
./installed-private.sh "$PWD"
```

The default run also exercises both README quick starts on their own short-lived containers. Set `UNRAID_ENGINE_SUITE=docker` for only the Docker suite, `UNRAID_ENGINE_SUITE=readme` for the README checks or `UNRAID_ENGINE_SUITE=catalog` for the scoped template repository check.

Set `UNRAID_ENGINE_SUITE=ipv6` to check dual-stack bridge creation, updates and deletion, then image replacement across two dual-stack bridges. This suite reads both address families from Engine inspect and the running container’s network namespace, observes the failed candidate’s OCI error during rollback, and checks that the original network inventory returns. A successful run ends with `INSTALLED_PRIVATE_ENGINE_IPV6_PASS`.

The runner verifies the installed OS, kernel and the dedicated guest's `DEVBOOT1` and `DEVDATA1` disk serials. It starts the distribution's Docker Engine with a private VFS data root, cgroup, Unix socket, DockerMan configuration tree and loopback network. The runner removes its temporary runtime when it exits. Array write invocations are intercepted and counted inside the fixture. The suite waits for an original five-minute plan to expire and checks the rejected request against Docker's native start events. A successful full run ends with `INSTALLED_PRIVATE_ENGINE_ACCEPTANCE_PASS`. Save the transcript alongside the bundle manifest.

The installed suite exercises the shipped Engine binary and the agent's DockerMan file operations. The array-managed Docker service, reboot persistence and installed WebGUI require separate acceptance.

## Docker stop timeout on the installed guest

On the dedicated 7.4.1 development guest, reserve the native emcmd test window while the array and its Docker service are stopped. Run the following from the checkout with matching Linux candidate binaries.

```sh
UNRAID_DOCKER_SETTINGS_E2E=1 TEST_AGENT=/path/to/unraid-agent TEST_CLI=/path/to/unraid-cli \
  bash tests/e2e/native/docker-settings-stopped.sh
```

The test issues a host-scoped token to a private Agent on loopback port 19469. It preflights and applies `docker.settings.update` twice through HTTPS, observes the installed emcmd helper and checks the receipt against the complete native configuration and stopped daemon state. On a fresh configuration, the effective Docker stop timeout goes from the release default of 10 seconds to 11 and back to 10. The script removes the temporary key when the original configuration omitted it. It verifies the original bytes, owner, group and permissions, then replays the earlier request and checks that the restored configuration remains in place. A passing run ends with `DOCKER_SETTINGS_STOPPED_ACCEPTANCE_PASS`.
