#!/usr/bin/env python3
"""Extract the Unraid 7.4.1 kernel and static Docker runtime for the local guest.

Usage: python3 extract.py unRAIDServer-7.4.1-x86_64.zip EMPTY_OUTPUT_DIRECTORY
Requires Python 3 and a 7zz/7z build with SquashFS/ZSTD support.
The archive is supplied by the user. No network access or root privileges are needed.
"""

import argparse
import hashlib
import lzma
import os
from pathlib import Path, PureWindowsPath
import re
import shutil
import stat
import subprocess
import sys
import tempfile
import zipfile

# https://releases.unraid.net/json?includePublic=1, version 7.4.1, x86_64.
ZIP_SHA256 = "3372cf69676d28c31e9e92e2d6f9ebfe51b8fdabfe23d965a059a090a516c3b7"
# SHA-256 of each regular file under bin/ in the verified bzmodules SquashFS.
RUNTIME = {
    "containerd": "90ff7267f00146a35bc645e57fb52a410788bb6c5ec65b83352835ce319d8309",
    "containerd-shim-runc-v2": "669bd50c794abd12a6b180fc5782a8bc9bc26a581a537a03d56fdde15325e0ca",
    "ctr": "c6e18891562f6eb3d0182a354ca6d7fa85ec2e059a4e5f99c687324931a70fdc",
    "docker": "6f7a95d27f98fc8c5f6b220898988bf8f61dd9b040936797917cbdc72c6cabe6",
    "docker-init": "5ccb076690ac3d060511c63d02194bd5cefaba8dbf225fd60b26283eb1055e4b",
    "docker-proxy": "905781d65ff8e3e9e06fdc2f50a243c454d112130f895e516285b472d49045c4",
    "dockerd": "8368ccb76a1216965ace32d09a2160526c5002568ec51fd99f91c8a18dddad09",
    "runc": "f785d0e865410fd1460478ce2bbdaa79158f18753e4894ce95e4f401943f96e9",
}


# SHA-256 after XZ decompression, from the verified Unraid 6.18.64 kernel package.
MODULES = {
    "llc": "c187f5905e780e55f563457c02b6bc5a97be7599b27b2ae52a4b0f69f481f8a5",
    "stp": "8f09bf9c9fe827c8a09b2c4382e68ab1bb53e3f9571b0693e572c14337e5d77f",
    "bridge": "f0a71a13c4643c2678e281aa1808d6ac21ca886b2753b61608fbe1c701f81109",
    "veth": "ac10c32d429bd08745d8174970bf8e36e2235b2669d8856a49104239b7027590",
}
BUILTIN_MEMBER = "lib/modules/6.18.64-Unraid/modules.builtin"
BUILTIN_SHA256 = "a10956f5e365b5b627ee8bddfb3f079b3d8456f086cfb6253e1b2f0ef96de1fd"
VERSION_MEMBER = "etc/unraid-version"
VERSION_SHA256 = "75a08356f38b40565b8543832c78f83b8c957221638b20cd6452a6d20a31ceef"
NET_MODULES = "lib/modules/6.18.64-Unraid/kernel/net/"
MODULE_PATHS = {NET_MODULES + path: name for name, path in (
    ("llc", "llc/llc.ko.xz"), ("stp", "802/stp.ko.xz"), ("bridge", "bridge/bridge.ko.xz"),
)}
MODULE_PATHS["lib/modules/6.18.64-Unraid/kernel/drivers/net/veth.ko.xz"] = "veth"


def sha256(stream, destination=None):
    digest = hashlib.sha256()
    for chunk in iter(lambda: stream.read(1024 * 1024), b""):
        digest.update(chunk)
        if destination is not None:
            destination.write(chunk)
    return digest.hexdigest()


def require_digest(name, observed, expected):
    if observed != expected:
        raise ValueError(f"{name}: SHA-256 mismatch (expected {expected}, got {observed})")


def check_zip_paths(archive):
    seen = set()
    for entry in archive.infolist():
        name = entry.orig_filename
        path = name[:-1] if name.endswith("/") else name
        if (name != entry.filename or "\\" in name or PureWindowsPath(name).drive
                or any(part in ("", ".", "..") for part in path.split("/"))
                or path in seen or stat.S_ISLNK(entry.external_attr >> 16)):
            raise ValueError(f"unsafe or duplicate ZIP member: {name!r}")
        seen.add(path)


def copy_verified_member(archive, name, output):
    manifest = archive.getinfo(name + ".sha256")
    if manifest.file_size > 128:
        raise ValueError(f"{manifest.filename}: invalid checksum file size")
    expected = archive.read(manifest).decode("ascii").strip()
    if not re.fullmatch("[0-9a-f]{64}", expected):
        raise ValueError(f"{manifest.filename}: invalid SHA-256")
    with archive.open(name) as source, output.open("xb") as dest:
        require_digest(name, sha256(source, dest), expected)



def read_exact(stream, size):
    data = stream.read(size)
    if len(data) != size:
        raise ValueError("truncated bzroot CPIO stream")
    return data


def read_newc(stream, selected):
    """Consume one newc archive. Only return the exact requested regular files."""
    found = {}
    while True:
        header = read_exact(stream, 110)
        if header[:6] != b"070701" or not re.fullmatch(b"[0-9a-fA-F]{104}", header[6:]):
            raise ValueError("invalid bzroot newc header")
        fields = [int(header[i:i + 8], 16) for i in range(6, 110, 8)]
        mode, nlinks, size, namesize = fields[1], fields[4], fields[6], fields[11]
        if not 1 <= namesize <= 4096:
            raise ValueError("invalid newc path length")
        raw_name = read_exact(stream, namesize)
        if raw_name[-1:] != b"\0" or b"\0" in raw_name[:-1]:
            raise ValueError("invalid newc filename")
        name = raw_name[:-1].decode("utf-8")
        read_exact(stream, -(110 + namesize) % 4)
        if name == "TRAILER!!!":
            if size or found.keys() != set(selected.values()):
                raise ValueError("invalid bzroot trailer or missing selected member")
            return found
        if name in selected:
            key = selected[name]
            if key in found or not stat.S_ISREG(mode) or nlinks != 1 or size > 2 * 1024 * 1024:
                raise ValueError(f"invalid bzroot member: {name}")
            found[key] = read_exact(stream, size)
        else:
            # Ignore unselected members, including every symlink and device node.
            remaining = size
            while remaining:
                chunk = min(remaining, 1024 * 1024)
                read_exact(stream, chunk)
                remaining -= chunk
        read_exact(stream, -size % 4)


def extract_bzroot(bzroot, runtime, sevenzip):
    with bzroot.open("rb", buffering=0) as root:
        # The official bzroot starts with the uncompressed microcode archive.
        read_newc(root, {})
        padding = -root.tell() % 512
        if read_exact(root, padding) != bytes(padding):
            raise ValueError("invalid padding after the microcode archive")
        offset = root.tell()
        if read_exact(root, 4) != bytes.fromhex("28b52ffd"):
            raise ValueError("expected Zstandard frame after the microcode archive")
        root.seek(offset)
        command = [sevenzip, "x", "-tzstd", "-si", "-so"]
        with subprocess.Popen(command, stdin=root, stdout=subprocess.PIPE) as decoder:
            members = read_newc(decoder.stdout, {
                **MODULE_PATHS, BUILTIN_MEMBER: "modules.builtin", VERSION_MEMBER: "unraid-version",
            })
            # Consume the remainder so the decoder also verifies the frame checksum.
            if any(decoder.stdout.read(513)) or decoder.stdout.read(1):
                raise ValueError("unexpected data after the bzroot CPIO trailer")
            if decoder.wait():
                raise ValueError(f"7-Zip could not decompress bzroot (exit {decoder.returncode})")
    version = members.pop("unraid-version")
    require_digest(VERSION_MEMBER, hashlib.sha256(version).hexdigest(), VERSION_SHA256)
    with (runtime / "unraid-version").open("xb") as dest:
        dest.write(version)
    builtin = members.pop("modules.builtin")
    require_digest(BUILTIN_MEMBER, hashlib.sha256(builtin).hexdigest(), BUILTIN_SHA256)
    modules = runtime / "modules"
    modules.mkdir()
    with (modules / "modules.builtin").open("xb") as dest:
        dest.write(builtin)
    for name, compressed in members.items():
        elf = lzma.decompress(compressed, format=lzma.FORMAT_XZ)
        if elf[:7] != b"\x7fELF\x02\x01\x01" or elf[16:20] != bytes.fromhex("01003e00"):
            raise ValueError(f"{name}: expected little-endian x86-64 relocatable ELF")
        require_digest(name, hashlib.sha256(elf).hexdigest(), MODULES[name])
        with (modules / (name + ".ko")).open("xb") as out:
            out.write(elf)


def extract(zip_path, output):
    if output.is_symlink() or (output.exists() and (not output.is_dir() or any(output.iterdir()))):
        raise ValueError(f"output must be a new or empty directory: {output}")
    parent = output.parent.resolve(strict=True)
    if not output.name or output.name in (".", ".."):
        raise ValueError("specify a named output directory")
    sevenzip = shutil.which("7zz") or shutil.which("7z")
    if not sevenzip:
        raise ValueError("7zz or 7z with SquashFS/ZSTD support is required")

    # Work on the destination filesystem. A failed validation leaves the output untouched.
    with tempfile.TemporaryDirectory(prefix=".docker-extract-", dir=parent) as work:
        work = Path(work)
        result = work / "result"
        result.mkdir(mode=0o700)
        binaries = result / "runtime" / "bin"
        binaries.mkdir(parents=True)
        image = work / "bzmodules"
        bzroot = work / "bzroot"
        with zip_path.open("rb") as source:
            if not stat.S_ISREG(os.fstat(source.fileno()).st_mode):
                raise ValueError(f"expected a regular ZIP file: {zip_path}")
            require_digest(zip_path, sha256(source), ZIP_SHA256)
            source.seek(0)
            with zipfile.ZipFile(source) as archive:
                check_zip_paths(archive)
                copy_verified_member(archive, "bzimage", result / "bzimage")
                copy_verified_member(archive, "bzmodules", image)
                copy_verified_member(archive, "bzroot", bzroot)

        extract_bzroot(bzroot, result / "runtime", sevenzip)

        for name, expected in RUNTIME.items():
            path = binaries / name
            # Stream one regular file into our own destination. Never unpack archive paths.
            with path.open("xb") as dest:
                command = [sevenzip, "x", "-tSquashFS", "-so", "-y", "--", str(image), "bin/" + name]
                done = subprocess.run(command, stdout=dest, stderr=subprocess.PIPE)
            if done.returncode:
                detail = done.stderr.decode(errors="replace").strip()
                raise ValueError(f"cannot extract bin/{name}: 7-Zip exited {done.returncode}: {detail}")
            with path.open("rb") as binary:
                require_digest("bin/" + name, sha256(binary), expected)
            path.chmod(0o755)
        # On Linux/macOS this can replace an empty directory, never a nonempty one.
        result.rename(parent / output.name)


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("zipfile", type=Path)
    parser.add_argument("output", type=Path)
    args = parser.parse_args()
    try:
        extract(args.zipfile, args.output)
    except (OSError, ValueError, KeyError, zipfile.BadZipFile, lzma.LZMAError) as error:
        parser.exit(1, f"extract: {error}\n")
    print(f"Verified Unraid 7.4.1 version file, kernel, {len(MODULES)} bridge modules, the built-in module index and {len(RUNTIME)} Docker runtime binaries in {args.output}")


if __name__ == "__main__":
    main()
