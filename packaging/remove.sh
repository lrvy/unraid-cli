#!/bin/bash
# Remove the unraid-cli package while preserving the administrator's config and
# private state. Those are user data, not package files.
set -eu

ROOT="${UNRAID_CLI_ROOT:-}"
prefix() { printf '%s%s' "$ROOT" "$1"; }

if [ -z "$ROOT" ] && [ -x /etc/rc.d/rc.unraid-cli ]; then
	/etc/rc.d/rc.unraid-cli stop || true
fi

if [ -n "$ROOT" ]; then
	rm -rf "$(prefix /usr/local/sbin/unraid-agent)"
	rm -f "$(prefix /etc/rc.d/rc.unraid-cli)"
	rm -rf "$(prefix /usr/local/emhttp/plugins/unraid-cli)"
else
	removepkg unraid-cli || true
	rm -rf /usr/local/emhttp/plugins/unraid-cli
fi

echo "unraid-cli removed; config and state were preserved"
