# Persistent interface naming on Unraid 7.4.1

From the repository root, supply the official x86_64 release ZIP, Go and QEMU.

```sh
UNRAID_ZIP=/path/to/unRAIDServer-7.4.1-x86_64.zip python3 tests/e2e/networkrules/run.py --log network-rules.log
```

One 896 MiB QEMU guest boots three times with the same two emulated e1000 PCI devices. Each NIC has its own one-port virtual hub. Only loopback carries the TLS test traffic. The runner generates one blank 256 MiB disk for the Btrfs configuration volume at `/boot` and mounts the verified release's `bzmodules` read-only at `/usr`.

The test PID 1 invokes the stock `rc.udev start` twice on each boot, as the release does from `rc.S.cont` and `rc.M`. Stock udev generates the initial rules and consumes the saved rules on later boots. The scoped CLI exchanges the two names, then restores the original mapping after the first reboot. The test compares the saved rule bytes and Agent readback with sysfs and `ethtool -P`, checks the PCI address of each NIC, and looks up the same receipts after reboot. The guest stays offline throughout. The script exits after verifying three distinct kernel boot IDs and the final restored mapping.
