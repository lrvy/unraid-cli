"""Build the scoped console CLI and TLS Agent harness from the supplied checkout."""

import json
import os
from pathlib import Path
import subprocess


def build_cli(repo: Path, work: Path) -> Path:
    repo = repo.resolve(strict=True)
    work = work.resolve()
    work.mkdir(parents=True, exist_ok=True)
    tmp = work / "tmp"
    tmp.mkdir(mode=0o700, exist_ok=True)
    fixtures = Path(__file__).resolve().parent / "testdata"
    # The compiler sees these additional files only for the two fixture builds.
    # The normal Agent, native VM adapter and CLI package come from repo.
    overlay = work / "cli-overlay.json"
    sources = {
        "internal/adapters/console_matrix_fixture.go": "vm/native.go",
        "cmd/unraid-cli/console_matrix_ca.go": "trust/ca.go",
        "cmd/spice-fixture-matrix/main.go": "generator/main.go",
    }
    overlay.write_text(json.dumps({"Replace": {
        str(repo / target): str(fixtures / source) for target, source in sources.items()
    }}), encoding="utf-8")
    env = dict(os.environ, GOWORK="off", GOPROXY="off", GOTOOLCHAIN="local",
               GOFLAGS="", TMPDIR=str(tmp))
    for binary, package in (("fixture-unraid-cli", "unraid-cli"),
                            ("generate-paths", "spice-fixture-matrix")):
        subprocess.run(["go", "build", "-overlay", str(overlay), "-tags", "consolematrix",
                        "-trimpath", "-buildvcs=false", "-o", str(work / binary),
                        "./cmd/" + package], check=True, cwd=repo, env=env)
    return work / "generate-paths"
