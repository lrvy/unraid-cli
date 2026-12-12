"""Pinned XFS tools and libraries from the official Unraid 7.4.1 release."""
import fscheck_runtime

BZROOT = {
    "sbin/mkfs.xfs": ("sbin/mkfs.xfs", "bcbed34efe9db1e307e79954257a573cc06acd450c91d004f73120c99bd4295f"),
    "sbin/blkid": fscheck_runtime.BZROOT["sbin/blkid"],
    "sbin/sfdisk": fscheck_runtime.BZROOT["sbin/sfdisk"],
    "lib64/libfdisk.so.1": fscheck_runtime.BZROOT["lib64/libfdisk.so.1"],
    "lib64/libinih.so.0": ("lib64/libinih.so.0", "7a56fdf7640073f39e2e48625fefe6ffcb46d51ac88b3792b7bef5b6524fb65e"),
    "lib64/liburcu.so.8": ("lib64/liburcu.so.8.2.0", "a0bf7a90535423de985f7d0128492df0926dd13117efae845a13fb30b2210241"),
    "lib64/liburcu-common.so.8": ("lib64/liburcu-common.so.8.2.0", "37bc8df1c7f4dbaeff1411018502ab557b9729ce37f725d73b1965d290a46ae7"),
}
BZMODULES = {
    "usr/lib64/libreadline.so.8": fscheck_runtime.BZMODULES["usr/lib64/libreadline.so.8"],
}
REPAIR = ("sbin/xfs_repair", "6a413eacafd889990c624b6ef5394808e8f621dc532525e947843e2e51099bf8")
WRAPPER = (fscheck_runtime.SCRIPTS + "xfs_check", "6fe63dae8ad46111ecf6dd403ec54fd304bbe6e8ba2a7adc9f7b7bdb45038934")
DEBUGGER = ("sbin/xfs_db", "e21c7e4603f7909d24ca70a65a393f8fdbb0ea5322ef223a87ffba3e51430b35")
