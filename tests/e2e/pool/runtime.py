"""Build the offline Unraid 7.4.1 runtime for the disposable Btrfs guest."""

import importlib.util
import os
from pathlib import Path
import shutil
import stat
import subprocess
import tempfile
import zipfile


# Share the release checksum, ZIP path checks and inner-image checksum checks
# with the Docker runner even when this file is invoked from another directory.
_docker_extract = Path(__file__).resolve().parents[1] / "docker" / "extract.py"
_spec = importlib.util.spec_from_file_location("unraid_docker_extract", _docker_extract)
release = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(release)

# Exact regular files in bzroot's main CPIO. Keys are guest lookup paths.
# For /bin/sh and library SONAME symlinks, install the verified target bytes
# at the lookup path since the shared newc writer accepts regular files.
BZROOT = {
    "bin/sh": ("bin/bash", "a48e4c6d66e5b6b9683fa87a11e266599e17968ce04c179a06a679521aad7bad"),
    "bin/findmnt": ("bin/findmnt", "f09144dc8ba62fcffcc1c2d9cc0cf153a6463b554d120aab428491ead3234d33"),
    "bin/lsblk": ("bin/lsblk", "26a64f642cc5aa4cadd2c74b22888f5dd4eeb16d4464404f9aab8eb5874d972b"),
    "bin/mv": ("bin/mv", "97ef2ed20fc4aea9b4d3c3f5c76f1642411d855df5dfa4cc66af7984d686fa56"),
    "bin/sleep": ("bin/sleep", "de22f622e25ea062b6565e739880016741860179fcf6f7b426c6c2b2ab34f699"),
    "sbin/btrfs": ("sbin/btrfs", "43df663b6ab566c89d53f73342f0f713ceb8e9db026e17b6ea8f89a2bfeb027f"),
    "sbin/mkfs.btrfs": ("sbin/mkfs.btrfs", "9c0fcbff89597e3a18d8ba58ee007d14a16d776a06bb3e24fffe8752dfd27608"),
    "lib64/ld-linux-x86-64.so.2": ("lib64/ld-linux-x86-64.so.2", "65ba112f42affb7db3db5d97574229966dc3a5cb420ad675bd0238fc4ec148ce"),
    "lib64/libacl.so.1": ("lib64/libacl.so.1.2.2400", "68e579edf1a6009480b318d7c33140d0b3efd130967a132dda164fa460cfdb33"),
    "lib64/libattr.so.1": ("lib64/libattr.so.1.1.2600", "09da19019c82f8739bb8b92cb08ed462df39556cf99333650294dd6d3acda171"),
    "lib64/libblkid.so.1": ("lib64/libblkid.so.1.1.0", "a25d3266dc02e6a39a080af24a6bd38e6322d7a2342d77b9d5440f110457ae23"),
    "lib64/libc.so.6": ("lib64/libc.so.6", "bfd644e32e5f48f531c241b19f2a1f0e55acf37a7f337b96b5815977011859f5"),
    "lib64/libmount.so.1": ("lib64/libmount.so.1.1.0", "c0409cf46d50910d270bbc1acc1b5df02a1157d2426dda97cd5f5c7d0ae5855b"),
    "lib64/libsmartcols.so.1": ("lib64/libsmartcols.so.1.1.0", "212003c1cb90fe0384f111290e05c4208571f96135bc14efcef06d90f92d2462"),
    "lib64/libtinfo.so.6": ("lib64/libtinfo.so.6.6", "4bb3a61f028a6cccedf372470b8b47389c813205eca184d81730d7c9f12f173f"),
    "lib64/libudev.so.1": ("lib64/libudev.so.1.7.15", "67675b26c485993323aeea094e683e7d677d672a57224d3145c7ef1266e3560b"),
    "lib64/libuuid.so.1": ("lib64/libuuid.so.1.3.0", "71e0aa2571204de9457964607cce80460fffa437fd6e402d4850ff5c1316a6e7"),
    "lib64/libz.so.1": ("lib64/libz.so.1.4", "708ba285921fd6e78608b0efe0109a23333099a76315132fae068693cc7f4317"),
    "lib64/libzstd.so.1": ("lib64/libzstd.so.1.5.7", "fb642ffa9a1d4741d70cf69e8d8b036a123fe2353853abd9e75f583d28714303"),
    release.VERSION_MEMBER: (release.VERSION_MEMBER, release.VERSION_SHA256),
    release.BUILTIN_MEMBER: (release.BUILTIN_MEMBER, release.BUILTIN_SHA256),
}

# The official bzmodules SquashFS is mounted at /usr.
BZMODULES = {
    # glibc loads this on demand when the scrub command cancels its worker threads.
    "usr/lib64/libgcc_s.so.1": ("lib64/libgcc_s.so.1", "d7a42922ea8829e1d9d654753bb09b1c8199ff9b8dcb4c844881f350dc0029de"),
    "usr/lib64/liblzo2.so.2": ("lib64/liblzo2.so.2.0.0", "2dbe2d52c9e9460dae272c9e8a8972056ce8346d41ce8f99dd5d9bafa8746e41"),
}

# modules.builtin lists all three. No loadable drivers or insmod step needed.
BUILTIN_DRIVERS = {
    "kernel/fs/btrfs/btrfs.ko",
    "kernel/drivers/virtio/virtio_pci.ko",
    "kernel/drivers/block/virtio_blk.ko",
}


def unpack_main_cpio(bzroot, cpio, sevenzip):
    with bzroot.open("rb", buffering=0) as source:
        release.read_newc(source, {})  # skip the uncompressed CPU microcode
        padding = -source.tell() % 512
        if release.read_exact(source, padding) != bytes(padding):
            raise ValueError("invalid padding after bzroot microcode")
        offset = source.tell()
        if release.read_exact(source, 4) != bytes.fromhex("28b52ffd"):
            raise ValueError("expected compressed main CPIO after bzroot microcode")
        source.seek(offset)
        with cpio.open("xb") as dest:
            subprocess.run([sevenzip, "x", "-tzstd", "-si", "-so"], stdin=source,
                           stdout=dest, check=True)


def extract_members(image, kind, members, result, sevenzip):
    for guest, (member, digest) in members.items():
        path = result / guest
        path.parent.mkdir(parents=True, exist_ok=True)
        with path.open("xb") as dest:
            subprocess.run([sevenzip, "x", "-t" + kind, "-so", "-y", "--", str(image), member],
                           stdout=dest, check=True)
        with path.open("rb") as data:
            if ".so." in path.name or path.suffix == ".so":
                if data.read(4) != b"\x7fELF":
                    raise ValueError(f"{member}: library lookup must resolve to an ELF file")
                data.seek(0)
            release.require_digest(member, release.sha256(data), digest)
        path.chmod(0o644 if guest in (release.VERSION_MEMBER, release.BUILTIN_MEMBER) else 0o755)


def build_runtime(archive: Path, output: Path, filesystem="btrfs", schedules=False, trim=False) -> dict[str, Path]:
    """Return 'bzimage' for QEMU and root-relative guest paths for newc()."""
    if output.is_symlink() or (output.exists() and (not output.is_dir() or any(output.iterdir()))):
        raise ValueError(f"output must be a new or empty directory: {output}")
    if not output.name or output.name in (".", ".."):
        raise ValueError("specify a named output directory")
    sevenzip = shutil.which("7zz") or shutil.which("7z")
    if not sevenzip:
        raise ValueError("7zz or 7z with CPIO, SquashFS and ZSTD support is required")
    output = output.parent.resolve(strict=True) / output.name
    with tempfile.TemporaryDirectory(prefix=".pool-extract-", dir=output.parent) as tmp:
        work = Path(tmp)
        result = work / "result"
        result.mkdir(mode=0o700)
        with archive.open("rb") as source:
            if not stat.S_ISREG(os.fstat(source.fileno()).st_mode):
                raise ValueError(f"expected a regular ZIP file: {archive}")
            release.require_digest(archive, release.sha256(source), release.ZIP_SHA256)
            source.seek(0)
            with zipfile.ZipFile(source) as official:
                release.check_zip_paths(official)
                release.copy_verified_member(official, "bzimage", result / "bzimage")
                release.copy_verified_member(official, "bzroot", work / "bzroot")
                release.copy_verified_member(official, "bzmodules", work / "bzmodules")
        unpack_main_cpio(work / "bzroot", work / "main.cpio", sevenzip)
        root_members, usr_members = dict(BZROOT), dict(BZMODULES)
        module_paths = []
        if trim and filesystem in ("btrfs", "xfs"):
            root_members["sbin/fstrim"] = ("sbin/fstrim", "675d466071dcec208b17c4afd55be9848e63cdbdafca78e85381a7f0ed57419b")
        if schedules:
            import schedule_runtime
            root_members.update(schedule_runtime.BZROOT)
            usr_members.update(schedule_runtime.BZMODULES)
        if filesystem == "zfs":
            import zfs_runtime
            root_members.update(zfs_runtime.BZROOT)
            usr_members.update(zfs_runtime.BZMODULES)
            zfs_runtime.extract_modules(work / "main.cpio", result, work, sevenzip)
            module_paths = [f"modules/{name}.ko" for name, _, _, _ in zfs_runtime.MODULES]
        elif filesystem in ("fscheck", "xfs-fscheck", "ext4-repair", "xfs-repair"):
            import fscheck_runtime
            root_members.update(fscheck_runtime.BZROOT)
            usr_members.update(fscheck_runtime.BZMODULES)
            if filesystem == "ext4-repair":
                import ext4_runtime
                root_members.update(ext4_runtime.BZROOT)
                usr_members.update(ext4_runtime.BZMODULES)
                module_paths = ext4_runtime.extract_modules(work / "main.cpio", result, work, sevenzip)
        elif filesystem not in ("btrfs", "xfs"):
            raise ValueError(f"unsupported pool filesystem: {filesystem}")
        if filesystem in ("xfs", "xfs-fscheck", "xfs-repair"):
            import xfs_runtime
            root_members.update(xfs_runtime.BZROOT)
            usr_members.update(xfs_runtime.BZMODULES)
            if filesystem != "xfs":
                root_members["sbin/xfs_repair"] = xfs_runtime.REPAIR
                usr_members["usr/" + xfs_runtime.WRAPPER[0]] = xfs_runtime.WRAPPER
            if filesystem == "xfs-repair":
                usr_members["usr/sbin/xfs_db"] = xfs_runtime.DEBUGGER
        extract_members(work / "main.cpio", "Cpio", root_members, result, sevenzip)
        extract_members(work / "bzmodules", "SquashFS", usr_members, result, sevenzip)
        drivers = (result / release.BUILTIN_MEMBER).read_text(encoding="ascii").splitlines()
        if not BUILTIN_DRIVERS.issubset(drivers):
            raise ValueError("Unraid kernel is missing a built-in Btrfs or virtio driver")
        if filesystem in ("xfs", "xfs-fscheck", "xfs-repair") and "kernel/fs/xfs/xfs.ko" not in drivers:
            raise ValueError("Unraid kernel is missing the built-in XFS driver")
        result.rename(output)
    return {guest: output / guest for guest in ("bzimage", *root_members, *usr_members, *module_paths)}
