#!/usr/bin/env python3
"""Verify a staged Fedora virtio-win release with the real Agent on an isolated Unraid kernel."""
import argparse
import hashlib
import importlib.util
import json
import os
from pathlib import Path
import re
import shutil
import stat
import subprocess
import sys
import tempfile

sys.dont_write_bytecode = True
SUITE = Path(__file__).resolve().parent
REPO = SUITE.parents[2]
sys.path.insert(0, str(SUITE.parent / "pool"))
from runtime import build_runtime, release

sys.path.insert(0, str(SUITE.parent / "docker"))
spec = importlib.util.spec_from_file_location("docker_runner", SUITE.parent / "docker" / "run.py")
docker_runner = importlib.util.module_from_spec(spec)
spec.loader.exec_module(docker_runner)

NAME = "virtio-win-0.1.285-1.iso"
URL = ("https://fedorapeople.org/groups/virt/virtio-win/direct-downloads/archive-virtio/"
       "virtio-win-0.1.285-1/virtio-win-0.1.285.iso")
# The Microsoft OpenVMM dependency pins the same image from this upstream URL.
# https://github.com/microsoft/openvmm-deps/blob/1928223f6692a5b189d269967ae7d0c1cddf5be0/Dockerfile.virtio-win#L16-L19
DIGEST = "e14cf2b94492c3e925f0070ba7fdfedeb2048c91eea9c5a5afb30232a3976331"
SIZE = 789645312


def digest(path):
    with path.open("rb") as data:
        return hashlib.file_digest(data, "sha256").hexdigest()


def source_digest():
    paths = [REPO / "go.mod", SUITE.parent / "docker" / "extract.py",
             SUITE.parent / "docker" / "run.py", SUITE.parent / "pool" / "runtime.py"]
    for root in (REPO / "cmd", REPO / "internal", SUITE):
        paths.extend(path for path in root.rglob("*") if path.is_file()
                     and "__pycache__" not in path.parts)
    result = hashlib.sha256()
    for path in sorted(paths):
        result.update(str(path.relative_to(REPO)).encode() + b"\0" + bytes.fromhex(digest(path)))
    return result.hexdigest()


def stage_iso(source, work):
    info = source.lstat()
    if not stat.S_ISREG(info.st_mode) or info.st_size != SIZE:
        raise ValueError(f"expected a regular {SIZE}-byte Fedora ISO")
    with os.fdopen(os.open(source, os.O_RDONLY | os.O_NOFOLLOW), "rb") as body:
        opened = os.fstat(body.fileno())
        if not os.path.samestat(info, opened):
            raise ValueError("ISO source changed before staging")
        if not stat.S_ISREG(opened.st_mode) or opened.st_size != SIZE:
            raise ValueError("invalid ISO source")
        with (work / "source.iso").open("xb") as staged:
            release.require_digest("Fedora ISO", release.sha256(body, staged), DIGEST)
    (work / "source.iso").chmod(0o400)


def build(archive, work, emit):
    files = build_runtime(archive, work / "release")
    kernel = files.pop("bzimage")
    emit("unraid_zip_sha256=" + release.ZIP_SHA256)
    emit("kernel_sha256=" + digest(kernel))
    emit("release=" + files[release.VERSION_MEMBER].read_text().strip())
    metadata = work / "source.json"
    metadata.write_text(json.dumps(dict(name=NAME, upstream_url=URL, sha256=DIGEST, size=SIZE)))
    files["fixture/source.json"] = metadata
    env = dict(os.environ, GOOS="linux", GOARCH="amd64", CGO_ENABLED="0", GOWORK="off",
               GOPROXY="off", GOTOOLCHAIN="local", GOFLAGS="")
    for name, package in (("tests/unraid-agent", "./cmd/unraid-agent"),
                          ("tests/unraid-cli", "./cmd/unraid-cli"),
                          ("init", "./tests/e2e/virtio/testdata/init"),
                          ("tests/virtio.test", "./tests/e2e/virtio")):
        command = ["go", "build"]
        if name.endswith(".test"):
            command = ["go", "test", "-c", "-tags", "integration"]
        path = work / Path(name).name
        subprocess.run([*command, "-trimpath", "-o", path, package], env=env, cwd=REPO, check=True)
        files[name] = path
        emit(f"{name}_sha256={digest(path)}")
    docker_runner.newc(work / "initrd.gz", files)
    return kernel


def run(args, emit):
    with tempfile.TemporaryDirectory(prefix="virtio-fedora-") as directory:
        work = Path(directory)
        stage_iso(args.iso, work)
        emit(f"source_url={URL} bytes={SIZE} sha256={DIGEST}")
        checkout = source_digest()
        emit("source_tree_sha256=" + checkout)
        kernel = build(args.archive.resolve(), work, emit)
        if source_digest() != checkout:
            raise ValueError("checkout changed while building guest binaries")
        with (work / "destination.raw").open("xb") as dest:
            dest.truncate(2 << 30)
        accel = docker_runner.accelerator(args.accel)
        command = [args.qemu, "-name", "virtio-fedora-acceptance", "-machine", f"q35,usb=off,accel={accel}",
                   "-cpu", "max" if accel == "tcg" else "host", "-smp", "2", "-m", "896",
                   "-no-user-config", "-nodefaults", "-no-reboot", "-display", "none", "-monitor", "none",
                   "-serial", "file:console.log", "-nic", "none", "-kernel", str(kernel),
                   "-initrd", "initrd.gz", "-append",
                   "console=ttyS0 rdinit=/init loglevel=3 panic=1 unraid_cli_virtio_acceptance=1",
                   "-drive", "if=none,id=src,format=raw,readonly=on,file=source.iso",
                   "-device", "virtio-blk-pci,drive=src,serial=virtio-e2e-src",
                   "-drive", "if=none,id=dst,format=raw,file=destination.raw",
                   "-device", "virtio-blk-pci,drive=dst,serial=virtio-e2e-dst"]
        if data_dir := os.environ.get("QEMU_DATA_DIR"):
            command += ["-L", str(Path(data_dir).resolve())]
        emit(f"accelerator={accel} vcpus=2 memory_mib=896 nic=none source=readonly replay=guest-loopback-tls")
        try:
            result = subprocess.run(command, cwd=work, timeout=24*60)
        finally:
            serial = work / "console.log"
            log = serial.read_text(errors="replace") if serial.is_file() else ""
            if log:
                emit(log.rstrip())
        if (result.returncode or not re.search(r"(?m)^VIRTIO_ACCEPTANCE_PASS$", log)
                or "VIRTIO_ACCEPTANCE_FAIL" in log or "--- SKIP" in log
                or not re.search(r"(?m)^--- PASS: TestFedoraVirtIOTransferTLS \(", log)):
            raise RuntimeError("Fedora VirtIO guest did not pass")
        emit("verdict=passed")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--archive", type=Path, required=True, help="official Unraid 7.4.1 x86_64 ZIP")
    parser.add_argument("--iso", type=Path, required=True, help="original Fedora virtio-win 0.1.285-1 ISO")
    parser.add_argument("--accel", choices=("auto", "hvf", "kvm", "tcg"), default="auto")
    parser.add_argument("--log", type=Path, help="new path for the sanitized guest transcript")
    args = parser.parse_args()
    args.qemu = shutil.which(os.environ.get("QEMU", "qemu-system-x86_64"))
    if not args.qemu:
        parser.error("install qemu-system-x86_64 or set QEMU")
    log = args.log.open("x") if args.log else None
    try:
        def emit(line):
            print(line, flush=True)
            if log:
                print(line, file=log, flush=True)
        run(args, emit)
    finally:
        if log:
            log.close()


if __name__ == "__main__":
    main()
