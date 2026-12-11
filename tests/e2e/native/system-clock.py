#!/usr/bin/env python3
"""Check system.time.set on a new diskless QEMU guest with a private RTC."""
import argparse
import hashlib
import os
from pathlib import Path
import secrets
import shutil
import subprocess
import sys
import tempfile
import zipfile

sys.dont_write_bytecode = True
HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[2]
sys.path.insert(0, str(HERE.parent / "docker"))
from run import accelerator, newc
sys.path.insert(0, str(HERE.parent / "pool"))
from runtime import BZROOT, extract_members, release, unpack_main_cpio

DATE_SHA = "6b8d985a5d0c2960bd35412eb15cd35e6162868892384ad9687d40fd66ba62d1"


def run(archive, accel, tmp):
    sevenzip = shutil.which("7zz") or shutil.which("7z")
    qemu = shutil.which(os.environ.get("QEMU", "qemu-system-x86_64"))
    if not sevenzip or not qemu:
        raise ValueError("install 7-Zip and QEMU (or set QEMU to the executable)")
    with archive.open("rb") as source:
        release.require_digest(archive, release.sha256(source), release.ZIP_SHA256)
        source.seek(0)
        with zipfile.ZipFile(source) as official:
            release.check_zip_paths(official)
            for name in ("bzimage", "bzroot"):
                release.copy_verified_member(official, name, tmp / name)
    print(f"unraid_zip_sha256={release.ZIP_SHA256}", flush=True)
    unpack_main_cpio(tmp / "bzroot", tmp / "root.cpio", sevenzip)
    members = {name: BZROOT[name] for name in
               (release.VERSION_MEMBER, "lib64/ld-linux-x86-64.so.2", "lib64/libc.so.6")}
    members["bin/date"] = ("bin/date", DATE_SHA)
    extract_members(tmp / "root.cpio", "Cpio", members, tmp, sevenzip)
    files = {name: tmp / name for name in members}
    nonce = secrets.token_hex(16)
    files["clock-owner"] = tmp / "clock-owner"
    files["clock-owner"].write_text(nonce)
    # The key lives only in the host's private build directory and the guest's RAM.
    cert, key = tmp / "cert.pem", tmp / "key.pem"
    subprocess.run(["openssl", "req", "-x509", "-nodes", "-newkey", "rsa:2048", "-days", "2",
                    "-subj", "/CN=clock-acceptance", "-addext", "subjectAltName=IP:127.0.0.1",
                    "-keyout", key, "-out", cert], check=True, stderr=subprocess.DEVNULL)
    files.update({"tls/cert.pem": cert, "tls/key.pem": key})
    env = dict(os.environ, GOOS="linux", GOARCH="amd64", CGO_ENABLED="0", GOWORK="off",
               GOFLAGS="", GOPROXY="off", GOTOOLCHAIN="local")
    for name, package in (("init", "./tests/e2e/native/testdata/system-clock-init.go"),
                          ("unraid-agent", "./cmd/unraid-agent"), ("unraid-cli", "./cmd/unraid-cli")):
        path = tmp / name
        subprocess.run(["go", "build", "-trimpath", "-buildvcs=false", "-o", path, package],
                       cwd=ROOT, env=env, check=True)
        files[name] = path
    for name in ("bzimage", "bin/date", "init", "unraid-agent", "unraid-cli"):
        with (tmp / name).open("rb") as src:
            print(f"{name}_sha256={hashlib.file_digest(src, 'sha256').hexdigest()}", flush=True)
    newc(tmp / "initrd.gz", files)
    cmd = [qemu, "-name", "unraid-clock-acceptance", "-machine", f"q35,usb=off,accel={accel}",
           "-smbios", "type=1,manufacturer=QEMU,product=UnraidClockAcceptance",
           "-cpu", "max" if accel == "tcg" else "host", "-smp", "2", "-m", "512",
           "-no-user-config", "-nodefaults", "-no-reboot", "-nic", "none", "-display", "none",
           "-monitor", "none", "-serial", "file:console.log", "-rtc", "base=utc,clock=vm,driftfix=none",
           "-kernel", "bzimage", "-initrd", "initrd.gz", "-append",
           "console=ttyS0 rdinit=/init loglevel=3 panic=1 unraid_cli_clock_acceptance=" + nonce]
    if data := os.environ.get("QEMU_DATA_DIR"):
        cmd += ["-L", str(Path(data).resolve())]
    print(f"qemu={accel} cpu=2 ram=512MiB disks=0 nics=0 rtc=vm", flush=True)
    try:
        result = subprocess.run(cmd, cwd=tmp, timeout=150)
    finally:
        serial = tmp / "console.log"
        log = serial.read_text(errors="replace") if serial.exists() else ""
        print(log, end="", flush=True)
    if result.returncode or "CLOCK_ACCEPTANCE_PASS" not in log.splitlines():
        raise SystemExit("system clock acceptance did not pass")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--archive", type=Path, default=os.environ.get("UNRAID_ZIP"))
    parser.add_argument("--accel", choices=("auto", "hvf", "kvm", "tcg"), default="auto")
    args = parser.parse_args()
    if args.archive is None:
        parser.error("supply --archive or set UNRAID_ZIP")
    with tempfile.TemporaryDirectory(prefix="unraid-clock-") as directory:
        run(args.archive, accelerator(args.accel), Path(directory))
