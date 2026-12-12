#!/bin/bash
# Remove the unraid-cli package while preserving the administrator's config and
# private state. Those are user data, not package files.
set -eu

ROOT="${UNRAID_CLI_ROOT:-}"
prefix() { printf '%s%s' "$ROOT" "$1"; }

if [ -z "$ROOT" ] && [ -x /etc/rc.d/rc.unraid-cli ]; then
	/etc/rc.d/rc.unraid-cli stop
fi

if [ -n "$ROOT" ]; then
	rm -f "$(prefix /usr/local/sbin/unraid-agent)"
	rm -f "$(prefix /etc/rc.d/rc.unraid-cli)"
	rm -rf "$(prefix /usr/local/emhttp/plugins/unraid-cli)"
else
	if compgen -G "/var/log/packages/unraid-cli-*" >/dev/null; then
		TERM="${TERM:-dumb}" removepkg unraid-cli
	fi
	if [ -e /usr/local/sbin/unraid-agent ]; then
		echo "unraid-cli: package removal left the agent installed" >&2
		exit 1
	fi
fi

echo "unraid-cli removed; config and state were preserved"
