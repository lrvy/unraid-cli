"""Additional pinned OpenZFS members of the official Unraid release."""

import hashlib
import lzma

from runtime import extract_members, release


BZROOT = {
    "bin/mount": ("bin/mount", "b21764590d63fb98d08ce0450b21f26e8bc3a14e20bdfc9e5b63028590521e21"),
    "bin/umount": ("bin/umount", "c1915a534d2126133db1bf1ac11220749d3734f28110b839514d234cabbb43a4"),
    "lib64/libcom_err.so.2": ("lib64/libcom_err.so.2.1", "55a019ba3c05615e04bf9cd03ba060d659c13a421155f5005dec682e9933c07c"),
    "lib64/libcrypto.so.3": ("lib64/libcrypto.so.3", "4336b33d509af4a505b5559a2e3dca58f4b96e7a2b1fb335d36da0dd04a1091e"),
    "lib64/libfdisk.so.1": ("lib64/libfdisk.so.1.1.0", "1b9b92f18079c3ea9dfc3078cb0482a25a973d15821742ade342fe7db4b92b9b"),
    "lib64/libgssapi_krb5.so.2": ("lib64/libgssapi_krb5.so.2.2", "b601ab575ccce52f9c89c07333ac9a1f148c01a7fe738dfe3f40aea0adb66167"),
    "lib64/libk5crypto.so.3": ("lib64/libk5crypto.so.3.1", "23ee2996c2ec0532dc6c5c787e67f8b2aaecbf2fece955a758deecf33364ac6b"),
    "lib64/libkeyutils.so.1": ("lib64/libkeyutils.so.1.10", "beeb21eb38a9cd95199212bac2b5cc2ccdc35861b82fba515cb11cb7e82f08fa"),
    "lib64/libkrb5.so.3": ("lib64/libkrb5.so.3.3", "91b69d253a402664aa4123f7356a968c2976f480e4292c1bfd6b1a4e74f14a11"),
    "lib64/libkrb5support.so.0": ("lib64/libkrb5support.so.0.1", "35417f939613e6aeaa543b22785a8d4e7389a4f6d8cb5cb60cfb4b778bc4253a"),
    "lib64/liblzma.so.5": ("lib64/liblzma.so.5.8.4", "f1e192c813224c082b21778b75283e09dab1762afa1e1581d4e86d5cbfd6d20f"),
    "lib64/libm.so.6": ("lib64/libm.so.6", "1852360c6d08f9316b30351a89c5808bda4424ae626234dbe43bf8ad3f2a5056"),
    "lib64/libnvpair.so.3": ("lib64/libnvpair.so.3.1.0", "33647a72eb40e11c4273ce6de80ac13aa981382b2670fe6d648dd0e222261ffc"),
    "lib64/libresolv.so.2": ("lib64/libresolv.so.2", "e3528cc04ad97e495d1bda52867ec673b146d5248baff909d3ae984c6c6382c1"),
    "lib64/libtirpc.so.3": ("lib64/libtirpc.so.3.0.0", "d2a16f42c577afddb0f6aa95aff8dda67b4a6541a741085430c8c85d03c6d8c7"),
    "lib64/libunwind.so.8": ("lib64/libunwind.so.8.2.0", "83d41f9a227e45683f81af2edbcba1394d11330ce431d742f93c7e44d88efab9"),
    "lib64/libuutil.so.3": ("lib64/libuutil.so.3.0.0", "eb888b392a6e5d92aca6154f75f10d6502faa87df9984a7ec55ca96c16e984d9"),
    "lib64/libzfs.so.7": ("lib64/libzfs.so.7.0.0", "a401459986660a9cb889b752083b9d6e7fea47b02bef0ccfc589483ed10905aa"),
    "lib64/libzfs_core.so.3": ("lib64/libzfs_core.so.3.0.0", "8840df4d6bb68e9f779fc968d215283e2ca7c37b9b61eee762a6537c9ec06179"),
    "sbin/mount.zfs": ("sbin/mount.zfs", "2d555981be4a6268bb7f81192a2b309291ab8f0e4c3be7743dcb61d975815bec"),
    "sbin/sfdisk": ("sbin/sfdisk", "71ff1cd4b247859e16b7ea44fa125e6486bc3f3bef4b4b6d997ef7e109bb14db"),
    "sbin/zfs": ("sbin/zfs", "a506d2997912ee8edb26fade53a10a6c811c3db45d9a891ef93ef23bc87f20ee"),
    "sbin/zpool": ("sbin/zpool", "7b6f4a344e9650c8a4f684207936d3f6c492eeb95eec6cec7577fad2bf52bdec"),
}

# The official bzmodules filesystem is mounted at /usr.
BZMODULES = {
    "usr/sbin/zfs": BZROOT["sbin/zfs"],
    "usr/sbin/zpool": BZROOT["sbin/zpool"],
    "usr/lib64/libreadline.so.8": ("lib64/libreadline.so.8.3", "fc6174807083da655fcde41757ad7af2b01be49c41d51677e1be9b2026a01546"),
}

# guest name, compressed SHA-256, ELF byte count, uncompressed SHA-256.
# The release's modules.dep and the .modinfo sections specify this order.
MODULES = (
    ("spl", "ae69687a69c98c4f5853e5515726a6105ba61703dcc532299d13d31e8251c74a",
     275688, "57904f255423556dd88369d2aee7a6e67119dc471041b220b792c399583da50a"),
    ("zfs", "184c5fe53feb1e11011945a7a7d757bfc0362e518458a257929ce6cf2fc57a8a",
     10074344, "a22ee4edbebaebc776804ef6a14262a15b792b9c56dda3edac52f7ad348d59f9"),
)


def extract_modules(cpio, result, work, sevenzip):
    (result / "modules").mkdir()
    for name, compressed_sha, size, elf_sha in MODULES:
        member = f"lib/modules/6.18.64-Unraid/extra/{name}.ko.xz"
        packed = f"{name}.ko.xz"
        extract_members(cpio, "Cpio", {packed: (member, compressed_sha)}, work, sevenzip)
        decoder = lzma.LZMADecompressor(format=lzma.FORMAT_XZ, memlimit=128 << 20)
        elf = decoder.decompress((work / packed).read_bytes(), max_length=size + 1)
        if not decoder.eof or decoder.unused_data or len(elf) != size:
            raise ValueError(f"{member}: expected one complete XZ stream of {size} bytes")
        if elf[:7] != b"\x7fELF\x02\x01\x01" or elf[16:20] != bytes.fromhex("01003e00"):
            raise ValueError(f"{member}: expected an x86-64 little-endian relocatable ELF")
        release.require_digest(name, hashlib.sha256(elf).hexdigest(), elf_sha)
        with (result / "modules" / f"{name}.ko").open("xb") as out:
            out.write(elf)
