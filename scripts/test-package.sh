#!/bin/bash
# Exercise the packaged install/upgrade/remove flow in a temporary root.
# No host files are modified.
set -euo pipefail

CDIR=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
cd "$CDIR"

VERSION=$(make -s version)
VERSION=${VERSION#v}
PKG="unraid-cli-${VERSION}-x86_64-1.txz"
[ -f "dist/$PKG" ] || ./scripts/package.sh

TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT

mkdir -p "$TMP/etc" "$TMP/boot/config/plugins/unraid-cli"
cp "dist/$PKG" "$TMP/boot/config/plugins/unraid-cli/$PKG"

printf 'version="7.4.0"\n' >"$TMP/etc/unraid-version"
if UNRAID_CLI_ROOT="$TMP" packaging/install.sh "$TMP/boot/config/plugins/unraid-cli/$PKG" >/tmp/unraid-pkg-reject.log 2>&1; then
	echo "FAIL: 7.4.0 was accepted" >&2
	exit 1
fi
grep -q '7.4.1 or newer' /tmp/unraid-pkg-reject.log

printf 'version="7.4.1"\n' >"$TMP/etc/unraid-version"
UNRAID_CLI_ROOT="$TMP" packaging/install.sh "$TMP/boot/config/plugins/unraid-cli/$PKG"
[ -x "$TMP/usr/local/sbin/unraid-agent" ]
[ -x "$TMP/etc/rc.d/rc.unraid-cli" ]
[ -f "$TMP/usr/local/emhttp/plugins/unraid-cli/README.md" ]
[ -f "$TMP/boot/config/plugins/unraid-cli/unraid-cli.cfg" ]
[ -d "$TMP/mnt/user/appdata/unraid-cli/state" ]

"$TMP/usr/local/sbin/unraid-agent" --version | grep -qx 'v0.1.0'
"$TMP/usr/local/sbin/unraid-agent" --state-dir "$TMP/state" token init
[ -f "$TMP/state/state.json" ]

# A declared supported maintenance release must also install; the config is
# preserved because it is user data.
printf 'version="7.4.10"\n' >"$TMP/etc/unraid-version"
UNRAID_CLI_ROOT="$TMP" packaging/install.sh "$TMP/boot/config/plugins/unraid-cli/$PKG"

bash -n packaging/rc.unraid-cli packaging/install.sh packaging/remove.sh

# Reinstall must be idempotent and must preserve an edited config.
echo '# local edit' >>"$TMP/boot/config/plugins/unraid-cli/unraid-cli.cfg"
UNRAID_CLI_ROOT="$TMP" packaging/install.sh "$TMP/boot/config/plugins/unraid-cli/$PKG"
grep -q '# local edit' "$TMP/boot/config/plugins/unraid-cli/unraid-cli.cfg"

UNRAID_CLI_ROOT="$TMP" packaging/remove.sh
[ ! -e "$TMP/usr/local/sbin/unraid-agent" ]
[ ! -e "$TMP/etc/rc.d/rc.unraid-cli" ]
[ -f "$TMP/boot/config/plugins/unraid-cli/unraid-cli.cfg" ]

python3 - <<'PY'
import xml.etree.ElementTree as ET
for path in ("packaging/unraid-cli.plg", "packaging/unraid-cli-ca.xml", "packaging/ca_profile.xml"):
    ET.parse(path)
print("XML manifests valid")
PY

echo "PASS: package install/upgrade/remove and version gate"
