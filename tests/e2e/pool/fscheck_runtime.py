"""Additional pinned stock files for the single-device Btrfs check guest."""

import runtime
import zfs_runtime


# check.source invokes these coreutils via PATH. The stock wrapper requires
# /bin/bash explicitly, and uses the real Btrfs checker from the base runtime.
BZROOT = {
    "bin/bash": runtime.BZROOT["bin/sh"],
    "bin/basename": ("bin/basename", "3caa4355a0835bcfedefd60714891a10a56d737705913192e8c0cf2852303d42"),
    "bin/cat": ("bin/cat", "b5db9a84ad3b24cde64c385570ec09e368b79bf5dd8bc1bc16944f939d50ba58"),
    "bin/dirname": ("bin/dirname", "ba45e3a0cbd7cf6388b5b9a38880fad8fdc415d77eb01c0b259b4c9ff13eed66"),
    "bin/mkdir": ("bin/mkdir", "7de6cb9e93e7c97ee8a5971d7659b7c84588c8bbc0dcb73853ad4677861c96cb"),
    "bin/rm": ("bin/rm", "e050ec8b76ca8ffa66302da85d9810e3b3d2c4558f0fc75d0de97a221849a133"),
    "lib64/libcap.so.2": ("lib64/libcap.so.2.78", "b8b9f6825400145226ef6d8727f6c23ff3bbc9331980d08e733aa5ab5df12146"),
    "lib64/libelogind.so.0": ("lib64/libelogind.so.0.40.0", "4ceceea43c13b14c989b7226bfcd7ec2606567f2fbe0c11a02b3329bc9a3a258"),
    "lib64/libm.so.6": zfs_runtime.BZROOT["lib64/libm.so.6"],
    "lib64/libproc2.so.1": ("lib64/libproc2.so.1.0.2", "d33b3cc1f76f505fda7528e7771bec0f8faf7a39e649ce664c5fc78673034bb3"),
    "lib64/libfdisk.so.1": zfs_runtime.BZROOT["lib64/libfdisk.so.1"],
    "sbin/blkid": ("sbin/blkid", "b81191fc5f43a5b969ace20b676a2c18ddf483a9c68ede25f6e1d91e4fe8da0d"),
    "sbin/sfdisk": zfs_runtime.BZROOT["sbin/sfdisk"],
}

SCRIPTS = "local/emhttp/plugins/dynamix/scripts/"
BZMODULES = {
    "usr/" + SCRIPTS + "btrfs_check": (SCRIPTS + "btrfs_check", "bc315eda664473b14c55461373907ee6299fe4df1c46cdc7be148c86d84c37de"),
    "usr/" + SCRIPTS + "check.source": (SCRIPTS + "check.source", "34d05d5cd9cca16e9759623c740b764ddd219c55b7cdd4841f94ff3d74aa6eaa"),
    "usr/bin/pgrep": ("bin/pgrep", "6460ad8794dd67e98ced8ff4d5861382dbbb1dc88469bfadb35d2e2bf27195f2"),
    "usr/bin/pkill": ("bin/pkill", "6460ad8794dd67e98ced8ff4d5861382dbbb1dc88469bfadb35d2e2bf27195f2"),
    "usr/lib64/libreadline.so.8": zfs_runtime.BZMODULES["usr/lib64/libreadline.so.8"],
    "usr/local/sbin/mdcmd": ("local/sbin/mdcmd", "335f7b392b4ccbc0b2a0678d5dd6d8ddc6cf784476e75e2d2ed2295d616e948b"),
}
