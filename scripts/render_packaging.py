#!/usr/bin/env python3
"""Render the release manifest from packaging templates."""
from __future__ import annotations

import pathlib
import sys

root = pathlib.Path(__file__).resolve().parent.parent
version, pkg, sha, url = sys.argv[1:5]

install = (root / "packaging/install.sh").read_text()
remove = (root / "packaging/remove.sh").read_text()
template = (root / "packaging/unraid-cli.plg.in").read_text()
out = (template
       .replace("@VERSION@", version)
       .replace("@PKG@", pkg)
       .replace("@SHA256@", sha)
       .replace("@URL@", url)
       .replace("@INSTALL_SCRIPT@", install.replace("@PKG@", pkg))
       .replace("@REMOVE_SCRIPT@", remove))
if "@" in out.replace("@@", ""):
    leftovers = [line for line in out.splitlines() if "@" in line and "email" not in line.lower()]
    if leftovers:
        raise SystemExit("unrendered template placeholders:\n" + "\n".join(leftovers[:10]))
destination = pathlib.Path(sys.argv[5]) if len(sys.argv) > 5 else root / "dist/unraid-cli.plg"
destination.parent.mkdir(parents=True, exist_ok=True)
destination.write_text(out)
print(f"rendered {destination.name} for {version}")
