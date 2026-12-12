#!/usr/bin/env python3
"""Build the private queued-mkdir guest runner from this checkout.

Run from the repository root and transfer the output files to a root-owned,
mode-0700 directory below /tmp on the Unraid 7.4.1 development guest.

On that guest run bash ./guest-private-queue.sh --mkdir-only for stock case 0,
or bash ./guest-private-queue.sh --managed-mkdir for managed enqueue, start,
withdrawal and abandonment. Both use the original WebGUI worker in private
kernel namespaces. To check the managed HTTP contract before packaging, also
pass --managed-mkdir to this builder.
"""

import argparse
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile


def check_contract(repo, managed):
    # An absent test is a successful Go package run. Require its own PASS
    # event so an older checkout cannot accidentally produce a fixture bundle.
    names = {"TestShareQueueMkdirStart"}
    if managed:
        names.update(("TestManagedMkdirEnqueueAndStart", "TestManagedMkdirTypedUndo"))
    pattern = "^(" + "|".join(sorted(names)) + ")$"
    result = subprocess.run(
        ["go", "test", "-json", "-run", pattern, "-count=1", "./internal/server"],
        cwd=repo, stdout=subprocess.PIPE, text=True,
    )
    events = [json.loads(line) for line in result.stdout.splitlines()]
    passed = {e.get("Test") for e in events if e.get("Action") == "pass"}
    if result.returncode or not names.issubset(passed):
        for event in events:
            if "Output" in event:
                print(event["Output"], end="")
        missing = ", ".join(sorted(names - passed))
        raise SystemExit(f"queued-mkdir HTTP contract checks failed or missing: {missing or 'see Go test output'}")


def compile_guest(repo, sources, scratch, stage):
    native = repo / "internal/adapters/native_share_exclusive.go"
    original = native.read_text()
    seam = "exclusiveShareChecks{location: readShareLocation, mounted: requirePoolMount}"
    if original.count(seam) != 1:
        raise SystemExit("the exclusive share location check has changed; review the guest overlay")
    replacement = scratch / native.name
    replacement.write_text(original.replace(seam, seam.replace("readShareLocation", "guestQueuedMkdirLocation")))
    fixture = sources / "testdata/queued_mkdir_location_linux.go.in"
    overlay = scratch / "overlay.json"
    overlay.write_text(json.dumps({"Replace": {
        str(native): str(replacement),
        str(native.parent / "fixture_queued_mkdir_linux.go"): str(fixture),
    }}))
    env = {**os.environ, "CGO_ENABLED": "0", "GOOS": "linux", "GOARCH": "amd64"}
    subprocess.run(
        ["go", "build", "-trimpath", "-overlay", overlay, "-o",
         stage / "unraid-agent-queued-mkdir", "./cmd/unraid-agent"],
        cwd=repo, env=env, check=True,
    )
    subprocess.run(
        ["go", "build", "-trimpath", "-o", stage / "unraid-cli", "./cmd/unraid-cli"],
        cwd=repo, env=env, check=True,
    )


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--managed-mkdir", action="store_true", help="also verify the managed enqueue/start and undo HTTP contracts")
    parser.add_argument("directory", type=Path, help="local output directory")
    args = parser.parse_args()
    sources = Path(__file__).resolve().parent
    repo = Path(subprocess.check_output(["go", "env", "GOMOD"], text=True).strip()).parent
    if not (repo / "cmd/unraid-agent/main.go").is_file():
        parser.error("run this builder from the unraid-cli checkout")
    check_contract(repo, args.managed_mkdir)
    output = args.directory.resolve()
    output.mkdir(mode=0o700, parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(dir=output, prefix=".queued-mkdir-") as tmp:
        scratch = Path(tmp)
        stage = scratch / "bundle"
        stage.mkdir(mode=0o700)
        compile_guest(repo, sources, scratch, stage)
        for name in ("guest-private-queue.sh", "guest-queued-mkdir.sh", "guest-managed-mkdir.sh"):
            shutil.copy2(sources / name, stage)
        for artifact in sorted(stage.iterdir()):
            artifact.replace(output / artifact.name)
    print(output)


if __name__ == "__main__":
    main()
