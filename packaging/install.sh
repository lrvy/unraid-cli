#!/bin/bash
# Install or upgrade the unraid-cli package.
#
# UNRAID_CLI_ROOT is intentionally supported for the offline package test. In a
# real install it is empty, so all paths are absolute and upgradepkg updates the
# Slackware package database.
set -eu

ROOT="${UNRAID_CLI_ROOT:-}"
prefix() { printf '%s%s' "$ROOT" "$1"; }
die() { echo "unraid-cli: $*" >&2; exit 1; }

VFILE="$(prefix /etc/unraid-version)"
[ -r "$VFILE" ] || die "cannot read /etc/unraid-version"
VERSION=$(sed -n 's/^version="\(.*\)"/\1/p' "$VFILE" | head -n 1)
[ -n "$VERSION" ] || die "cannot determine Unraid version"

# sort -V: 7.4.0 sorts before 7.4.1; 7.4.10 sorts after. Reject anything older
# than 7.4.1, including malformed values.
MIN="7.4.1"
if [ "$(printf '%s\n' "$MIN" "$VERSION" | sort -V | head -n 1)" != "$MIN" ]; then
	die "Unraid $MIN or newer is required (found ${VERSION:-unknown})"
fi

PKG="${1:-$(prefix /boot/config/plugins/unraid-cli/@PKG@)}"
[ -r "$PKG" ] || die "package not found: $PKG"

if [ -n "$ROOT" ]; then
	mkdir -p "$ROOT"
	tar -xJf "$PKG" -C "$ROOT"
else
	# The package is already on /boot; upgradepkg records it in the native
	# package database so removepkg can clean it up later.
	upgradepkg --install-new "$PKG"
fi

PLUGDIR="$(prefix /usr/local/emhttp/plugins/unraid-cli)"
BOOTDIR="$(prefix /boot/config/plugins/unraid-cli)"
mkdir -p "$BOOTDIR"
if [ ! -f "$BOOTDIR/unraid-cli.cfg" ]; then
	cp "$PLUGDIR/unraid-cli.cfg.default" "$BOOTDIR/unraid-cli.cfg"
	chmod 0600 "$BOOTDIR/unraid-cli.cfg"
fi
mkdir -p "$(prefix /mnt/user/appdata/unraid-cli/state)"
chmod 0700 "$(prefix /mnt/user/appdata/unraid-cli/state)"

if [ -z "$ROOT" ]; then
	/etc/rc.d/rc.unraid-cli start || die "service failed to start; see /var/log/unraid-cli.log"
fi

echo "unraid-cli $VERSION installed"
echo "config:  $BOOTDIR/unraid-cli.cfg"
echo "state:   $(prefix /mnt/user/appdata/unraid-cli/state)"
