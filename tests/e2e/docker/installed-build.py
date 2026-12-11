#!/usr/bin/env python3
"""Prepare a transfer bundle for installed-private.sh in a new directory."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import tarfile

from run import REPO, add_fixture_root

parser = argparse.ArgumentParser(description=__doc__)
parser.add_argument("directory", type=Path)
args = parser.parse_args()
output = args.directory.resolve()
output.mkdir(mode=0o700)
env = {**os.environ, "GOOS": "linux", "GOARCH": "amd64", "CGO_ENABLED": "0"}
for name, package in (
    ("fixture", "./tests/e2e/docker/testdata/container"),
    ("unraid-cli", "./cmd/unraid-cli"),
    ("live.test", "./tests/e2e/docker"),
    ("native.test", "./tests/e2e/native"),
    ("unraid-agent", "./cmd/unraid-agent"),
):
    build = ["go", "test", "-c", "-tags=integration"] if name.endswith(".test") else ["go", "build"]
    subprocess.run([*build, "-trimpath", "-o", output / name, package], env=env, cwd=REPO, check=True)
fixture = output / "fixture"
with tarfile.open(output / "fixture-root.tar", "w", format=tarfile.USTAR_FORMAT) as archive:
    add_fixture_root(archive, fixture)
fixture.unlink()
for file in ("installed-private.sh", "readme-quickstart.sh"):
    shutil.copy2(Path(__file__).with_name(file), output)
for file in ("README.md", "README.zh-CN.md"):
    shutil.copy2(REPO / file, output)
hashes = {}
for f in sorted(output.iterdir()):
    with f.open("rb") as binary:
        hashes[f.name] = hashlib.file_digest(binary, "sha256").hexdigest()
print(json.dumps(hashes, sort_keys=True))
