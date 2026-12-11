#!/usr/bin/env python3
"""Build from this checkout and run the Docker integration test in a disposable guest."""

import argparse
import gzip
import hashlib
import os
from pathlib import Path
import platform
import shutil
import stat
import subprocess
import sys
import tarfile
import tempfile

sys.dont_write_bytecode = True
from extract import MODULES, RUNTIME, VERSION_MEMBER, extract


SUITE = Path(__file__).resolve().parent
REPO = SUITE.parents[2]


def newc(output, files):
    """The guest needs a console device before init, without root on the host."""
    directories = {str(parent) for name in files for parent in Path(name).parents}
    with gzip.open(output, "wb", compresslevel=1) as archive:
        def header(name, mode, size=0, *, device=(0, 0)):
            encoded = name.encode("ascii") + b"\0"
            fields = (0, mode, 0, 0, 2 if stat.S_ISDIR(mode) else 1, 0, size,
                      0, 0, *device, len(encoded), 0)
            record = b"070701" + b"".join(f"{i:08x}".encode("ascii") for i in fields) + encoded
            archive.write(record + b"\0" * (-len(record) % 4))

        for name in sorted(directories | {"dev", "proc", "tmp", "sys"}):
            header(name, stat.S_IFDIR | 0o755)
        header("dev/console", stat.S_IFCHR | 0o600, device=(5, 1))
        for name, path in sorted(files.items()):
            size = path.stat().st_size
            permissions = 0o644 if name == VERSION_MEMBER else 0o755
            header(name, stat.S_IFREG | permissions, size)
            with path.open("rb") as body:
                shutil.copyfileobj(body, archive, 1024 * 1024)
            archive.write(b"\0" * (-size % 4))
        header("TRAILER!!!", 0)


def add_fixture_root(archive, executable):
    for name in ("usr", "usr/bin"):
        directory = tarfile.TarInfo(name)
        directory.type = tarfile.DIRTYPE
        directory.mode = 0o755
        archive.addfile(directory)

    program = tarfile.TarInfo("fixture")
    program.mode, program.size = 0o755, executable.stat().st_size
    with executable.open("rb") as body:
        archive.addfile(program, body)

    for path in ("usr/bin/timeout", "usr/bin/printf", "usr/bin/fixture-check"):
        alias = tarfile.TarInfo(path)
        alias.type = tarfile.LNKTYPE
        alias.linkname = "fixture"
        alias.mode = 0o755
        archive.addfile(alias)


def build_guest(tmp, release):
    env = dict(os.environ, GOOS="linux", GOARCH="amd64", CGO_ENABLED="0",
               GOPROXY="off", GOTOOLCHAIN="local", GOFLAGS="")
    files = {f"bin/{name}": release / "runtime" / "bin" / name for name in RUNTIME}
    files[VERSION_MEMBER] = release / "runtime" / "unraid-version"
    files["lib/modules/6.18.64-Unraid/modules.builtin"] = release / "runtime" / "modules" / "modules.builtin"
    for name in MODULES:
        files[f"modules/{name}.ko"] = release / "runtime" / "modules" / f"{name}.ko"
    for name, package in {
        "tests/unraid-agent": "./cmd/unraid-agent",
        "tests/unraid-cli": "./cmd/unraid-cli",
        "init": "./tests/e2e/docker/testdata/init",
        "fixture": "./tests/e2e/docker/testdata/container",
    }.items():
        target = tmp / Path(name).name
        subprocess.run(["go", "build", "-trimpath", "-o", target, package], env=env,
                       cwd=REPO, check=True)
        files[name] = target

    for filename, package in (("live.test", "docker"), ("native.test", "native")):
        binary = tmp / filename
        subprocess.run(["go", "test", "-c", "-tags", "integration", "-trimpath", "-o",
                        binary, "./tests/e2e/" + package], cwd=REPO, env=env, check=True)
        files[f"tests/{filename}"] = binary
    fixture = files.pop("fixture")
    image = tmp / "fixture-root.tar"
    with tarfile.open(image, "w", format=tarfile.USTAR_FORMAT) as archive:
        add_fixture_root(archive, fixture)
    files["fixture-root.tar"] = image

    for name in ("tests/unraid-agent", "tests/unraid-cli", "tests/live.test", "tests/native.test"):
        with files[name].open("rb") as binary_file:
            print(f"{name}: {hashlib.file_digest(binary_file, 'sha256').hexdigest()}", flush=True)
    newc(tmp / "initrd.gz", files)


def accelerator(value):
    if value != "auto":
        return value
    if platform.machine().lower() in {"x86_64", "amd64"}:
        if sys.platform == "darwin":
            return "hvf"
        if sys.platform == "linux" and os.access("/dev/kvm", os.R_OK | os.W_OK):
            return "kvm"
    return "tcg"


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--archive", type=Path, default=os.environ.get("UNRAID_ZIP"),
                        help="official Unraid 7.4.1 x86_64 ZIP (default: UNRAID_ZIP)")
    parser.add_argument("--device-fixture", choices=("absent", "present"), default="absent",
                        help="attach a virtual USB keyboard and a diskless NVMe controller")
    parser.add_argument("--wait-plan-expiry", action="store_true",
                        help="also test the original five-minute plan expiry inside the guest")
    parser.add_argument("--accel", choices=("auto", "hvf", "kvm", "tcg"), default="auto")
    parser.add_argument("--log", type=Path, help="save the test guest's serial output to a new file")
    args = parser.parse_args()
    if args.archive is None:
        parser.error("supply --archive or set UNRAID_ZIP")
    qemu = shutil.which(os.environ.get("QEMU", "qemu-system-x86_64"))
    if not qemu:
        parser.error("install qemu-system-x86_64 or set QEMU to the executable")
    if args.log and args.log.exists():
        parser.error("--log destination already exists")
    accel = accelerator(args.accel)

    with tempfile.TemporaryDirectory(prefix="unraid-docker-e2e-") as work:
        tmp = Path(work)
        release = tmp / "release"
        extract(args.archive.resolve(), release)
        build_guest(tmp, release)
        command = [qemu, "-name", "docker-acceptance", "-machine", f"q35,usb=off,accel={accel}",
                   "-cpu", "max" if accel == "tcg" else "host", "-smp", "2", "-m", "1280",
                   "-no-user-config", "-nodefaults", "-no-reboot", "-display", "none",
                   "-monitor", "none", "-nic", "none", "-serial", "file:console.log",
                   "-kernel", "release/bzimage", "-initrd", "initrd.gz", "-append",
                   "console=ttyS0 rdinit=/init loglevel=3 panic=1 unraid_cli_docker_acceptance=1 "
                   f"unraid_cli_device_fixture={args.device_fixture}"]
        if args.wait_plan_expiry:
            command[-1] += " unraid_cli_a3_wait_expiry=1"
        if args.device_fixture == "present":
            command += ["-device", "qemu-xhci,id=labxhci", "-device",
                        "usb-kbd,bus=labxhci.0,port=1,serial=unraid-devlab-kbd",
                        "-device", "nvme,id=therm,serial=unraid-thermal-01"]
        if data_dir := os.environ.get("QEMU_DATA_DIR"):
            command += ["-L", str(Path(data_dir).resolve())]
        print(f"Booting disposable x86_64 guest with {accel}", flush=True)
        try:
            result = subprocess.run(command, cwd=tmp, timeout=1260 if args.wait_plan_expiry else 900)
        finally:
            logfile = tmp / "console.log"
            text = logfile.read_text(errors="replace") if logfile.is_file() else ""
            print(text, end="")
            if args.log and logfile.is_file():
                with args.log.open("xb") as dest, logfile.open("rb") as source:
                    shutil.copyfileobj(source, dest)
        if result.returncode or "DOCKER_ACCEPTANCE_PASS" not in text.splitlines():
            raise SystemExit("Docker acceptance did not pass")
        if "--- PASS: TestDockerLiveProcessTLS/networks/dual_stack (" not in text:
            raise SystemExit("dual-stack bridge case did not pass")
        for case in ("dynamic", "static", "default_and_custom", "dual_stack", "ipv6_only_native_shape"):
            if f"--- PASS: TestDockerLiveProcessTLS/image_update_networks/{case} (" not in text:
                raise SystemExit(f"container network-retention case did not pass: {case}")
        if args.wait_plan_expiry and "--- PASS: TestDockerLiveProcessTLS/a3_rejected_plans/expired (" not in text:
            raise SystemExit("requested A3 expiry check did not pass")


if __name__ == "__main__":
    main()
