#!/bin/bash
# Build release artifacts without network access.
set -euo pipefail

CDIR=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
cd "$CDIR"

VERSION=$(make -s version)
VERSION=${VERSION#v}
PKG="unraid-cli-${VERSION}-x86_64-1.txz"
URL="https://github.com/lrvy/unraid-cli/releases/download/v${VERSION}/${PKG}"
ROOT=$(mktemp -d)
trap 'rm -rf "$ROOT"' EXIT

make build

mkdir -p "$ROOT/usr/local/sbin" \
	"$ROOT/usr/local/emhttp/plugins/unraid-cli" \
	"$ROOT/etc/rc.d"
install -m 0755 dist/unraid-agent "$ROOT/usr/local/sbin/unraid-agent"
install -m 0755 dist/unraid-cli "$ROOT/usr/local/sbin/unraid-cli"
for ui_file in UnraidCLI.page settings.php access.php settings.js; do
    install -m 0644 "packaging/webui/$ui_file" "$ROOT/usr/local/emhttp/plugins/unraid-cli/$ui_file"
done
for event in started stopping_svcs; do
    event_dir="$ROOT/usr/local/emhttp/plugins/unraid-cli/event/$event"
    mkdir -p "$event_dir"
    install -m 0755 packaging/array-event.sh "$event_dir/unraid-cli"
done
install -m 0755 packaging/rc.unraid-cli "$ROOT/etc/rc.d/rc.unraid-cli"
install -m 0644 packaging/unraid-cli.cfg.default \
	"$ROOT/usr/local/emhttp/plugins/unraid-cli/unraid-cli.cfg.default"
install -m 0644 packaging/plugin-readme.md \
	"$ROOT/usr/local/emhttp/plugins/unraid-cli/README.md"
python3 scripts/release_notices.py > "$ROOT/usr/local/emhttp/plugins/unraid-cli/THIRD-PARTY-NOTICES.txt"
install -m 0644 packaging/icon.png \
	"$ROOT/usr/local/emhttp/plugins/unraid-cli/icon.png"

mkdir -p dist
install -m 0644 "$ROOT/usr/local/emhttp/plugins/unraid-cli/THIRD-PARTY-NOTICES.txt" dist/THIRD-PARTY-NOTICES.txt
python3 - "$ROOT" "dist/$PKG" <<'PYARCHIVE'
import os
import pathlib
import sys
import tarfile

root = pathlib.Path(sys.argv[1])
epoch = int(os.environ.get("SOURCE_DATE_EPOCH", "0"))

def metadata(member):
    member.uid = member.gid = 0
    member.uname = member.gname = "root"
    member.mtime = epoch
    member.mode = 0o755 if member.isdir() or member.mode & 0o111 else 0o644
    return member

with tarfile.open(sys.argv[2], "w:xz", format=tarfile.USTAR_FORMAT) as archive:
    for path in sorted(root.rglob("*")):
        archive.add(path, arcname=path.relative_to(root), recursive=False, filter=metadata)
PYARCHIVE

SHA256=$(sha256sum "dist/$PKG" | awk '{print $1}')
python3 scripts/render_packaging.py "$VERSION" "$PKG" "$SHA256" "$URL" dist/unraid-cli.plg
cp packaging/unraid-cli-ca.xml dist/unraid-cli-ca.xml

(
    cd dist
    sha256sum "$PKG" unraid-cli.plg unraid-cli-ca.xml unraid-agent unraid-cli THIRD-PARTY-NOTICES.txt > SHA256SUMS
    sha256sum -c SHA256SUMS
)
