#!/usr/bin/env python3
"""Open four stock SPICE browser sessions against a diskless QEMU reference display."""
import argparse
import base64
import hashlib
import json
import os
from pathlib import Path
import select
import shutil
import socket
import subprocess
import sys
import tempfile
import time

sys.dont_write_bytecode = True
from cli_fixture import build_cli

SUITE = Path(__file__).resolve().parent
REPO = SUITE.parents[2]
STOCK_SHA = "0825f54d5194d44ac4f1a215adfd9fd586f735d3f8235123dc160a13d10d9bed"


def require(check, detail):
    if not check:
        raise ValueError(detail)


def verify_stock(root):
    # Include the entry, CSS, all release source modules and the top-level
    # third-party JS modules. This covers all 28 transitive ES module imports.
    files = [root / "spice.html", root / "spice/spice.css"]
    for directory in ("spice/src", "spice/src/thirdparty"):
        files.extend((root / directory).glob("*.js"))
    digest = hashlib.sha256()
    for p in sorted(files):
        require(p.resolve() == p and p.is_file(), f"expected regular release file: {p}")
        digest.update(p.relative_to(root).as_posix().encode() + b"\0")
        digest.update(hashlib.sha256(p.read_bytes()).digest())
    require(digest.hexdigest() == STOCK_SHA, "stock SPICE frontend differs from Unraid 7.4.1")


def certificate(work):
    key, cert = work / "web.key", work / "web.pem"
    subprocess.run(["openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1",
                    "-keyout", key, "-out", cert, "-subj", "/CN=local-spice-test",
                    "-addext", "subjectAltName=IP:127.0.0.1,IP:::1"], check=True, stderr=subprocess.DEVNULL)
    pub = subprocess.check_output(["openssl", "x509", "-in", cert, "-noout", "-pubkey"])
    der = subprocess.check_output(["openssl", "pkey", "-pubin", "-outform", "DER"], input=pub)
    return key, cert, base64.b64encode(hashlib.sha256(der).digest()).decode()


def qmp_read(proc):
    if not select.select([proc.stdout], [], [], 12)[0]:
        raise TimeoutError("QEMU management reply timed out")
    return json.loads(proc.stdout.readline())


def qmp(proc, command, **args):
    wire = json.dumps({"execute": command, "arguments": args, "id": command})
    proc.stdin.write((wire + "\n").encode())
    while True:
        result = qmp_read(proc)
        if result.get("id") == command:
            require("return" in result, f"QEMU {command}: {result.get('error')}")
            return result["return"]


def stop(proc):
    if proc.poll() is None:
        proc.terminate()
        try:
            proc.wait(timeout=5)
        except subprocess.TimeoutExpired:
            proc.kill()
            proc.wait(timeout=5)


def ready_origins(relay, state):
    for _ in range(150):
        require(relay.poll() is None, "relay exited before creating origins.json")
        if (state / "origins.json").exists():
            return json.loads((state / "origins.json").read_text())
        time.sleep(.1)
    raise TimeoutError("relay readiness timed out")


def run_browser(args, work, generator, port, key, cert, pin):
    state = work / "relay"
    command = ["node", SUITE / "relay.cjs", "--stock", args.stock, "--spice-port", str(port),
               "--cert", cert, "--key", key, "--state", state, "--ws-module", args.ws_module]
    with (args.output / "relay.log").open("x") as log, subprocess.Popen(command, stdout=log, stderr=log) as relay:
        try:
            origins = ready_origins(relay, state)
            live = [origins[k] for k in ("http4", "https4", "http6", "https6")]
            defaults = ["http://127.0.0.1", "https://127.0.0.1", "http://[::1]", "https://[::1]"]
            raw = subprocess.check_output([generator, "-spice-port", str(port), *live, *defaults], timeout=60)
            rows = json.loads(raw)
            require([r["origin"] for r in rows] == live + defaults and len({r["run_id"] for r in rows}) == 8,
                    "CLI matrix did not return eight distinct receipts")
            (args.output / "cli-results.json").write_bytes(raw)
            (work / "paths.json").write_text(json.dumps(rows[:4]))
            subprocess.run(["node", SUITE / "browser.cjs", args.browser, work, pin], check=True, timeout=155)
            # The relay saves its metrics at 150 ms intervals and again at shutdown.
        finally:
            stop(relay)
    metrics = json.loads((state / "metrics.json").read_text())
    for origin in live:
        connections = [c for c in metrics["connections"] if c["origin"] == origin and c["allowed"]]
        require(len(connections) >= 2 and all(c["clientREDQ"] and c["backendREDQ"] and
                c["path"] == f"/wsproxy/{port}/" and c["subprotocol"] == "binary" for c in connections),
                "missing same-origin SPICE link for " + origin)
        print(f"SPICE_LINK origin={origin} bidirectional_REDQ={len(connections)}", flush=True)
    require(not metrics["rejected"], "unexpected rejected WebSocket connection")
    shutil.copyfile(state / "metrics.json", args.output / "relay-metrics.json")
    for name in ("browser-results.json", "spice-frame.png", "reference.ppm"):
        shutil.copyfile(work / name, args.output / name)


def run(args, work):
    verify_stock(args.stock)
    generator = build_cli(REPO, work)
    for binary in (generator, generator.with_name("fixture-unraid-cli")):
        with binary.open("rb") as stream:
            print(f"{binary.name}_sha256={hashlib.file_digest(stream, 'sha256').hexdigest()}", flush=True)
    key, cert, pin = certificate(work)
    with socket.socket() as probe:
        probe.bind(("127.0.0.1", 0))
        port = probe.getsockname()[1]
    cmd = [args.qemu, "-name", "spice-console-acceptance", "-machine", f"pc,usb=off,accel={args.accel}",
           "-cpu", "max" if args.accel == "tcg" else "host", "-m", "80", "-smp", "1",
           "-nic", "none", "-no-user-config", "-nodefaults", "-display", "none", "-serial", "none",
           "-qmp", "stdio", "-no-reboot", "-device", "qxl-vga", "-boot", "strict=on",
           "-spice", f"addr=127.0.0.1,port={port},ipv4=on,disable-ticketing=on,disable-copy-paste=on,"
                     "disable-agent-file-xfer=on,image-compression=off,streaming-video=off"]
    if args.qemu_data:
        cmd += ["-L", args.qemu_data]
    with (args.output / "qemu.log").open("x") as log, subprocess.Popen(
            cmd, cwd=work, stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=log, bufsize=0) as backend:
        try:
            require("QMP" in qmp_read(backend), "expected QEMU management greeting")
            qmp(backend, "qmp_capabilities")
            info = qmp(backend, "query-spice")
            require(info.get("enabled") and info.get("host") == "127.0.0.1" and info.get("port") == port,
                    "expected the fixture's loopback SPICE listener")
            require(not any(d.get("inserted") for d in qmp(backend, "query-block")), "unexpected boot media")
            version = qmp(backend, "query-version")["qemu"]
            print(f"qemu={version['major']}.{version['minor']}.{version['micro']} "
                  f"spice={info.get('compiled-version')} stock_sha256={STOCK_SHA}", flush=True)
            time.sleep(3)  # Allow SeaBIOS to draw its no-boot-media text.
            qmp(backend, "screendump", filename=str(work / "reference.ppm"))
            run_browser(args, work, generator, port, key, cert, pin)
        finally:
            stop(backend)
    print("SPICE_BROWSER_ACCEPTANCE_PASS", flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--stock", type=Path, required=True, help="extracted dynamix.vm.manager directory")
    parser.add_argument("--ws-module", type=Path, required=True, help="local ws package directory")
    parser.add_argument("--browser", type=Path, required=True, help="Chromium or Chrome executable")
    parser.add_argument("--qemu", default="qemu-system-x86_64")
    parser.add_argument("--qemu-data", type=Path, help="QEMU BIOS/firmware directory for -L")
    parser.add_argument("--accel", choices=("hvf", "kvm", "tcg"), default="tcg")
    parser.add_argument("--output", type=Path, required=True, help="new directory for results")
    args = parser.parse_args()
    for name in ("stock", "ws_module", "browser"):
        setattr(args, name, getattr(args, name).resolve(strict=True))
    if args.qemu_data:
        args.qemu_data = args.qemu_data.resolve(strict=True)
    executable = shutil.which(args.qemu)
    require(executable, "QEMU executable not found")
    args.qemu = Path(executable).resolve(strict=True)
    args.output = args.output.resolve()
    os.umask(0o077)
    args.output.mkdir(mode=0o700)
    with tempfile.TemporaryDirectory(prefix="spice-", dir=args.output) as directory:
        run(args, Path(directory))


if __name__ == "__main__":
    main()
