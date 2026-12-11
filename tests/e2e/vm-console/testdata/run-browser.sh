#!/bin/bash
# Run inside the disposable guest after its normal WebGUI login.
set -euo pipefail
umask 077
: "${CONSOLE_ORIGIN:?}" "${CONSOLE_PATH:?}" "${CONSOLE_PPM:?}" "${CONSOLE_CA:?}" "${CONSOLE_COOKIES:?}" "${CONSOLE_WEBSOCKET:?}"
[[ $CONSOLE_ORIGIN == https://127.0.0.1:38080 || $CONSOLE_ORIGIN == 'https://[::1]:38080' ]]
if [[ ${CONSOLE_INSTALLED_CHROOT:-0} == 1 ]]; then
    [[ $(realpath -- "$0") == /fixture/run-browser.sh ]]
    source /fixture/installed-webgui.sh
    _console_private_root browser
else
    [[ $(id -u) == 0 && $(cat /sys/class/block/vda/serial) == unraid-console-usr && $(cat /sys/class/block/vda/ro) == 1 ]]
    grep -Eq '(^|[[:space:]])unraid_cli_console_acceptance=1([[:space:]]|$)' /proc/cmdline
    [[ $(findmnt -n -o SOURCE -T /usr) == /dev/vda && $(findmnt -n -o FSTYPE -T /usr) == squashfs ]]
    [[ $(findmnt -n -o FSTYPE -T /tmp) == tmpfs && $(ip -o link show up | awk -F': ' '{print $2}') == lo && -z $(ip route show default) ]]
fi
[[ -f $CONSOLE_COOKIES && ! -L $CONSOLE_COOKIES && -r $CONSOLE_CA && -r $CONSOLE_PPM ]]

appimage=/usr/bin/firefox-154.0.r20260812182057-x86_64.AppImage
expected=1ecc14e5d4eaefb40f34db9de9a8bfa269d0720df29c6f530fb60f60c2cacf3e
actual=$(sha256sum -- "$appimage")
[[ ${actual%% *} == "$expected" ]]
assets=$(cd -- "$(dirname -- "$0")" && pwd)
work=$(mktemp -d /tmp/console-firefox.XXXXXXXX)
browser_home="$work/home"
trap 'rm -rf -- "$work"' EXIT
chmod 0711 "$work"
browser_uid=$(id -u nobody)
browser_gid=$(id -g nobody)
[[ $browser_uid != 0 && $browser_gid != 0 ]]
mkdir -p "$browser_home/profile" "$browser_home/runtime" "$browser_home/tmp"
chmod 0700 "$browser_home" "$browser_home/profile" "$browser_home/runtime" "$browser_home/tmp"
cat >"$browser_home/profile/user.js" <<'PREFS'
user_pref("browser.aboutwelcome.enabled", false);
user_pref("browser.shell.checkDefaultBrowser", false);
user_pref("browser.startup.homepage_override.mstone", "ignore");
user_pref("startup.homepage_welcome_url", "");
user_pref("startup.homepage_welcome_url.additional", "");
PREFS
chown -R "$browser_uid:$browser_gid" "$browser_home"
(
    cd "$work"
    umask 022
    "$appimage" --appimage-extract >/dev/null
)
appdir="$work/squashfs-root"
[[ -f $appdir/distribution/policies.json && -x $appdir/AppRun ]]
# Firefox 154 imports Certificates.Install into the profile. Preserve the
# bundled distribution policy and add only this guest's trusted root.
install -m 0644 -- "$CONSOLE_CA" "$appdir/distribution/console-ca.pem"
jq --arg ca "$appdir/distribution/console-ca.pem" '.policies.Certificates.Install = [$ca]' \
    "$appdir/distribution/policies.json" >"$work/policies.json"
install -m 0644 "$work/policies.json" "$appdir/distribution/policies.json"
export CONSOLE_BROWSER_WORK="$work" CONSOLE_BROWSER_UID="$browser_uid" CONSOLE_BROWSER_GID="$browser_gid"
unset NODE_EXTRA_CA_CERTS
/usr/local/bin/node "$assets/browser.cjs"
