#!/bin/bash
# Exercise the packaged install/upgrade/remove flow in a temporary root.
# No host files are modified.
set -euo pipefail

CDIR=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
cd "$CDIR"

VERSION=$(make -s version)
VERSION=${VERSION#v}
PKG="unraid-cli-${VERSION}-x86_64-1.txz"
./scripts/package.sh

TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT

mkdir -p "$TMP/etc" "$TMP/boot/config/plugins/unraid-cli"
cp "dist/$PKG" "$TMP/boot/config/plugins/unraid-cli/$PKG"

printf 'version="7.4.0"\n' >"$TMP/etc/unraid-version"
if UNRAID_CLI_ROOT="$TMP" packaging/install.sh "$TMP/boot/config/plugins/unraid-cli/$PKG" >"$TMP/reject.log" 2>&1; then
	echo "FAIL: 7.4.0 was accepted" >&2
	exit 1
fi
grep -q '7.4.1 or newer' "$TMP/reject.log"

printf 'version="7.4.1"\n' >"$TMP/etc/unraid-version"
UNRAID_CLI_ROOT="$TMP" packaging/install.sh "$TMP/boot/config/plugins/unraid-cli/$PKG"
[ -x "$TMP/usr/local/sbin/unraid-agent" ]
[ -x "$TMP/etc/rc.d/rc.unraid-cli" ]
[ -f "$TMP/usr/local/emhttp/plugins/unraid-cli/README.md" ]
ui="$TMP/usr/local/emhttp/plugins/unraid-cli"
python3 scripts/release_notices.py > "$TMP/expected-notices.txt"
cmp "$TMP/expected-notices.txt" dist/THIRD-PARTY-NOTICES.txt
cmp "$TMP/expected-notices.txt" "$ui/THIRD-PARTY-NOTICES.txt"
for ui_file in UnraidCLI.page settings.php access.php settings.js; do
    cmp "packaging/webui/$ui_file" "$ui/$ui_file"
done
if command -v php >/dev/null 2>&1; then
    php -n -l "$ui/settings.php"
    php -n -l "$ui/UnraidCLI.page"
    php -d auto_prepend_file= -d auto_append_file= scripts/test-webui.php "$ui/settings.php"
fi
if command -v node >/dev/null 2>&1; then node --check "$ui/settings.js"; fi
[ -f "$TMP/boot/config/plugins/unraid-cli/unraid-cli.cfg" ]
[ -d "$TMP/mnt/user/appdata/unraid-cli/state" ]

cmp dist/unraid-agent "$TMP/usr/local/sbin/unraid-agent"
python3 - <<'PYELF'
import struct
from pathlib import Path

for name in ("unraid-agent", "unraid-cli"):
    with (Path("dist") / name).open("rb") as binary:
        header = binary.read(64)
    if header[:6] != b"\x7fELF\x02\x01" or struct.unpack_from("<H", header, 18)[0] != 62:
        raise SystemExit(f"{name} is not a little-endian x86_64 ELF")
PYELF
for binary in dist/unraid-agent dist/unraid-cli; do
    go version -m "$binary" | grep -Eq 'vcs.revision=[a-f0-9]{40}$'
done
if [ "$(uname -s)/$(uname -m)" = Linux/x86_64 ]; then
    "$TMP/usr/local/sbin/unraid-agent" --version | grep -qx 'v0.1.0-alpha'
    dist/unraid-cli --version | grep -qx 'v0.1.0-alpha'
    "$TMP/usr/local/sbin/unraid-agent" --state-dir "$TMP/state" token init
    [ -f "$TMP/state/state.json" ]
else
    echo "Linux binary execution requires the Linux/amd64 acceptance run"
fi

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
for path in ("dist/unraid-cli.plg", "packaging/unraid-cli-ca.xml", "packaging/ca_profile.xml"):
    ET.parse(path)
assert ET.parse("dist/unraid-cli.plg").getroot().get("launch") == "Settings/UnraidCLI"
print("XML manifests valid")
PY

echo "PASS: package install/upgrade/remove and version gate"
