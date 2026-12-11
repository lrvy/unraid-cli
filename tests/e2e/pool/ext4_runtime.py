"""Pinned stock ext4 checker, tools and drivers from the Unraid 7.4.1 ZIP."""

import hashlib
import lzma
from pathlib import Path

import fscheck_runtime
import zfs_runtime
from runtime import extract_members, release

BZROOT = {
    "etc/mke2fs.conf": ("etc/mke2fs.conf", "237c94d15bc01c3352232f77c6a35da6ced4caca16585bcf05c4755ffb8de12f"),
    "sbin/e2fsck": ("sbin/e2fsck", "f2126bd2874c416c8b0c2b55c5092919148d77de5ea60a3ffebf852a8760a14e"),
    "sbin/mke2fs": ("sbin/mke2fs", "2582958c1cd6a7b79e5422a78509805d2fc359326056cb5693aa23bbada2a550"),
    "sbin/debugfs": ("sbin/debugfs", "32a144b70d45cf1c792429ce0630aad29e215bb6a31ac71ecb961f480973bfcd"),
    "sbin/tune2fs": ("sbin/tune2fs", "2104da944629f7abf28708610cb9b3a83a2feb934029e434ebee4d1c1a321a5f"),
    "lib64/libcom_err.so.2": zfs_runtime.BZROOT["lib64/libcom_err.so.2"],
    "lib64/libe2p.so.2": ("lib64/libe2p.so.2.3", "965e6c5028b11fef4196400910d30b796eca10ba496fbbbba5e54aaa337fb69b"),
    "lib64/libext2fs.so.2": ("lib64/libext2fs.so.2.4", "03c3fe545f27ba7640980865849076cee42d757967e59468c3f61cf9ae0ffb28"),
    "lib64/libss.so.2": ("lib64/libss.so.2.0", "979ec4ae2cd231633c3d639ca641452fd45411999f4eab8df0df9e40171df99e"),
}
EXT_CHECK = fscheck_runtime.SCRIPTS + "ext_check"
BZMODULES = {"usr/" + EXT_CHECK: (EXT_CHECK, "9e52b2ab2bae39fa53577ef89186d4fbdc85ce7993d781aff06c71dba8186030")}

# Paths below kernel/, compressed SHA-256, decompressed SHA-256.
# The release's modules.dep lists the first three as ext4's prerequisites.
MODULES = (
    ("lib/crc/crc16", "de27c7b2835e8a47e2da5fce2432e02d56fdb04a7389219db228400743ddc01c",
     "69b8c9a72a4e20bbdf2e83553213f5d05c628db0b7b00414246cd9bb1aebcaea"),
    ("fs/mbcache", "07912c2e41835d17d4454c45a3b9a864c2217f73ccdf9e66db0caee483eb151d",
     "16c0caa98696244f306542cae559fa6513478ac29819244f5eb5453c9dbdf75e"),
    ("fs/jbd2/jbd2", "f0b36275d0d5fcf1fed528a87eb11196c88c0134a7308e48f7902513987b4938",
     "88cee9d9113f29090e3c14c6559666c5f24a3864289fe0d82e47038285ac12e4"),
    ("fs/ext4/ext4", "10b1a54c9f5a0f426484b0dce4ba561c10771179d8b3c6c127fefc428c4d6c49",
     "f734ee900a8ff4d575f110f7f6323416dcecb24e9be851baa35fa76090f67982"),
)


def extract_modules(cpio, result, work, sevenzip):
    (result / "modules").mkdir()
    paths = []
    for relative, packed_sha, elf_sha in MODULES:
        member = f"lib/modules/6.18.64-Unraid/kernel/{relative}.ko.xz"
        packed = Path(member).name
        extract_members(cpio, "Cpio", {packed: (member, packed_sha)}, work, sevenzip)
        elf = lzma.decompress((work / packed).read_bytes(), format=lzma.FORMAT_XZ, memlimit=128 << 20)
        release.require_digest(member, hashlib.sha256(elf).hexdigest(), elf_sha)
        path = "modules/" + packed.removesuffix(".xz")
        (result / path).write_bytes(elf)
        paths.append(path)
    return paths
