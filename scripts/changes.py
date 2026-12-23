#!/usr/bin/env python3
"""Build the release notes (<CHANGES>) for the version being packaged.

Uses the commit subjects between the previous release tag and HEAD so the
plg's <CHANGES> lists what actually changed in this release. Falls back to a
short fixed text when the checkout has no usable Git history (e.g. an export).
"""
from __future__ import annotations

import pathlib
import re
import subprocess
import sys

ROOT = pathlib.Path(__file__).resolve().parent.parent
FALLBACK = (
    "- Initial packaged release for Unraid 7.4.1+.\n"
    "- Token-scoped management actions across nine domains.\n"
    "- Durable preflight, idempotent dispatch and read-back receipts.\n"
    "- Local configuration at /boot/config/plugins/unraid-cli/unraid-cli.cfg."
)
# Commit types that are not user-facing product changes: release mechanics,
# acceptance write-ups and test/CI-only edits.
SKIP = re.compile(r"^(docs|test|ci|build|style|chore)(\(|:)|^chore\(release\)")
MAX_LINES = 60


def git(*args: str) -> str:
    out = subprocess.run(("git", *args), cwd=ROOT, capture_output=True, text=True)
    if out.returncode != 0:
        raise OSError(out.stderr.strip())
    return out.stdout.strip()


def previous_tag() -> str | None:
    """The newest release tag reachable from HEAD, skipping a tag on HEAD."""
    try:
        # Version order, not creatordate: lightweight tags created in the same
        # second sort unstably under -creatordate, and the version string
        # (vYYYY.MM.DD.NNNN) orders releases correctly by itself.
        tags = git("tag", "--merged", "HEAD", "--sort=-version:refname").splitlines()
    except OSError:
        return None
    if not tags:
        return None
    # A tag on HEAD is the version being built (the release flow tags the
    # version commit, then packages it), so anchor on its predecessor.
    if git("rev-list", "-n1", tags[0]) == git("rev-list", "-n1", "HEAD"):
        return tags[1] if len(tags) > 1 else None
    return tags[0]


def notes() -> list[str]:
    prev = previous_tag()
    if prev is None:
        return FALLBACK.splitlines()
    subjects = git("log", f"{prev}..HEAD", "--no-merges", "--pretty=format:%s").splitlines()
    lines = [f"- {s}" for s in subjects if s and not SKIP.match(s)]
    if not lines:
        lines = [f"- {s}" for s in subjects if s] or FALLBACK.splitlines()
    return lines[:MAX_LINES]


def main() -> int:
    version = sys.argv[1] if len(sys.argv) > 1 else ""
    body = "\n".join(notes())
    print(f"### {version}\n{body}" if version else body)
    return 0


if __name__ == "__main__":
    sys.exit(main())

