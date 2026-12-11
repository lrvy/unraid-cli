#!/usr/bin/env python3
"""Exercise Unraid storage-pool maintenance over TLS on two temporary QEMU disks."""

import argparse
import hashlib
import importlib.util
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile

sys.dont_write_bytecode = True
from runtime import build_runtime, release

SUITE = Path(__file__).resolve().parent
REPO = SUITE.parents[2]
DOCKER = SUITE.parent / "docker"
sys.path.insert(0, str(DOCKER))
spec = importlib.util.spec_from_file_location("unraid_docker_runner", DOCKER / "run.py")
docker_runner = importlib.util.module_from_spec(spec)
spec.loader.exec_module(docker_runner)


def file_hash(path):
    with path.open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


def source_hash():
    """Bind the transcript to the source even when testing uncommitted changes."""
    paths = [REPO / "go.mod", DOCKER / "run.py", DOCKER / "extract.py"]
    for directory in (REPO / "cmd", REPO / "internal", SUITE):
        paths.extend(path for path in directory.rglob("*")
                     if path.is_file() and path.suffix in (".go", ".graphql", ".py"))
    digest = hashlib.sha256()
    for path in sorted(paths):
        digest.update(path.relative_to(REPO).as_posix().encode() + b"\0" + bytes.fromhex(file_hash(path)))
    return digest.hexdigest()


def guest_binaries(tmp, files):
    env = dict(os.environ, GOOS="linux", GOARCH="amd64", CGO_ENABLED="0",
               GOPROXY="off", GOTOOLCHAIN="local", GOFLAGS="", GOWORK="off")
    for name, package in (("init", "./tests/e2e/pool/testdata/init"),
                          ("tests/unraid-agent", "./cmd/unraid-agent"),
                          ("tests/unraid-cli", "./cmd/unraid-cli"),
                          ("tests/pool.test", "./tests/e2e/pool")):
        path = tmp / Path(name).name
        cmd = ["go", "test", "-c", "-tags", "integration"] if name.endswith(".test") else ["go", "build"]
        subprocess.run([*cmd, "-trimpath", "-buildvcs=false", "-o", path, package],
                       cwd=REPO, env=env, check=True)
        files[name] = path
        yield name, file_hash(path)


def verify_guest_log(log, filesystem, balance_cancel, schedules, trim=False, fscheck_cancel=False):
    lines = [line.strip() for line in log.splitlines()]
    if "POOL_ACCEPTANCE_PASS" not in lines or any(line.startswith("--- SKIP:") for line in lines):
        raise SystemExit(f"{filesystem} acceptance did not pass")
    passed = {match[1] for line in lines
              if (match := re.fullmatch(r"--- PASS: (\S+) \([0-9]+(?:\.[0-9]+)?s\)", line))}
    if filesystem in ("ext4-repair", "xfs-repair"):
        fs = filesystem.removesuffix("-repair")
        expected = "TestXFSRepairLiveTLS" if fs == "xfs" else "TestExt4RepairLiveTLS"
        if expected not in passed or fs.upper() + "_REPAIR_VERIFIED" not in lines:
            raise SystemExit(f"requested {fs} repair test did not pass")
        return
    if filesystem in ("fscheck", "xfs-fscheck"):
        if fscheck_cancel and "TestFSCheckCancelLiveTLS" not in passed:
            raise SystemExit("requested filesystem cancellation test did not pass")
        expected = "TestXFSCheckLiveTLS" if filesystem == "xfs-fscheck" else "TestFSCheckLiveTLS"
        if expected not in passed:
            raise SystemExit("requested filesystem check test did not pass")
        return
    required = {"TestPoolLiveTLS"}
    cases = ["cancel_running_balance" if balance_cancel else "cancel_running_scrub"]
    if filesystem == "btrfs" and not balance_cancel:
        cases.extend(("pool_only_scrub", "pool_only_balance"))
    if schedules:
        cases.append("pool_schedules")
    if trim:
        cases = ["pool_trim_xfs" if filesystem == "xfs" else "pool_trim"]
    required.update("TestPoolLiveTLS/" + case for case in cases)
    if missing := required - passed:
        raise SystemExit("requested pool test did not pass: " + ", ".join(sorted(missing)))


def validate_scenario(args):
    if args.fscheck_cancel and args.filesystem != "fscheck":
        raise ValueError("--fscheck-cancel requires --filesystem fscheck")
    if args.filesystem == "xfs" and not args.trim:
        raise ValueError("--filesystem xfs requires --trim")
    if args.filesystem in ("fscheck", "xfs-fscheck", "ext4-repair", "xfs-repair") and (args.trim or args.schedules or args.balance_cancel):
        raise ValueError(f"--filesystem {args.filesystem} requires unmounted disks and cannot be combined with --trim, --schedules or --balance-cancel")
    if args.trim and (args.schedules or args.balance_cancel):
        raise ValueError("--trim cannot be combined with --schedules or --balance-cancel")
    if args.balance_cancel and args.filesystem != "btrfs":
        raise ValueError("--balance-cancel requires --filesystem btrfs")


def run(args, qemu, emit):
    with tempfile.TemporaryDirectory(prefix="unraid-pool-e2e-") as temporary:
        tmp = Path(temporary)
        digest = source_hash()
        emit("source_sha256=" + digest)
        files = build_runtime(args.archive.resolve(), tmp / "release", args.filesystem, args.schedules, args.trim)
        kernel = files.pop("bzimage")
        emit("unraid_zip_sha256=" + release.ZIP_SHA256)
        emit("kernel_sha256=" + file_hash(kernel))
        emit("release=" + files[release.VERSION_MEMBER].read_text().strip())
        for name, checksum in guest_binaries(tmp, files):
            emit(f"{name}_sha256={checksum}")
        if source_hash() != digest:
            raise ValueError("checkout changed during the build")
        docker_runner.newc(tmp / "initrd.gz", files)
        accel = docker_runner.accelerator(args.accel)
        emit(f"accelerator={accel} filesystem={args.filesystem} disks=2x512MiB network=loopback")
        memory_mib = {"fscheck": "896", "ext4-repair": "768"}.get(args.filesystem, "1200")
        command = [qemu, "-name", "unraid-pool-acceptance", "-machine", f"q35,usb=off,accel={accel}",
                   "-cpu", "max" if accel == "tcg" else "host", "-smp", "2", "-m", memory_mib,
                   "-no-user-config", "-nodefaults", "-no-reboot", "-display", "none", "-monitor", "none",
                   "-nic", "none", "-serial", "file:console.log", "-kernel", str(kernel),
                   "-initrd", "initrd.gz", "-append",
                   "console=ttyS0 rdinit=/init loglevel=3 panic=1 unraid_cli_pool_acceptance=1 "
                   f"unraid_cli_pool_filesystem={args.filesystem}"]
        if args.trim:
            command[-1] += " unraid_cli_pool_trim=1"
            emit("trim_fixture=discard-enabled temporary virtio disks; synthetic array-start and nonrotational classification")
        if args.fscheck_cancel:
            command[-1] += " unraid_cli_fscheck_cancel=1"
        if args.schedules:
            command[-1] += " unraid_cli_pool_schedules=1"
        if args.balance_cancel:
            command[-1] += " unraid_cli_balance_cancel=1"
            emit("balance_cancel_write_limit_bytes_per_second_per_disk=2097152")
        if data_dir := os.environ.get("QEMU_DATA_DIR"):
            command += ["-L", str(Path(data_dir).resolve())]
        for disk in ("a", "b"):
            with (tmp / (disk + ".raw")).open("xb") as image:
                image.truncate(512 << 20)
            drive = f"if=none,id={disk},format=raw,file={disk}.raw"
            device = f"virtio-blk-pci,drive={disk},serial=pool-e2e-{disk}"
            if args.trim:
                drive += ",discard=unmap"
                device += ",discard=on"
            if args.balance_cancel:
                drive += ",bps_wr=2097152"
            command += ["-drive", drive, "-device", device]
        try:
            result = subprocess.run(command, cwd=tmp, timeout=660)
        finally:
            console = tmp / "console.log"
            log = console.read_text(errors="replace") if console.exists() else ""
            if log:
                emit(log.rstrip())
        if result.returncode:
            raise SystemExit(f"{args.filesystem} guest exited with status {result.returncode}")
        verify_guest_log(log, args.filesystem, args.balance_cancel, args.schedules, args.trim, args.fscheck_cancel)
        emit("verdict=passed")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--archive", type=Path, default=os.environ.get("UNRAID_ZIP"))
    parser.add_argument("--trim", action="store_true", help="run only the selected filesystem's TRIM checks on discard-enabled disks")
    parser.add_argument("--fscheck-cancel", action="store_true", help="cancel two running read-only checks in the disposable guest")
    parser.add_argument("--schedules", action="store_true", help="verify stock per-pool cron installation and removal")
    parser.add_argument("--filesystem", choices=("btrfs", "zfs", "fscheck", "xfs", "xfs-fscheck", "ext4-repair", "xfs-repair"), default="btrfs")
    parser.add_argument("--balance-cancel", action="store_true", help="run Btrfs balance cancellation on write-limited temporary disks")
    parser.add_argument("--accel", choices=("auto", "hvf", "kvm", "tcg"), default="auto")
    parser.add_argument("--log", type=Path, help="save source, binary hashes and serial transcript in a new file")
    args = parser.parse_args()
    try:
        validate_scenario(args)
    except ValueError as error:
        parser.error(str(error))
    if args.archive is None:
        parser.error("supply --archive or set UNRAID_ZIP")
    qemu = shutil.which(os.environ.get("QEMU", "qemu-system-x86_64"))
    if not qemu:
        parser.error("install qemu-system-x86_64 or set QEMU")
    dest = args.log.open("x", encoding="utf-8") if args.log else None
    try:
        def emit(line):
            print(line, flush=True)
            if dest:
                print(line, file=dest, flush=True)
        run(args, qemu, emit)
    finally:
        if dest:
            dest.close()


if __name__ == "__main__":
    main()
