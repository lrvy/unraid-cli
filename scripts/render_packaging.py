#!/usr/bin/env python3
"""Render the release manifest from packaging templates."""
from __future__ import annotations

import pathlib
import sys

root = pathlib.Path(__file__).resolve().parent.parent
if str(root / "scripts") not in sys.path:
    sys.path.insert(0, str(root / "scripts"))
from changes import notes  # noqa: E402

version, pkg, sha, url = sys.argv[1:5]
# The plugin README opens with an "#### <name>" heading; CA's Overview is the
# paragraph under it, so drop the heading line instead of just the first word.
readme = (root / "packaging/plugin-readme.md").read_text().strip().splitlines()
body = [line for line in readme if not line.lstrip().startswith("#")]
description = " ".join(" ".join(body).split()).replace("`", "")
changes_text = f"### {version}\n" + "\n".join(notes())
for value in (description, changes_text):
    if "]]>" in value:
        raise SystemExit("manifest text contains a CDATA terminator")

install = (root / "packaging/install.sh").read_text()
remove = (root / "packaging/remove.sh").read_text()
template = (root / "packaging/unraid-cli.plg.in").read_text()
out = (template
       .replace("@DESCRIPTION@", description)
       .replace("@CHANGES@", changes_text)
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
