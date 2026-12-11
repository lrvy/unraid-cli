# Fedora VirtIO ISO acceptance

This opt-in test runs the real TLS CLI and Agent on the Unraid 7.4.1 kernel. It uses the 0.1.285-1 release from Fedora's virtio-win archive.

Download the ISO over HTTPS on the host. The public copy is 789,645,312 bytes. Microsoft OpenVMM records the same upstream URL and pins the ISO SHA-256 to `e14cf2b94492c3e925f0070ba7fdfedeb2048c91eea9c5a5afb30232a3976331`. Fedora's CHECKSUM file in this directory covers RPMs. [Fedora archive](https://fedorapeople.org/groups/virt/virtio-win/direct-downloads/archive-virtio/virtio-win-0.1.285-1/) · [Microsoft OpenVMM pin](https://github.com/microsoft/openvmm-deps/blob/1928223f6692a5b189d269967ae7d0c1cddf5be0/Dockerfile.virtio-win#L16-L19)

```sh
curl --fail --show-error --proto '=https' --tlsv1.2 \
  --output virtio-win-0.1.285.iso \
  https://fedorapeople.org/groups/virt/virtio-win/direct-downloads/archive-virtio/virtio-win-0.1.285-1/virtio-win-0.1.285.iso

python3 tests/e2e/virtio/run.py \
  --archive /path/to/unRAIDServer-7.4.1-x86_64.zip \
  --iso virtio-win-0.1.285.iso --log virtio-fedora.log
```

The runner needs 7-Zip, Go, Python 3.11+ and QEMU for x86_64. It validates the Unraid ZIP and Fedora ISO before booting a disposable guest with two vCPUs and 896 MiB of RAM. The source ISO is presented as a read-only virtual disk. Only a new, blank 2 GiB virtual disk receives the downloaded image. The Agent connects to a guest-only HTTPS server using the Fedora hostname, upstream archive path and a temporary test CA. The guest has no external network interface. Its configured media directory is mounted on the temporary Btrfs disk.


## Installed Unraid guest

The same transfer assertions run inside the installed Unraid 7.4.1 lab VM. This mode uses a regular read-only source file, an isolated output directory, the distribution's libvirt and a private loopback HTTPS origin. The optical checks use a disposable TCG domain. The public download to the Mac and the guest's local HTTPS transfer are separate.

Build `./cmd/unraid-agent` and `./cmd/unraid-cli` for Linux amd64. Build the transfer test with `GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go test -tags=integration -c -o virtio-test ./tests/e2e/virtio`. On the designated development guest, create the private working directory with `mktemp -d /var/tmp/unraid-cli-build/vm-sandbox.XXXXXXXX` and stage these three binaries plus `vm-private-libvirt.sh` and `vm-fedora-media.sh` from `tests/e2e/native`. Place the verified source at `origin/virtio-win-0.1.285.iso` in the new directory. Allow space for the source, one complete destination and the binaries. The installed test used a private ZFS dataset with at least 1.8 GB free before staging.

Run `vm-private-libvirt.sh` as root with `VM_LAB_DIR` set to the private working directory, `UNRAID_VM_E2E=1` and `UNRAID_VM_FEDORA_E2E=1`. After the successful run, the Agent has removed the published ISO. Retain the transfer transcript and remove the temporary working directory and staged copy. [Installed launcher](../native/vm-private-libvirt.sh) · [Optical and selection checks](../native/vm-fedora-media.sh)
