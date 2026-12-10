#!/bin/bash
# Build release artifacts without network access.
set -euo pipefail

CDIR=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
cd "$CDIR"

VERSION=$(make -s version)
VERSION=${VERSION#v}
PKG="unraid-cli-${VERSION}-x86_64-1.txz"
URL="https://github.com/lrvy/unraid-cli/releases/download/v${VERSION}/${PKG}"
ROOT="build/package-root"

make build

rm -rf "$ROOT"
mkdir -p "$ROOT/usr/local/sbin" \
	"$ROOT/usr/local/emhttp/plugins/unraid-cli" \
	"$ROOT/etc/rc.d"
install -m 0755 dist/unraid-agent "$ROOT/usr/local/sbin/unraid-agent"
install -m 0755 packaging/rc.unraid-cli "$ROOT/etc/rc.d/rc.unraid-cli"
install -m 0644 packaging/unraid-cli.cfg.default \
	"$ROOT/usr/local/emhttp/plugins/unraid-cli/unraid-cli.cfg.default"
install -m 0644 packaging/plugin-readme.md \
	"$ROOT/usr/local/emhttp/plugins/unraid-cli/README.md"
install -m 0644 packaging/icon.png \
	"$ROOT/usr/local/emhttp/plugins/unraid-cli/icon.png"

mkdir -p dist
tar --owner=0 --group=0 --numeric-owner \
	-C "$ROOT" -cJf "dist/$PKG" .

SHA256=$(sha256sum "dist/$PKG" | awk '{print $1}')
python3 scripts/render_packaging.py "$VERSION" "$PKG" "$SHA256" "$URL"
cp packaging/unraid-cli.plg "dist/unraid-cli.plg"
cp packaging/unraid-cli-ca.xml "dist/unraid-cli-ca.xml"

(
	cd dist
	sha256sum "$PKG" unraid-cli.plg unraid-cli-ca.xml > SHA256SUMS
)

echo "built:"
ls -lh "dist/$PKG" dist/unraid-cli.plg dist/unraid-cli-ca.xml dist/SHA256SUMS
echo "sha256: $SHA256"
