#!/usr/bin/env python3
"""Stage and observe power acceptance on the dedicated Mac-hosted Unraid guest."""
import argparse
import fcntl
import hashlib
import json
import os
from pathlib import Path
import re
import shlex
import shutil
import socket
import subprocess
import struct
import sys
import tarfile
import tempfile
import time
import uuid

HERE = Path(__file__).resolve().parent
REPO = HERE.parents[2]
GUEST = (HERE / "system-power-guest.sh").read_text()
CLOCK = HERE / "system-clock-guest.sh"
PHASES = ("prepare", "clock", "clock-restore", "reboot", "after-reboot", "shutdown", "after-coldboot", "cleanup", "status")


def require(condition, message):
    if not condition:
        raise RuntimeError(message)


def save(path, state):
    with tempfile.NamedTemporaryFile(dir=path.parent, mode="w", delete=False) as f:
        json.dump(state, f, indent=2)
        f.write("\n")
        f.flush()
        os.fsync(f.fileno())
    os.replace(f.name, path)
    fd = os.open(path.parent, os.O_RDONLY)
    try:
        os.fsync(fd)
    finally:
        os.close(fd)


def package_hashes(directory):
    names = {"unraid-agent", "unraid-cli"}
    result = {}
    for line in (directory / "SHA256SUMS").read_text().splitlines():
        match = re.fullmatch(r"([0-9a-f]{64}) [ *](.+)", line)
        require(match, "invalid release checksum entry")
        digest, name = match.groups()
        if name in names:
            require(name not in result, "duplicate release binary checksum")
            result[name] = digest
    require(set(result) == names, "expected both release binary checksums")
    return {name.removeprefix("unraid-"): digest for name, digest in result.items()}


def boot_id(raw):
    boot = str(uuid.UUID(raw.decode().strip()))
    require(uuid.UUID(boot).version == 4, "guest did not return a Linux boot UUID")
    return boot


def boot_ref(boot):
    return "boot:" + hashlib.sha256(boot.encode()).hexdigest()


class GuestUnavailable(RuntimeError):
    pass


class QMP:
    """Use only discovery commands. Power events originate from the guest."""
    def __init__(self, lab):
        self.lab = lab
        self.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.buffer = b""
        self.serial = 0

    def __enter__(self):
        try:
            self.sock.settimeout(5)
            self.sock.connect(str(self.lab / "dev-monitor.sock"))
            require("QMP" in self.read(5), "unexpected QMP greeting")
            self.query("qmp_capabilities")
            return self
        except BaseException:
            self.sock.close()
            raise

    def __exit__(self, *_):
        self.sock.close()

    def read(self, timeout):
        deadline = time.monotonic() + timeout
        while b"\n" not in self.buffer:
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                raise TimeoutError("QMP reply timed out")
            self.sock.settimeout(remaining)
            data = self.sock.recv(65536)
            if not data:
                raise EOFError("QMP disconnected")
            self.buffer += data
            require(len(self.buffer) < 8 << 20, "unexpectedly large QMP reply")
        line, self.buffer = self.buffer.split(b"\n", 1)
        return json.loads(line)

    def query(self, command):
        self.serial += 1
        self.sock.sendall(json.dumps({"execute": command, "id": self.serial}).encode() + b"\n")
        deadline = time.monotonic() + 5
        while True:
            reply = self.read(deadline - time.monotonic())
            if reply.get("id") == self.serial:
                require("return" in reply, f"QMP discovery failed for {command}")
                return reply["return"]

    def peer_pid(self):
        if sys.platform == "darwin":
            # <sys/un.h> on the Mac host declares SOL_LOCAL and LOCAL_PEERPID.
            return struct.unpack("i", self.sock.getsockopt(0, 2, 4))[0]
        raw = self.sock.getsockopt(socket.SOL_SOCKET, socket.SO_PEERCRED, struct.calcsize("3i"))
        return struct.unpack("3i", raw)[0]

    def working_directory(self):
        pid = self.peer_pid()
        require(pid > 1, "QMP peer PID unavailable")
        if sys.platform == "darwin":
            out = subprocess.check_output(["/usr/sbin/lsof", "-a", "-p", str(pid), "-d", "cwd", "-Fn"], timeout=5)
            names = [Path(line[1:]) for line in out.decode().splitlines() if line.startswith("n")]
            require(len(names) == 1, "cannot identify the QMP peer working directory")
            return names[0].resolve(strict=True)
        return Path(f"/proc/{pid}/cwd").resolve(strict=True)

    def identity(self):
        if self.query("query-status").get("running") is not True:
            raise GuestUnavailable("the dedicated QEMU is not running")
        cwd = self.working_directory()
        blocks = {b.get("device"): b.get("inserted", {}) for b in self.query("query-block")}
        identity = {}
        for device, name in (("osdisk", "dev-internal-boot.qcow2"), ("data", "dev-storage.qcow2")):
            block = blocks.get(device, {})
            filename = block.get("image", {}).get("filename", block.get("file"))
            require(filename and block.get("active") and block.get("ro") is False and block.get("drv") == "qcow2",
                    f"QMP lacks the active writable qcow2 for {device}")
            path = (self.lab / name).resolve(strict=True)
            require((cwd / filename).resolve(strict=True) == path, f"unexpected active QMP image for {device}")
            stat = path.stat()
            identity[name] = [stat.st_dev, stat.st_ino]
        return identity


def matching_event(action, msg, since):
    event = msg.get("event")
    data = msg.get("data", {})
    ts = msg.get("timestamp", {})
    if not isinstance(ts.get("seconds"), int) or not isinstance(ts.get("microseconds"), int):
        return False
    # QMP's clock is the host wall clock, independent of the guest clock.
    if ts["seconds"] + ts["microseconds"] / 1_000_000 < since:
        return False
    if data.get("guest") is not True:
        return False
    if action == "shutdown":
        return event == "SHUTDOWN" and data.get("reason") == "guest-shutdown"
    return action == "reboot" and event in ("RESET", "SHUTDOWN") and data.get("reason") == "guest-reset"


def check_receipt(run, op, action):
    rid = hashlib.sha256(json.dumps([op["owner"], op["request"]], separators=(",", ":")).encode()).hexdigest()
    require(isinstance(run, dict) and run.get("id") == rid and run.get("request_id") == op["request"]
            and run.get("owner") == op["owner"] and run.get("action") == "system." + action
            and run.get("input_hash") == op["input_hash"] and run.get("targets") == ["host"],
            "run identity, operator, input or target differs from the original request")
    rows = run.get("results", [])
    require(isinstance(rows, list) and len(rows) == 1 and isinstance(rows[0], dict)
            and rows[0].get("target") == "host" and rows[0].get("status") == run.get("status"),
            "missing authoritative host outcome")
    evidence = rows[0].get("evidence")
    return evidence.get("ref", "") if isinstance(evidence, dict) else ""


class Driver:
    def __init__(self, args, directory):
        self.args = args
        self.dir = directory
        self.path = directory / "run.json"
        self.state = json.loads(self.path.read_text()) if self.path.exists() else {}
        self.ssh = args.lab / "guest-access/local-ssh"

    def argv(self, verb, *args):
        command = shlex.join(["/bin/bash", "-c", GUEST, "system-power", verb, self.state["nonce"], *args])
        return [str(self.ssh), command]

    def guest(self, verb, *args, stdin=None, timeout=40):
        result = subprocess.run(self.argv(verb, *args), stdin=stdin or subprocess.DEVNULL, capture_output=True, timeout=timeout)
        # Keep all SSH output private. The caller publishes only checked fields.
        if result.returncode in (75, 255):
            raise GuestUnavailable(f"guest {verb} unavailable (exit {result.returncode})")
        require(result.returncode == 0, f"guest {verb} failed (exit {result.returncode})")
        return result.stdout

    def persist(self):
        save(self.path, self.state)

    def identity(self, qmp):
        identity = qmp.identity()
        if self.state.get("images"):
            require(self.state["images"] == identity, "QEMU's boot or data image changed")
        return identity

    def prepare(self):
        require(self.state.get("phase") in (None, "preparing", "prepared"), "prepare is valid only before dispatch")
        with QMP(self.args.lab) as qmp:
            images = self.identity(qmp)
        if not self.state:
            self.state = {"nonce": uuid.uuid4().hex, "phase": "preparing", "images": images, "operations": {}}
            self.persist()
        boot = boot_id(self.guest("init"))
        if "initial_boot" in self.state:
            require(self.state["initial_boot"] == boot, "guest boot changed during preparation")
        self.state["initial_boot"] = boot
        self.persist()
        archive = self.dir / "binaries.tar.gz"
        package = getattr(self.args, "package_dir", None)
        expected = package_hashes(package) if package else None
        if expected and "sha256" in self.state:
            require(expected == self.state["sha256"], "different package selected for an existing power run")
        if "sha256" not in self.state:
            env = dict(os.environ, GOOS="linux", GOARCH="amd64", CGO_ENABLED="0")
            hashes = {}
            with tarfile.open(archive, "w:gz") as tar:
                for binary in ("agent", "cli"):
                    out = self.dir / binary
                    if package:
                        shutil.copyfile(package / ("unraid-" + binary), out)
                        out.chmod(0o700)
                    else:
                        subprocess.run(["go", "build", "-trimpath", "-o", str(out), "./cmd/unraid-" + binary],
                                       cwd=REPO, env=env, check=True)
                    hashes[binary] = hashlib.sha256(out.read_bytes()).hexdigest()
                    if expected:
                        require(hashes[binary] == expected[binary], "copied executable differs from release checksum")
                    tar.add(out, arcname=binary)
            self.state["sha256"] = hashes
            self.persist()
        hashes = self.state["sha256"]
        with archive.open("rb") as f:
            self.guest("install", hashes["agent"], hashes["cli"], stdin=f, timeout=120)
        self.state["phase"] = "prepared"
        self.persist()
        print("Prepared independent guest Agent and persistent state. No power request was sent.")

    def clock(self, phase):
        require(self.state.get("phase") == "prepared", "run the clock procedure before any power dispatch")
        with QMP(self.args.lab) as qmp:
            self.identity(qmp)
        before = boot_id(self.guest("boot"))
        require(before == self.state["initial_boot"], "guest changed before the clock window")
        if phase == "clock":
            require(self.state.get("clock_status") is None, "clock test was already attempted")
        else:
            require(self.state.get("clock_status") in ("active", "restored"), "no clock procedure to restore")
        self.state["clock_status"] = "active"
        self.persist()
        with CLOCK.open("rb") as script:
            report = json.loads(self.guest(phase, before, stdin=script, timeout=240))
        require(report.get("boot") == before and report.get("restored") is True, "clock restoration unverified")
        self.state["clock"] = report
        self.state["clock_status"] = "restored"
        self.persist()
        if phase == "clock":
            require(report.get("verified") is True, "clock restored but the controlled test did not pass")
        print("Verified guest wall clock and original NTP configuration after restoration.")

    def confirm_poweroff(self):
        op = self.state["operations"]["shutdown"]
        require(self.state["phase"] == "shutdown_observed" and op["qmp"]["event"] == "SHUTDOWN",
                "missing guest-initiated poweroff event")
        deadline = time.monotonic() + self.args.timeout
        while time.monotonic() < deadline:
            try:
                os.kill(op["qemu_pid"], 0)
            except ProcessLookupError:
                terminal = "QEMU process exited"
                break
            try:
                with QMP(self.args.lab) as qmp:
                    require(qmp.peer_pid() == op["qemu_pid"], "QEMU changed before the poweroff observation")
                    if qmp.query("query-status").get("status") == "shutdown":
                        terminal = "QEMU reported shutdown"
                        break
            except (OSError, EOFError):
                pass
            time.sleep(1)
        else:
            raise RuntimeError("poweroff event received but terminal QEMU state is still unverified")
        op["terminal_poweroff"] = terminal
        self.state["phase"] = "shutdown_offline"
        self.persist()
        print(f"Observed complete poweroff. {terminal}.")

    def dispatch(self, action):
        if action == "shutdown" and self.state.get("phase") == "shutdown_observed":
            self.confirm_poweroff()
            return
        require(self.state.get("clock_status") != "active", "complete clock restoration before power dispatch")
        expected = "prepared" if action == "reboot" else "reboot_verified"
        require(self.state.get("phase") == expected, "power request not eligible, or already dispatched")
        with QMP(self.args.lab) as qmp:
            self.identity(qmp)
            before = boot_id(self.guest("boot"))
            expected_boot = self.state["initial_boot"] if action == "reboot" else self.state["operations"]["reboot"]["after_boot"]
            require(before == expected_boot, "unexpected guest boot before dispatch")
            plan = json.loads(self.guest("plan", action, before))
            require(plan.get("targets") == ["host"] and plan.get("backend") == "local"
                    and plan.get("action") == "system." + action and plan.get("owner") and plan.get("native_version")
                    and plan.get("versions", {}).get("host")
                    and re.fullmatch(r"[a-f0-9]{64}", plan.get("input_hash", "")) is not None,
                    "plan did not bind the host, operator and local power action")
            plan_id = str(uuid.UUID(plan["id"]))
            op = {"before_boot": before, "plan": plan_id, "request": str(uuid.uuid4()),
                  "owner": plan["owner"], "input_hash": plan["input_hash"], "qemu_pid": qmp.peer_pid()}
            require(op["qemu_pid"] > 1, "QMP peer PID unavailable")
            self.state["operations"][action] = op
            self.state["phase"] = action + "_dispatched"
            # A crash from here onward requires observation. Never redispatch.
            self.persist()
            since = time.time()
            with subprocess.Popen(self.argv("apply", action, before, plan_id, op["request"]),
                                  stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL) as cli:
                try:
                    deadline = time.monotonic() + self.args.timeout
                    while True:
                        remaining = deadline - time.monotonic()
                        require(remaining > 0, "guest power event timed out")
                        try:
                            msg = qmp.read(min(1, remaining))
                        except TimeoutError:
                            if cli.poll() == 2:
                                raise RuntimeError(f"power CLI exited {cli.returncode} before an observable guest event")
                            continue
                        if matching_event(action, msg, since):
                            op["qmp"] = {k: msg[k] for k in ("event", "data", "timestamp")}
                            self.state["phase"] = action + "_observed"
                            self.persist()
                            break
                finally:
                    # The guest may tear down SSH before the HTTP reply reaches us.
                    try:
                        output, _ = cli.communicate(timeout=3)
                    except subprocess.TimeoutExpired:
                        cli.terminate()
                        try:
                            output, _ = cli.communicate(timeout=2)
                        except subprocess.TimeoutExpired:
                            cli.kill()
                            output, _ = cli.communicate()
                    if output.strip() and cli.returncode == 0:
                        response = json.loads(output)
                        check_receipt(response, op, action)
                        op["initial_receipt"] = response
                        self.persist()
        print(f"Observed guest-initiated QMP {op['qmp']['event']} for {action}.")
        if action == "shutdown":
            self.confirm_poweroff()

    def recover(self, action):
        expected = "reboot_observed" if action == "reboot" else "shutdown_offline"
        require(self.state.get("phase") == expected, "missing correlated QMP power transition")
        op = self.state["operations"][action]
        deadline = time.monotonic() + self.args.timeout
        while time.monotonic() < deadline:
            try:
                with QMP(self.args.lab) as qmp:
                    self.identity(qmp)
                new_boot = boot_id(self.guest("boot-ready", timeout=10))
                if new_boot != op["before_boot"]:
                    break
            except (OSError, EOFError, GuestUnavailable, subprocess.TimeoutExpired):
                pass
            time.sleep(2)
        else:
            raise RuntimeError("waiting for the same VM to return on a new boot")
        require(action == "reboot" or new_boot != self.state["initial_boot"], "initial boot UUID recurred")
        require(boot_id(self.guest("resume")) == new_boot, "guest changed during Agent recovery")
        run = json.loads(self.guest("lookup", op["request"]))
        ref = check_receipt(run, op, action)
        require(json.loads(self.guest("lookup", run["id"])) == run, "run-ID and request-ID lookup disagree")
        op["after_boot"] = new_boot
        op["recovered_receipt"] = run
        self.persist()
        old_ref = boot_ref(op["before_boot"])
        if action == "reboot":
            require(run["status"] == "succeeded" and ref == old_ref + "->" + boot_ref(new_boot),
                    "boot changed, but the original reboot receipt lacks accepted and reconciled boot evidence")
        else:
            require(run["status"] == "unknown" and ref in (old_ref, "intent:" + old_ref),
                    "shutdown receipt lacks the pre-shutdown boot or claimed an unwitnessed result")
            op["external_poweroff_observation"] = "guest-initiated shutdown, observed terminal poweroff, same persistent images cold booted"
        self.state["phase"] = action + "_verified"
        self.persist()
        print(f"Recovered the original {action} request on a new guest boot. Agent status {run['status']}.")

    def run(self, phase):
        if phase == "status":
            print(json.dumps(self.state, indent=2))
        elif phase == "prepare":
            self.prepare()
        elif phase in ("clock", "clock-restore"):
            self.clock(phase)
        elif phase in ("reboot", "shutdown"):
            self.dispatch(phase)
        elif phase in ("after-reboot", "after-coldboot"):
            self.recover("reboot" if phase == "after-reboot" else "shutdown")
        elif phase == "cleanup":
            require(self.state.get("clock_status") != "active", "preserve the clock baseline for recovery")
            require(self.state.get("phase") in ("preparing", "prepared", "reboot_verified", "shutdown_verified"),
                    "keep incomplete dispatched run evidence for recovery")
            with QMP(self.args.lab) as qmp:
                self.identity(qmp)
            self.guest("cleanup")
            self.state["phase"] = "cleaned"
            self.persist()
            print("Removed the test Agent and guest state. Host receipts remain in the run directory.")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("phase", choices=PHASES)
    parser.add_argument("--lab", type=Path, required=True, help="directory with the guest SSH helper, disk images and QMP monitor")
    parser.add_argument("--run-dir", type=Path, help="private evidence directory under the development lab")
    parser.add_argument("--package-dir", type=Path, help="prepare using the exact two executables and SHA256SUMS from make package")
    parser.add_argument("--timeout", type=int, default=420, help="seconds to wait for a power event or recovered guest")
    args = parser.parse_args()
    if args.package_dir and args.phase != "prepare":
        parser.error("--package-dir applies only to prepare")
    if args.timeout <= 0:
        parser.error("--timeout must be positive")
    os.umask(0o077)
    args.lab = args.lab.resolve(strict=True)
    directory = (args.run_dir or args.lab / "system-power-acceptance").resolve()
    require(directory.is_relative_to(args.lab) and directory != args.lab, "select a dedicated run directory under the lab")
    if args.phase == "prepare":
        directory.mkdir(mode=0o700, parents=False, exist_ok=True)
    require(directory.is_dir() and directory.stat().st_mode & 0o077 == 0, "missing or non-private run directory")
    with (directory / "lock").open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        Driver(args, directory).run(args.phase)


if __name__ == "__main__":
    try:
        main()
    except (OSError, EOFError, ValueError, KeyError, RuntimeError, subprocess.SubprocessError) as error:
        print(f"Power acceptance incomplete: {error}", file=sys.stderr)
        sys.exit(1)
