#!/usr/bin/env python3
"""Exercise stock Unraid interface naming across three boots of one isolated QEMU guest."""

import argparse
import hashlib
import importlib.util
import os
from pathlib import Path
import re
import secrets
import shutil
import subprocess
import sys
import tempfile

sys.dont_write_bytecode = True
SUITE = Path(__file__).resolve().parent
REPO = SUITE.parents[2]
SPEC = importlib.util.spec_from_file_location("unraid_console", SUITE.parent / "vm-console/run.py")
console = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(console)


def source_digest():
    paths = [REPO / "go.mod", Path(console.__file__), SUITE.parent / "docker/run.py", SUITE.parent / "docker/extract.py"]
    for directory in (SUITE, REPO / "cmd", REPO / "internal"):
        paths.extend(p for p in directory.rglob("*") if p.is_file() and p.suffix in {".go", ".graphql", ".py"})
    digest = hashlib.sha256()
    for p in sorted(paths):
        digest.update(p.relative_to(REPO).as_posix().encode() + b"\0" + hashlib.sha256(p.read_bytes()).digest())
    return digest.hexdigest()


def build(work, runner, emit):
    env = dict(os.environ, GOOS="linux", GOARCH="amd64", CGO_ENABLED="0", GOWORK="off", GOPROXY="off", GOTOOLCHAIN="local", GOFLAGS="")
    files = {}
    for guest, pkg in (
        ("netrules-init", "./tests/e2e/networkrules/testdata/init"),
        ("tests/networkrules.test", "./tests/e2e/networkrules"),
        ("tests/unraid-cli", "./cmd/unraid-cli"), ("tests/unraid-agent", "./cmd/unraid-agent"),
    ):
        dest = work / Path(guest).name
        cmd = ["go", "test", "-c", "-tags", "integration"] if guest.endswith(".test") else ["go", "build"]
        subprocess.run([*cmd, "-trimpath", "-buildvcs=false", "-o", dest, pkg], cwd=REPO, env=env, check=True)
        files[guest] = dest
        emit(guest + "_sha256=" + hashlib.sha256(dest.read_bytes()).hexdigest())
    runner.newc(work / "overlay.gz", files)
    with (work / "bzroot").open("ab") as target, (work / "overlay.gz").open("rb") as overlay:
        target.write(bytes(-target.tell() % 4))
        shutil.copyfileobj(overlay, target)


def run(args, qemu, emit):
    release, runner = console.release_helpers()
    with tempfile.TemporaryDirectory(prefix="unraid-netrules-") as directory:
        work = Path(directory)
        source = source_digest()
        emit("source_sha256=" + source)
        console.unpack_release(args.archive.resolve(), work, release, emit)
        build(work, runner, emit)
        if source != source_digest():
            raise ValueError("source changed during the build")
        with (work / "config.raw").open("xb") as disk:
            disk.truncate(256 << 20)
        nonce = secrets.token_hex(16)
        accel = runner.accelerator(args.accel)
        cmd = [qemu, "-name", "unraid-networkrules-e2e", "-machine", f"q35,usb=off,accel={accel}",
               "-cpu", "max" if accel == "tcg" else "host", "-smp", "2", "-m", "896",
               "-no-user-config", "-nodefaults", "-display", "none", "-monitor", "none",
               "-serial", "file:console.log", "-kernel", "bzimage", "-initrd", "bzroot",
               "-append", "console=ttyS0 rdinit=/netrules-init loglevel=3 panic=0 "
               + "unraid_cli_network_rules_acceptance=1 unraid_cli_network_rules_id=" + nonce,
               "-drive", "if=none,id=config,file=config.raw,format=raw",
               "-device", "virtio-blk-pci,drive=config,serial=netrules-e2e-cfg,addr=0x4",
               "-drive", "if=none,id=stock,file=bzmodules,format=raw,readonly=on",
               "-device", "virtio-blk-pci,drive=stock,serial=netrules-e2e-usr,addr=0x5"]
        # Each virtual hub has exactly one NIC and no host-facing port.
        for i, mac in enumerate(("02:a0:c9:74:01:e1", "02:a0:c9:74:01:e2")):
            cmd += ["-netdev", f"hubport,id=isolated{i},hubid={i}",
                    "-device", f"e1000,netdev=isolated{i},mac={mac},addr=0x{6+i:x},romfile="]
        if data := os.environ.get("QEMU_DATA_DIR"):
            cmd += ["-L", str(Path(data).resolve())]
        emit(f"qemu={accel} cpus=2 memory=896MiB config=256MiB stock_usr=readonly isolated_hubs=2 run={nonce}")
        try:
            result = subprocess.run(cmd, cwd=work, timeout=420)
        finally:
            path = work / "console.log"
            transcript = path.read_text(errors="replace") if path.is_file() else ""
            for line in transcript.splitlines():
                emit(line)
        boots = re.findall(r"^NETWORK_RULES_BOOT phase=([123]) boot=([0-9a-f-]{36}) run=([a-f0-9]{32})$", transcript, re.M)
        phases = re.findall(r"NETWORK_RULES_PHASE_([123])_VERIFIED boots=", transcript)
        reboots = re.findall(r"^NETWORK_RULES_REBOOT completed=([12])$", transcript, re.M)
        if (result.returncode or phases != ["1", "2", "3"] or reboots != ["1", "2"]
                or [int(phase) for phase, _, _ in boots] != [1, 2, 3] or len({boot for _, boot, _ in boots}) != 3
                or any(run != nonce for _, _, run in boots) or "NETWORK_RULES_FAIL" in transcript
                or transcript.count("--- PASS: TestNetworkRulesRebootTLS (") != 3
                or "NETWORK_RULES_ACCEPTANCE_PASS" not in transcript.splitlines()):
            raise SystemExit("three-boot interface rules acceptance failed")
        emit("verdict=passed")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--archive", type=Path, default=os.environ.get("UNRAID_ZIP"))
    parser.add_argument("--accel", choices=("auto","hvf","kvm","tcg"), default="auto")
    parser.add_argument("--log", type=Path)
    args = parser.parse_args()
    if args.archive is None:
        parser.error("supply --archive or UNRAID_ZIP")
    qemu = shutil.which(os.environ.get("QEMU", "qemu-system-x86_64"))
    if not qemu:
        parser.error("install qemu-system-x86_64 or set QEMU")
    stream = args.log.open("x") if args.log else None
    try:
        def emit(line):
            print(line, flush=True)
            if stream:
                print(line, file=stream, flush=True)
        run(args, qemu, emit)
    finally:
        if stream:
            stream.close()
