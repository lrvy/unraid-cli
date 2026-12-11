#!/usr/bin/env python3
"""Print release notices for the same Linux/amd64 package graph used by make build."""
import os
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
MODULE = "github.com/lrvy/unraid-cli"


def go(*args):
    env = dict(os.environ, GOOS="linux", GOARCH="amd64", CGO_ENABLED="0",
               GOTOOLCHAIN="local", GOPROXY="off")
    return subprocess.check_output(["go", *args], cwd=ROOT, env=env, text=True)


def source_comment(path, first, last):
    lines = path.read_text().splitlines()
    start = next(i for i, line in enumerate(lines) if first in line)
    end = next(i for i in range(start, len(lines)) if last in lines[i])
    return "\n".join(line.removeprefix("//").strip() for line in lines[start:end + 1])


def notices():
    goroot = Path(go("env", "GOROOT").strip())
    version = go("env", "GOVERSION").strip()
    fmt = '{{.ImportPath}}\t{{.Standard}}\t{{join .GoFiles " "}} {{join .SFiles " "}} {{join .SysoFiles " "}}'
    graph = go("list", "-deps", "-f", fmt, "./cmd/unraid-agent", "./cmd/unraid-cli")
    files = set()
    licenses = {"LICENSE", "PATENTS"}
    for row in graph.splitlines():
        name, std, compiled = row.split("\t")
        if name.startswith(MODULE + "/"):
            continue
        if std != "true":
            raise ValueError("review notices for the new non-standard Go dependency")
        files.update(name + "/" + file for file in compiled.split())
        if name.startswith("vendor/"):
            ancestor = goroot / "src" / name
            while not (ancestor / "LICENSE").is_file():
                ancestor = ancestor.parent
                if ancestor == goroot / "src":
                    raise ValueError("vendored component has no license file")
            for item in ["LICENSE", "PATENTS"]:
                if (ancestor / item).is_file():
                    licenses.add((ancestor / item).relative_to(goroot).as_posix())

    parts = [("unraid-cli", (ROOT / "LICENSE").read_text())]
    for name in sorted(licenses):
        parts.append((f"Go {version}, {name}", (goroot / name).read_text()))

    # These Go source files carry component-specific notices in addition to
    # the distribution license. Match stable text markers, not line numbers.
    comments = [
        ("runtime/memmove_amd64.s", "Copyright ©", "// THE SOFTWARE."),
        ("math/acosh.go", "Copyright (C) 1993", "is preserved."),
        ("math/atan.go", "Cephes Math Library Release", "// guarantee."),
        ("crypto/internal/fips140/nistec/p256_ordinv.go", "Copyright (c)", "SUCH DAMAGE."),
        ("crypto/internal/fips140/edwards25519/scalar.go", "Copyright (c)", "SUCH DAMAGE."),
    ]
    for name, start, end in comments:
        if name in files:
            parts.append((f"Go {version}, {name}", source_comment(goroot / "src" / name, start, end)))
    if "unicode/tables.go" in files:
        parts.append(("Unicode character data (https://www.unicode.org/license.txt)",
                      (ROOT / "scripts/unicode-license.txt").read_text()))
    fiat_dir = "crypto/internal/fips140/nistec/fiat"
    if any(name.startswith(fiat_dir + "/") for name in files):
        parts.append((f"Go {version}, {fiat_dir}", (goroot / "src" / fiat_dir / "README").read_text()))
    if any(name.startswith("crypto/internal/boring/") and name.endswith(".syso") for name in files):
        parts.append(("BoringSSL", (goroot / "src/crypto/internal/boring/LICENSE").read_text()))
    return "\n\n".join(f"{label}\n{'=' * len(label)}\n\n{body.strip()}" for label, body in parts) + "\n"


if __name__ == "__main__":
    try:
        sys.stdout.write(notices())
    except (OSError, ValueError, StopIteration, subprocess.CalledProcessError):
        sys.exit("Unable to verify the release toolchain notice sources.")
