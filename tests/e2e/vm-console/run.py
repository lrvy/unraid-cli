#!/usr/bin/env python3
"""Run the stock Unraid 7.4.1 VNC and SPICE console acceptance in an offline guest."""

import argparse
import hashlib
import importlib.util
import os
from pathlib import Path
import shutil
import stat
import subprocess
import sys
import tempfile
import zipfile

SUITE = Path(__file__).resolve().parent
REPO = SUITE.parents[2]
DOCKER = SUITE.parent / "docker"
FIXTURES = (
    "guest.sh", "stock-auth.sh", "stock.sha256", "vm-console-handoff.sh",
    "read-frame.cjs", "run-browser.sh", "browser.cjs", "spice-console-handoff.sh", "spice-link.cjs",
)


def release_helpers():
    sys.dont_write_bytecode = True
    sys.path.insert(0, str(DOCKER))
    import extract
    spec = importlib.util.spec_from_file_location("docker_guest_runner", DOCKER / "run.py")
    runner = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(runner)
    return extract, runner


def unpack_release(path, work, release, emit):
    with path.open("rb") as src:
        if not stat.S_ISREG(os.fstat(src.fileno()).st_mode):
            raise ValueError("expected the official release ZIP as a regular file")
        release.require_digest(path, release.sha256(src), release.ZIP_SHA256)
        emit("official_zip_sha256=" + release.ZIP_SHA256)
        src.seek(0)
        with zipfile.ZipFile(src) as archive:
            release.check_zip_paths(archive)
            for name in ("bzimage", "bzroot", "bzmodules"):
                release.copy_verified_member(archive, name, work / name)
                emit(f"{name}_sha256=" + archive.read(name + ".sha256").decode("ascii").strip())


def build_overlay(work, runner, emit):
    env = dict(os.environ, GOOS="linux", GOARCH="amd64", CGO_ENABLED="0", GOPROXY="off",
               GOWORK="off", GOTOOLCHAIN="local", GOFLAGS="")
    files = {}
    for guest, package in (
        ("console-init", "./tests/e2e/vm-console/testdata/init"),
        ("tests/unraid-agent", "./cmd/unraid-agent"),
        ("tests/unraid-cli", "./cmd/unraid-cli"),
    ):
        path = work / Path(guest).name
        subprocess.run(["go", "build", "-trimpath", "-buildvcs=false", "-o", path, package],
                       env=env, cwd=REPO, check=True)
        files[guest] = path

    for name in FIXTURES:
        source = SUITE / "testdata" / name
        if not stat.S_ISREG(source.lstat().st_mode):
            raise ValueError(f"{source}: expected a regular fixture")
        staged = work / name
        shutil.copyfile(source, staged)
        files["fixture/" + name] = staged
    for guest, path in files.items():
        with path.open("rb") as inp:
            emit(f"input /{guest} sha256={hashlib.file_digest(inp, 'sha256').hexdigest()}")
    overlay = work / "overlay.gz"
    runner.newc(overlay, files)
    # Linux unpacks concatenated initramfs archives on four-byte boundaries.
    # This bzroot is our temporary, checksum-verified copy of the original.
    with (work / "bzroot").open("ab") as initrd, overlay.open("rb") as extra:
        initrd.write(bytes(-initrd.tell() % 4))
        shutil.copyfileobj(extra, initrd, 1024 * 1024)


def run(args, qemu, emit):
    release, runner = release_helpers()
    with tempfile.TemporaryDirectory(prefix="unraid-vm-console-") as directory:
        work = Path(directory)
        unpack_release(args.archive, work, release, emit)
        build_overlay(work, runner, emit)
        accel = runner.accelerator(args.accel)
        cmdline = "console=ttyS0 rdinit=/console-init loglevel=3 panic=1 unraid_cli_console_acceptance=1"
        if args.ipv6:
            cmdline += " unraid_cli_console_ipv6=1"
        emit(f"accelerator={accel} cpus=2 ram_mib=2048 nic=none bzmodules=readonly ipv6={args.ipv6}")
        command = [qemu, "-name", "disposable-unraid-console",
                   "-machine", f"q35,usb=off,accel={accel}", "-cpu", "max" if accel == "tcg" else "host",
                   "-smp", "2", "-m", "2048", "-no-user-config", "-nodefaults", "-no-reboot",
                   "-display", "none", "-monitor", "none", "-nic", "none", "-serial", "file:console.log",
                   "-kernel", "bzimage", "-initrd", "bzroot", "-append", cmdline,
                   "-drive", "if=none,id=usr,format=raw,file=bzmodules,readonly=on",
                   "-device", "virtio-blk-pci,drive=usr,serial=unraid-console-usr"]
        if data := os.environ.get("QEMU_DATA_DIR"):
            command += ["-L", str(Path(data).resolve())]
        try:
            result = subprocess.run(command, cwd=work, timeout=1260)
        finally:
            console = work / "console.log"
            text = console.read_text(errors="replace") if console.is_file() else ""
            if text:
                emit(text.rstrip())
        lines = text.splitlines()
        required = {"CONSOLE_GUEST_BOOT unraid_cli_console_acceptance=1", "CONSOLE_GUEST_SCRIPT_EXIT 0",
                    "CONSOLE_GUEST_PASS"}
        if args.ipv6:
            required.add("CONSOLE_GUEST_IPV6 unraid_cli_console_ipv6=1")
        browser = any(line.startswith("PASS Firefox ") and " authenticated noVNC canvas matched virsh screenshot" in line
                      for line in lines)
        spice = any(line.startswith("PASS authenticated stock SPICE page and protocol link for ") for line in lines)
        if (result.returncode or not required.issubset(lines) or not browser or not spice
                or any(line.startswith("CONSOLE_GUEST_FAIL") for line in lines)):
            raise SystemExit("VM console acceptance did not pass")
        emit("verdict=passed")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--archive", type=Path, default=os.environ.get("UNRAID_ZIP"),
                        help="official Unraid 7.4.1 x86_64 ZIP (default: UNRAID_ZIP)")
    parser.add_argument("--accel", choices=("auto", "hvf", "kvm", "tcg"), default="auto")
    parser.add_argument("--ipv6", action="store_true", help="exercise the IPv6 console fixture")
    parser.add_argument("--log", type=Path, help="save hashes and serial transcript in a new file")
    args = parser.parse_args()
    if args.archive is None:
        parser.error("supply --archive or set UNRAID_ZIP")
    qemu = shutil.which(os.environ.get("QEMU", "qemu-system-x86_64"))
    if not qemu:
        parser.error("install qemu-system-x86_64 or set QEMU")
    output = args.log.open("x") if args.log else None
    try:
        def emit(line):
            print(line, flush=True)
            if output:
                print(line, file=output, flush=True)
        run(args, qemu, emit)
    finally:
        if output:
            output.close()


if __name__ == "__main__":
    main()
