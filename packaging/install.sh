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

# Compare stable release components numerically on Linux and macOS. Fail
# closed for malformed versions and release candidates with unknown behavior.
if ! awk -v version="$VERSION" 'BEGIN {
    if (version !~ /^[0-9]+[.][0-9]+[.][0-9]+$/) exit 1
    split(version, v, "[.]")
    exit !(v[1]+0 > 7 || (v[1]+0 == 7 && (v[2]+0 > 4 || (v[2]+0 == 4 && v[3]+0 >= 1))))
}'; then
	die "Unraid 7.4.1 or newer is required (found ${VERSION:-unknown})"
fi

PKG="${1:-$(prefix /boot/config/plugins/unraid-cli/@PKG@)}"
[ -r "$PKG" ] || die "package not found: $PKG"

if [ -n "$ROOT" ]; then
	mkdir -p "$ROOT"
	tar -xJf "$PKG" -C "$ROOT"
else
	# The package is already on /boot; upgradepkg records it in the native
	# package database so removepkg can clean it up later.
	if [ -x /etc/rc.d/rc.unraid-cli ]; then
        /etc/rc.d/rc.unraid-cli stop || die "could not stop the previous service"
    fi
    # pkgtools uses tput to format status even when invoked by the WebUI.
    TERM="${TERM:-dumb}" upgradepkg --install-new --reinstall "$PKG"
fi

PLUGDIR="$(prefix /usr/local/emhttp/plugins/unraid-cli)"
BOOTDIR="$(prefix /boot/config/plugins/unraid-cli)"
mkdir -p "$BOOTDIR"
if [ ! -f "$BOOTDIR/unraid-cli.cfg" ]; then
	cp "$PLUGDIR/unraid-cli.cfg.default" "$BOOTDIR/unraid-cli.cfg"
	chmod 0600 "$BOOTDIR/unraid-cli.cfg"
fi
if [ -n "$ROOT" ]; then
    mkdir -p "$(prefix /mnt/user/appdata/unraid-cli/state)"
    chmod 0700 "$(prefix /mnt/user/appdata/unraid-cli/state)"
fi

if [ -z "$ROOT" ]; then
	/etc/rc.d/rc.unraid-cli start || die "service failed to start; see /var/log/unraid-cli.log"
fi

echo "unraid-cli installed on Unraid $VERSION"
echo "config:  $BOOTDIR/unraid-cli.cfg"
