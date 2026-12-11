#!/usr/bin/env python3
"""Opt-in CLI acceptance on an isolated Unraid 7.4.1 guest.

Pass --boot-id from /proc/sys/kernel/random/boot_id in the intended guest.
Set SSL_CERT_FILE to trust the guest agent's TLS certificate. The active phase
needs a started array and enabled SMB and NFS. It creates two fresh shares.
Run the global phase with the array already stopped and the observed original
shareUserExclusive value. The cleanup phase needs a separate, unused .cfg
fixture with the comment 'cli-e2e-orphan'. The mover phase starts one native,
host-wide pass. The mover-settings phase restores the supplied logging setting.
Use --with-newperms to exercise New Permissions inside the fresh test share.
With exclusive shares enabled, use --exclusive-pool POOL to require emhttp
to confirm that each new share is exclusive to that existing pool.
For the undo phase, run guest-queue.php BOOT_ID on the isolated guest and
pass its native job digest as --expected-job. The fixture uses the installed
WebGUI handler to queue one read-only search. It works with a stopped array.
No phase changes the array state.
"""
import argparse
from concurrent.futures import ThreadPoolExecutor
import hashlib
import ipaddress
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import time
from urllib.parse import urlsplit
import uuid


def require(condition, message):
    if not condition:
        raise RuntimeError(message)


class Guest:
    def __init__(self, args):
        url = urlsplit(args.server)
        require(url.scheme == "https" and url.username is None and url.password is None
                and not url.query and not url.fragment and url.path in ("", "/")
                and ipaddress.ip_address(url.hostname).is_loopback,
                "a direct, literal loopback HTTPS endpoint is required")
        self.binary = [args.cli, "--server", args.server, "--token-file", str(args.token_file)]
        self.native = "boot:" + hashlib.sha256(str(args.boot_id).encode()).hexdigest()
        # Ignore proxy configuration even if the local machine has a catch-all proxy.
        self.env = {**os.environ, "NO_PROXY": "*", "no_proxy": "*"}
        self.passed = set()

    def cli(self, *args, raw=False, expect_http=None):
        result = subprocess.run([*self.binary, *args], capture_output=True,
                                env=self.env, timeout=390, check=False)
        if result.returncode:
            # The CLI emits a request UUID before dispatch. Preserve it for lookup
            # after a failed call, without printing token paths or request payloads.
            ids = re.findall(rb'(?m)^[0-9a-f-]{36}$', result.stderr)
            identifier = (" request=" + ids[0].decode()) if ids else ""
            status = re.search(rb'HTTP ([0-9]{3})', result.stderr)
            if expect_http and status and int(status[1]) == expect_http:
                return
            http = (" HTTP " + status[1].decode()) if status else ""
            raise RuntimeError(f"{' '.join(args[:2])} exited {result.returncode}{http}{identifier}")
        require(expect_http is None, f"{' '.join(args[:2])} unexpectedly succeeded")
        return result.stdout if raw else json.loads(result.stdout)

    def verify_guest(self):
        info = self.cli("info")
        require(info["capabilities"]["keys"]["local"]["version"] == self.native,
                "agent does not match the supplied guest boot ID")
        version = self.read("software.os_update.check")["values"]["installed"]
        require(version == "7.4.1", "guest OS must be 7.4.1")

    def read(self, action, **fields):
        return self.cli("call", action, "--input", json.dumps(fields))

    def record(self, action):
        self.passed.add(action)
        print(json.dumps({"action": action, "status": "passed"}), flush=True)

    def plan(self, action, form):
        plan = self.cli("plan", action, "--input", form)
        require(plan["backend"] == "local" and plan["native_version"] == self.native
                and plan["versions"] and all(v.startswith("native:") for v in plan["versions"].values()),
                "plan is not bound to the expected native guest")
        return plan["id"]

    def write(self, action, *, wait_seconds=0, **fields):
        form = json.dumps(fields)
        plan = self.plan(action, form)
        run = self.cli("call", action, "--input", form, "--plan", plan, "--apply")
        deadline = time.monotonic() + wait_seconds
        while run["status"] in ("pending", "running", "unknown") and time.monotonic() < deadline:
            time.sleep(1)
            run = self.cli("run", "lookup", run["request_id"])
        require(run["status"] == "succeeded" and run["results"]
                and all(r["status"] == "succeeded" and r["evidence"].get("ref") for r in run["results"]),
                f"{action} has insufficient native evidence (request={run.get('request_id')})")
        require(self.cli("run", "lookup", run["request_id"]) == run, f"{action} receipt lookup mismatch")
        return run["results"][0]["evidence"]


def create_directory_concurrently(g, share):
    action = "shares.directory.create"
    request = str(uuid.uuid4())
    form = json.dumps({"target": share, "path": "empty-dir"})
    plan = g.plan(action, form)
    invocation = ("call", action, "--input", form, "--plan", plan, "--apply", "--request-id", request)
    with ThreadPoolExecutor(max_workers=2) as clients:
        calls = [clients.submit(g.cli, *invocation) for _ in range(2)]
        receipts = [call.result() for call in calls]
    final = g.cli("run", "lookup", request)
    require(final["status"] == "succeeded" and len(final["results"]) == 1
            and all(r["id"] == final["id"] and r["request_id"] == request for r in receipts),
            "concurrent creates did not refer to one succeeded receipt")
    require(g.cli(*invocation) == final, "replay differs from the completed receipt")

    conflict = json.dumps({"target": share, "path": "unexpected-conflicting-directory"})
    g.cli("call", action, "--input", conflict, "--plan", plan, "--apply", "--request-id", request,
          expect_http=409)
    g.cli("call", action, "--input", form, "--plan", plan, "--apply", "--request-id", str(uuid.uuid4()),
          expect_http=409)
    require(set(g.read("shares.files.list", target=share)["items"]) == {"source.bin", "empty-dir"},
            "stale or conflicting create changed the test share")
    print(json.dumps({"scenario": "concurrent_directory_create", "request": request,
                      "receipt": final["id"], "stale_http": 409, "conflict_http": 409}), flush=True)
    return final["results"][0]["evidence"]


def active(g, share, tmp, with_newperms, exclusive_pool):
    second = share + "-b"
    marker = "cli-e2e-" + uuid.uuid4().hex
    owned = []
    payload = b"isolated share acceptance\x00\xff"
    digest = hashlib.sha256(payload).hexdigest()
    names = {"source.bin", "copy.bin", "renamed.bin"}
    try:
        placement = {"cache_pool": exclusive_pool, "cache_policy": "only"} if exclusive_pool else {}
        for name in (share, second):
            g.write("shares.create", target=name, comment=marker, **placement)
            owned.append(name)
            if exclusive_pool:
                config = g.read("shares.config.get", target=name)["values"]
                require(config.get("exclusive") == "yes" and config.get("cache_pool") == exclusive_pool,
                        "emhttp did not confirm the new exclusive share")
            require(g.read("shares.list.get", target=name)["items"] == [name], "created share not listed")
        g.record("shares.create")
        g.record("shares.list.get")
        g.write("shares.config.update", target=share, comment=marker + "-edited")
        for name, comment in [(share, marker + "-edited"), (second, marker)]:
            require(g.read("shares.config.get", target=name)["values"]["comment"] == comment,
                    "share comment readback mismatch")
        g.record("shares.config.update")
        g.record("shares.config.get")
        renamed = share + "-r"
        g.write("shares.rename", target=second, new_name=renamed)
        owned[-1] = renamed
        second = renamed
        require(g.read("shares.config.get", target=second)["values"]["comment"] == marker,
                "renamed share lost its settings")
        g.record("shares.rename")

        src = tmp / "fixture.bin"
        src.write_bytes(payload)
        meta = g.cli("artifact", "put", "--file", str(src), "--action", "shares.file.write",
                     "--target", "share:" + share)
        ev = g.write("shares.file.write", target=share, path="source.bin", artifact_id=meta["id"])
        require(ev["values"]["sha256"] == digest and int(ev["values"]["size"]) == len(payload),
                "uploaded file mismatch")
        g.record("shares.file.write")
        require(g.read("shares.files.list", target=share)["items"] == ["source.bin"],
                "unexpected share entries")
        g.record("shares.files.list")
        ev = g.write("shares.file.permissions.update", target=share, path="source.bin", mode="640")
        require(ev["values"]["mode"] == "640", "mode readback mismatch")
        g.record("shares.file.permissions.update")
        ev = create_directory_concurrently(g, share)
        require(ev["values"]["mode"] == "777", "new directory mode mismatch")
        g.record("shares.directory.create")
        ev = g.write("shares.file.permissions.update", target=share, path="empty-dir", recursive=True, mode="755")
        require(ev["values"]["entries"] == "1" and ev["values"]["mode"] == "755",
                "recursive directory mode mismatch")
        hits = g.read("shares.files.search", target=share, pattern="*.BIN")
        require(hits["items"] == ["source.bin"] and not hits["truncated"], "case-insensitive search failed")
        g.record("shares.files.search")
        stats = g.read("shares.files.properties.get", target=share, paths=["source.bin", "empty-dir"])
        require(stats["files"] == 1 and stats["directories"] == 1 and stats["bytes"] == len(payload)
                and stats["locations"], "selection count, size or disk locations differ")
        g.record("shares.files.properties.get")
        if with_newperms:
            values = g.write("storage.newperms.apply", target=share, confirm=True)["values"]
            require(values["state"] == "verified" and values["uid"] == "99" and values["gid"] == "100"
                    and values["files"] == "1" and values["directories"] == "2", "new permissions mismatch")
            g.record("storage.newperms.apply")
        ev = g.write("shares.file.copy", target=share, path="source.bin",
                     destination_share=second, destination="copy.bin")
        require(ev["values"]["sha256"] == digest, "copy digest mismatch")
        g.record("shares.file.copy")
        g.write("shares.file.rename", target=second, path="copy.bin", destination="renamed.bin")
        require(g.read("shares.files.list", target=second)["items"] == ["renamed.bin"], "rename mismatch")
        g.record("shares.file.rename")
        artifact = g.read("shares.file.read", target=second, path="renamed.bin")
        require(artifact["sha256"] == digest and artifact["size"] == len(payload), "download metadata mismatch")
        out = tmp / "download.bin"
        g.cli("artifact", "get", artifact["id"], "--out", str(out), raw=True)
        require(out.read_bytes() == payload, "download bytes differ")
        g.record("shares.file.read")
        ev = g.write("shares.usage.compute", target=share)
        require(int(ev["values"]["disk.total"]) >= len(payload), "usage below uploaded bytes")
        g.record("shares.usage.compute")

        for proto in ("smb", "nfs"):
            action = "shares." + proto + ".export.update"
            # Only change the newly created share. Exercise an actual export while
            # restricting NFS to the guest's own loopback client.
            settings = {"export": "yes", "security": "private"}
            if proto == "nfs":
                settings["host_rules"] = "127.0.0.1(ro,sync)"
            g.write(action, target=share, **settings)
            fields = g.read("shares.config.get", target=share)["values"]
            prefix = "nfs_" if proto == "nfs" else ""
            require(fields[prefix + "export"] == "yes" and fields[prefix + "security"] == "private",
                    "export settings differ")
            g.write(action, target=share, export="no")
            g.record(action)
    finally:
        # Only clean names created by this invocation, and only after checking
        # its unique marker. Leave unexpected entries available for diagnosis.
        for name in reversed(owned):
            config = g.read("shares.config.get", target=name)["values"]
            require(config["comment"] in (marker, marker + "-edited"), f"ownership marker changed for {name}")
            entries = g.read("shares.files.list", target=name)["items"]
            require(set(entries) <= names | {"empty-dir"}, f"unexpected data in {name}, cleanup stopped")
            for entry in entries:
                if entry == "empty-dir":
                    require(not g.read("shares.files.list", target=name, path=entry)["items"],
                            "unexpected data in disposable directory")
                g.write("shares.file.delete", target=name, path=entry, confirm=True)
                require(entry not in g.read("shares.files.list", target=name)["items"], "file deletion mismatch")
                g.record("shares.file.delete")
            require(not g.read("shares.files.list", target=name)["items"], "share still contains data")
            g.write("shares.delete", target=name, confirm=True)
            g.record("shares.delete")


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--phase", choices=("active", "global", "cleanup", "mover", "mover-settings", "jobs", "undo"), required=True)
    parser.add_argument("--server", required=True)
    parser.add_argument("--boot-id", type=uuid.UUID, required=True)
    parser.add_argument("--token-file", type=Path, required=True)
    parser.add_argument("--cli", default="unraid-cli")
    parser.add_argument("--share", help="fresh cli-e2e-* basename for active, or marked orphan for cleanup")
    parser.add_argument("--original-exclusive", choices=("yes", "no"), help="observed shareUserExclusive for global")
    parser.add_argument("--original-mover-logging", choices=("yes", "no"),
                        help="observed shareMoverLogging for mover-settings")
    parser.add_argument("--exclusive-pool", help="existing mounted pool for exclusive-share active phase")
    parser.add_argument("--with-newperms", action="store_true", help="reset permissions of the fresh active fixture")
    parser.add_argument("--expected-job", help="digest of the active or tail fixture seeded on the isolated guest")
    args = parser.parse_args()
    share = args.share or "cli-e2e-" + uuid.uuid4().hex[:12]
    require(re.fullmatch(r"cli-e2e-[a-z0-9][a-z0-9-]{0,27}", share), "invalid disposable share name")
    if args.exclusive_pool:
        require(args.phase == "active" and re.fullmatch(r"[a-z][a-z0-9_-]{0,63}", args.exclusive_pool),
                "--exclusive-pool needs the active phase and a valid pool name")
    guest = Guest(args)
    guest.verify_guest()
    if args.phase == "active":
        with tempfile.TemporaryDirectory() as tmp:
            active(guest, share, Path(tmp), args.with_newperms, args.exclusive_pool)
    elif args.phase in ("jobs", "undo"):
        require(args.expected_job and re.fullmatch(r"[0-9a-f]{64}", args.expected_job),
                "supply the exact job digest obtained for the native fixture")
        if args.phase == "jobs":
            active_job = guest.read("shares.jobs.active.get")["values"]
            require(active_job.get("job") == args.expected_job and active_job.get("cancellable") == "true",
                    "active worker differs from intended native fixture")
            guest.record("shares.jobs.active.get")
            ref = guest.write("shares.jobs.cancel", job=args.expected_job)
            require(ref["ref"] == args.expected_job and ref["values"]["state"] == "stopped",
                    "worker termination unconfirmed")
            guest.record("shares.jobs.cancel")
        else:
            queue = guest.read("shares.jobs.queue.get")
            require(queue["items"] and queue["items"][-1]["id"] == args.expected_job,
                    "tail job differs from intended native fixture")
            guest.record("shares.jobs.queue.get")
            guest.write("shares.jobs.undo", generation=queue["generation"], job=args.expected_job, confirm=True)
            require(guest.read("shares.jobs.queue.get")["items"] == queue["items"][:-1],
                    "remaining queue changed")
            guest.record("shares.jobs.undo")
    elif args.phase == "mover":
        ev = guest.write("storage.mover.run", wait_seconds=600)
        require(ev["values"]["state"] == "finished" and ev["values"]["exit_code"] == "0"
                and int(ev["values"]["pid"]) > 0, "native mover pass has no completion evidence")
        guest.record("storage.mover.run")
    elif args.phase == "mover-settings":
        require(args.original_mover_logging, "--original-mover-logging must be observed in the guest")
        new = {"yes": "no", "no": "yes"}[args.original_mover_logging]
        try:
            ev = guest.write("storage.mover.settings.update", logging=new)
            require(ev["values"]["shareMoverLogging"] == new, "native mover logging setting mismatch")
        finally:
            ev = guest.write("storage.mover.settings.update", logging=args.original_mover_logging)
            require(ev["values"]["shareMoverLogging"] == args.original_mover_logging, "restore mismatch")
        guest.record("storage.mover.settings.update")
    elif args.phase == "cleanup":
        require(args.share and guest.read("shares.config.get", target=share)["values"]["comment"] ==
                "cli-e2e-orphan", "provide an explicitly marked orphan fixture")
        guest.write("shares.cleanup", target=share, confirm=True)
        require(share not in guest.read("shares.list.get")["items"], "orphan configuration persisted")
        guest.record("shares.cleanup")
    else:
        require(args.original_exclusive, "--original-exclusive must be observed in the stopped guest")
        new = {"yes": "no", "no": "yes"}[args.original_exclusive]
        try:
            guest.write("shares.global.settings.update", exclusive=new)
        finally:
            guest.write("shares.global.settings.update", exclusive=args.original_exclusive)
        guest.record("shares.global.settings.update")
    print(json.dumps({"phase": args.phase, "verified": sorted(guest.passed)}))


if __name__ == "__main__":
    try:
        main()
    except (OSError, RuntimeError, ValueError, KeyError, subprocess.TimeoutExpired) as error:
        print(str(error), file=sys.stderr)
        sys.exit(1)
