#!/usr/bin/env python3
"""Extract the verified Debian amd64 kernel and its matching VirtIO modules."""
import argparse
import hashlib
import os
from pathlib import Path
import subprocess
import tarfile

PACKAGE_SHA256 = "e5eb7add01e7993adf13dd57842cd1fb0f7fe9d99aa893268bec6adce2de7e55"
RELEASE = "6.1.0-58-amd64"
MODULES = ["virtio_ring", "virtio", "virtio_pci_modern_dev", "virtio_pci_legacy_dev",
           "virtio_pci", "virtio_blk", "virtio_console"]


def prepare(package, out):
    if hashlib.sha256(package.read_bytes()).hexdigest() != PACKAGE_SHA256:
        raise ValueError("kernel package does not match the signed Debian archive index")
    out.mkdir(mode=0o700)
    modules = out / "modules"
    modules.mkdir()
    with subprocess.Popen(["ar", "p", str(package), "data.tar.xz"], stdout=subprocess.PIPE) as proc:
        with tarfile.open(fileobj=proc.stdout, mode="r|xz") as archive:
            for member in archive:
                if not member.isfile():
                    continue
                path = Path(member.name)
                if path == Path("boot/vmlinuz-" + RELEASE):
                    target = out / "vmlinuz"
                elif path == Path("boot/config-" + RELEASE):
                    target = out / "config"
                elif ("lib/modules/" + RELEASE + "/kernel/") in path.as_posix() and path.suffix == ".ko" and path.stem in MODULES:
                    target = modules / path.name
                else:
                    continue
                with target.open("xb") as dest:
                    dest.write(archive.extractfile(member).read())
        if proc.wait() != 0:
            raise RuntimeError("Debian package extraction failed")
    config = set((out / "config").read_text().splitlines())
    required = ["HIBERNATION", "SWAP", "PM_SLEEP", "ACPI", "DEVTMPFS", "BLK_DEV_INITRD", "RD_GZIP", "SERIAL_8250_CONSOLE"]
    if not set("CONFIG_" + name + "=y" for name in required) <= config:
        raise ValueError("required kernel configuration missing")
    loaded = set()
    for name in MODULES:
        data = (modules / (name + ".ko")).read_bytes()
        fields = set(data.split(b"\0"))
        depends = next(f.decode()[8:] for f in fields if f.startswith(b"depends="))
        if depends and not set(depends.split(",")) <= loaded:
            raise ValueError("module dependency or order mismatch: " + name)
        loaded.add(name)
    source = Path(__file__).resolve().parent / "vm-s4" / "init.go"
    env = dict(os.environ, CGO_ENABLED="0", GOOS="linux", GOARCH="amd64")
    subprocess.run(["go", "build", "-trimpath", "-o", str(out / "init"), str(source)], env=env, check=True)
    with (out / "SHA256SUMS").open("x") as manifest:
        for file in sorted([out / "init", out / "vmlinuz", out / "config", *modules.iterdir()]):
            print(hashlib.sha256(file.read_bytes()).hexdigest(), " ", file.relative_to(out), sep="", file=manifest)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("package", type=Path)
    parser.add_argument("destination", type=Path)
    args = parser.parse_args()
    prepare(args.package, args.destination.resolve())
