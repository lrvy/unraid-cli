# Storage pool acceptance on Unraid 7.4.1

From the repository root, supply the official x86_64 release ZIP to boot the storage test guest.

```sh
UNRAID_ZIP=/path/to/unRAIDServer-7.4.1-x86_64.zip python3 tests/e2e/pool/run.py --filesystem btrfs --log btrfs-acceptance.log
UNRAID_ZIP=/path/to/unRAIDServer-7.4.1-x86_64.zip python3 tests/e2e/pool/run.py --filesystem btrfs --balance-cancel --log balance-cancel.log
UNRAID_ZIP=/path/to/unRAIDServer-7.4.1-x86_64.zip python3 tests/e2e/pool/run.py --filesystem zfs --log zfs-acceptance.log
UNRAID_ZIP=/path/to/unRAIDServer-7.4.1-x86_64.zip python3 tests/e2e/pool/run.py --filesystem xfs-fscheck --log xfs-check.log
UNRAID_ZIP=/path/to/unRAIDServer-7.4.1-x86_64.zip python3 tests/e2e/pool/run.py --filesystem xfs --trim --log xfs-trim.log
```

Add `--schedules` to a Btrfs or ZFS pool run to test cron installation and removal. Use a new log filename for each run.

Install Python 3.11 or newer, the Go toolchain specified in `go.mod`, 7-Zip with CPIO, SquashFS and Zstandard support, and `qemu-system-x86_64`. The runner uses these local tools to verify and extract the release, build the current CLI and Agent and boot the guest offline. Set `QEMU` or `QEMU_DATA_DIR` for a custom emulator or firmware directory. Select an accelerator with `--accel auto|hvf|kvm|tcg`.

QEMU attaches two new, sparse 512 MiB files as virtio disks and provides loopback inside the guest. PID 1 verifies the boot marker, disk inventory, serials, device identities and zeroed contents before creating the selected pool. The kernel, filesystem tools, OpenZFS modules and util-linux programs come from the verified Unraid release. The test supplies an emhttp-compatible disk index for those two disks. The guest generates its own TLS key and scopes the CLI credential to named actions and targets.

- **Btrfs.** The CLI starts a scrub and a full balance, looks up the same runs by request ID and converts data and metadata from single to RAID1. The test rate-limits a scrub on both disks and cancels it through the disk action. A second token scoped to `pool:pooltest` exercises the generic pool actions. It starts and stops a running scrub, starts a balance, and checks that adding a disk to its scrub request is denied. The runner requires both pool-only subtests to pass.
- **Btrfs balance cancellation.** The separate `--balance-cancel` guest caps writes at 2 MiB/s on each temporary disk. It identifies the running worker, cancels its balance through the CLI, and verifies both run receipts, the kernel state, membership and the sample checksum.
- **ZFS.** The guest loads the stock SPL and ZFS modules, partitions the disks and creates a mirrored pool with an outstanding feature upgrade. The CLI starts a scrub and applies the upgrade. A second scrub is held in progress with the OpenZFS scan control and canceled through the CLI. The test restores the control and checks both run receipts, the native canceled scan, pool GUID, mirror members and sample checksum.
- **Pool schedules.** The optional `--schedules` run uses the stock Dynamix PHP handlers and `update_cron` to install and remove Btrfs balance and scrub entries or a ZFS scrub entry. It checks the saved pool settings, generated cron fragments and installed root crontab after each change. The unrelated fixture entry must survive, and disabling all pool schedules must restore the original crontab. The test covers configuration and installation. Execution at the scheduled time is outside its scope.

Both filesystem suites check the SHA-256 of a 32 MiB file and require a target-scope denial to return HTTP 403. The runner records the source, kernel and binary hashes, the guest console and the named test verdict.

This suite exercises mounted disposable filesystems. Array lifecycle, persistent pool configuration and the installed WebGUI have separate acceptance tests.

## Offline Btrfs filesystem check

```sh
UNRAID_ZIP=/path/to/unRAIDServer-7.4.1-x86_64.zip python3 tests/e2e/pool/run.py --filesystem fscheck --log fscheck-acceptance.log
```

This case uses two private 512 MiB virtio disks, two vCPUs and 896 MiB of RAM. The guest partitions the first disk, formats a single-device Btrfs filesystem, writes a 32 MiB sample and unmounts it. The emhttp maintenance state and udev inventory are fixtures. Kernel serials, partition geometry, filesystem UUID and mount state are read from sysfs, mountinfo and the stock tools.

The CLI requests `storage.disk.filesystem.check.start` in `check` mode. The Unraid helper runs `btrfs check --readonly`; the test compares its exit file and log fingerprint with the receipt. Both whole-disk hashes, the filesystem UUID and the sample digest are checked afterward, with the sample read through a read-only mount.

Add `--fscheck-cancel` to the fscheck command to run two cancellations. The guest creates 20,480 extra inodes before unmounting the filesystem. It limits the real checker to 2 MiB/s and 128 read operations per second in a private cgroup while the Agent verifies the target with normal I/O. Each trial requires an active checker PID, native exit 143, a failed start receipt and a successful cancellation receipt. Both receipts must survive an Agent restart.

## Offline XFS check and repair

Run `python3 tests/e2e/pool/run.py --archive /path/to/unRAIDServer-7.4.1-x86_64.zip --filesystem xfs-repair --log xfs-repair.log`. This mode uses the checked, newly created XFS partition on the first temporary disk. With it unmounted, the release's `xfs_db` changes the known sample inode's link count from one to two. The scoped CLI checks the discrepancy, repairs it with `xfs_repair -e`, and checks the result. The test verifies native exits, whole-disk digests and the sample after a read-only remount.

## Offline ext4 check and repair

```sh
UNRAID_ZIP=/path/to/unRAIDServer-7.4.1-x86_64.zip python3 tests/e2e/pool/run.py --filesystem ext4-repair --log ext4-repair.log
```

This guest uses the release's ext4 modules, `ext_check` and e2fsprogs. After an offline link-count change to a single fixture inode, a scoped TLS client checks, repairs and checks the target again. The test compares each result with the native status, exit file and log digest. An independent forced read-only e2fsck run completes all five passes. A read-only remount verifies the original inode, its single link and the 32 MiB file contents. The other virtual disk retains its original whole-disk digest and write count. The emhttp maintenance inventory and udev database are fixture inputs derived from the kernel serials and probed partition.

## Btrfs in the installed guest

The installed Unraid 7.4.1 suite creates two sparse 512 MiB regular files, attaches them to private test loop mappings and mounts their Btrfs filesystem in a separate mount namespace. It supplies a two-row emhttp disk index for the test filesystem. The installed kernel and Btrfs utilities provide the filesystem status, job completion, cancellation, allocation profiles and payload readback.

Build the Linux test executable alongside the CLI and Agent and copy them into the designated guest. Set the three paths to the guest binaries when running the script.

```sh
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go test -tags integration -c -o pool.test ./tests/e2e/pool
UNRAID_INSTALLED_POOL_E2E=1 POOL_TEST=/path/to/pool.test TEST_AGENT=/path/to/unraid-agent TEST_CLI=/path/to/unraid-cli bash tests/e2e/pool/installed-private.sh
```

The test verifies both temporary loop mappings are detached when it exits. The installed array stays stopped throughout the run.

## TRIM in disposable guests

Run `python3 tests/e2e/pool/run.py --archive /path/to/unRAIDServer-7.4.1-x86_64.zip --filesystem btrfs --trim`, or select `--filesystem zfs` or `--filesystem xfs` with the same archive. Each invocation runs only its filesystem's TRIM scenario. Use a separate invocation for `--schedules` or `--balance-cancel`.

The runner creates two 512 MiB discard-enabled virtio disks. The test checks their identities, supplies two temporary emhttp array-start markers, and checks that TRIM is rejected when a pool member is rotational. The Btrfs and ZFS fixtures use both disks as members and mark both queues nonrotational for the positive case. The XFS fixture changes only the `vda` queue. The blank sibling `vdb` keeps its original `rotational=1` setting. Each test restores the queue settings it changed. These inputs simulate a started array and SSD classification in the disposable guest. QEMU, the Linux block layer and the selected filesystem provide the discard evidence.

For Btrfs, the test compares the receipt with the stock `fstrim -v` byte count and checks the block-device discard counters with background discard disabled. For ZFS, it checks the native completed TRIM state of both mirrored partitions, the receipt's device-status digest, and increasing discard request and sector counts on each disk. Both checks preserve the pool identity and verify the 32 MiB sample.

The XFS scenarios use a 510 MiB partition on the first disposable disk and verify that the second disk stays blank. The offline check runs the release’s XFS wrapper with `xfs_repair -n`, checks both whole-disk digests and reads the sample again after a `ro,norecovery` mount. The FITRIM scenario checks the mounted XFS UUID, the target’s discard counters and the full SHA-256 of the sample.
