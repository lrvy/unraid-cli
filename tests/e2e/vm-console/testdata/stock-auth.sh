#!/bin/bash
# Source this file in the disposable 7.4.1 QEMU guest. See README.md.
# start_stock_webgui [console_websocket_port] exports CONSOLE_ORIGIN,
# CONSOLE_CA and CONSOLE_COOKIES to the caller after a normal WebGUI login.

_console_webui_host() {
    if grep -Eq '(^|[[:space:]])unraid_cli_console_ipv6=1([[:space:]]|$)' /proc/cmdline; then
        printf '%s' '[::1]'
    else
        printf '%s' '127.0.0.1'
    fi
}

_stock_console_guest() {
    [[ $(id -u) == 0 && $(uname -r) == 6.18.64-Unraid ]] || return 1
    grep -Eq '(^|[[:space:]])unraid_cli_console_acceptance=1([[:space:]]|$)' /proc/cmdline || return 1
    local kind path disk iface flags
    kind=$(stat -f -c %T /) || return 1
    [[ $kind == ramfs || $kind == tmpfs ]] || return 1
    [[ $(findmnt -rn -M /usr -o SOURCE) == /dev/vda &&
       $(findmnt -rn -M /usr -o FSTYPE) == squashfs &&
       ,$(findmnt -rn -M /usr -o VFS-OPTIONS), == *,ro,* &&
       $(cat /sys/class/block/vda/ro) == 1 &&
       $(basename "$(readlink -f /sys/class/block/vda/device/driver)") == virtio_blk ]] || return 1
    for disk in /sys/class/block/*; do
        [[ ${disk##*/} == vda ]] && continue
        path=$(readlink -f "$disk") || return 1
        case "$path" in
            /sys/devices/virtual/block/ram[0-9]*) ;;
            /sys/devices/virtual/block/loop[0-9]*|/sys/devices/virtual/block/zram[0-9]*)
                [[ $(cat "$disk/size") == 0 ]] || return 1 ;;
            *) return 1 ;;
        esac
    done
    for iface in /sys/class/net/*; do
        [[ ${iface##*/} == lo ]] && continue
        path=$(readlink -f "$iface") || return 1
        flags=$(cat "$iface/flags") || return 1
        [[ $path == /sys/devices/virtual/net/* ]] && (( (flags & 1) == 0 )) || return 1
    done
    # Reject bind-mounted host paths even if the guest image lives on tmpfs.
    # Stock writable state is inherited from the root initramfs; /run and /tmp
    # may also be newly mounted, whole tmpfs filesystems.
    for path in /etc /etc/shadow /etc/nginx /etc/nginx/conf.d /etc/php-fpm.conf /etc/php-fpm.d /var/log /var/lib /var/lib/php /var/local /run /tmp; do
        [[ -e $path ]] || return 1
        kind=$(stat -f -c %T "$path") || return 1
        [[ $kind == ramfs || $kind == tmpfs ]] || return 1
    done
    awk '
      $5 ~ /^\/(etc|var)(\/|$)/ {bad=1}
      $5 ~ /^\/(run|tmp)(\/|$)/ && ($4 != "/" || $5 !~ /^\/(run|tmp)$/) {bad=1}
      END {exit bad}
    ' /proc/self/mountinfo || return 1
    [[ -f /etc/shadow && ! -L /etc/shadow ]] || return 1
}

_stock_login_diagnosis() {
    local status=$1 form=$2 key found source position
    printf 'STOCK_WEBGUI_FORM http=%s bytes=%s' "$status" "$(wc -c <"$form")" >&2
    for key in username password confirmPassword; do
        found=no
        grep -Fq "name=\"$key\"" "$form" && found=yes
        printf ' %s=%s' "$key" "$found" >&2
    done
    printf '\n' >&2
    for source in /var/log/phplog /var/log/php-fpm.log; do
        [[ -r $source ]] || continue
        # Output only stock paths/line numbers and fixed error categories.
        # PHP stack traces, exception arguments and response bodies are private.
        position=$(grep -Ei 'Fatal error|Uncaught|PHP Warning' "$source" |
            grep -Eo '/usr/local/emhttp/[A-Za-z0-9_./-]+\.php(:[0-9]+| on line [0-9]+)' | tail -n 1) || :
        [[ -z $position ]] || printf 'STOCK_WEBGUI_PHP location=%s\n' "$position" >&2
        for key in 'TypeError' 'ValueError' 'Failed opening required' 'Call to undefined function' 'Permission denied' 'session_start' 'FastCGI sent in stderr'; do
            if grep -Fq "$key" "$source"; then printf 'STOCK_WEBGUI_PHP category=%s\n' "$key" >&2; fi
        done
    done
}

_stock_start_webgui() (
    set +x
    set -euo pipefail
    umask 077
    export PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin LC_ALL=C
    local installed_root=0
    if [[ ${1:-} == --installed-private-root ]]; then
        shift
        [[ ${BASH_SOURCE[0]} == /fixture/stock-auth.sh &&
           $(findmnt -rn -M / -o SOURCE,FSTYPE,PROPAGATION) == 'unraid-cli-console-root tmpfs private' ]] || exit 1
        source /fixture/installed-webgui.sh
        _console_private_root || { echo "Expected isolated stock console web root" >&2; exit 1; }
        installed_root=1
    else
        _stock_console_guest || { echo "Expected isolated 7.4.1 console QEMU guest with read-only /usr" >&2; exit 1; }
    fi
    # This full manifest includes the auth-related sources and the serving binaries.
    local manifest
    manifest=$(dirname -- "${BASH_SOURCE[0]}")/stock.sha256
    sha256sum --check --status "$manifest" || { echo "Stock WebGUI manifest mismatch" >&2; exit 1; }
    local private=/run/unraid-console-webgui web_host origin
    web_host=$(_console_webui_host)
    origin="https://$web_host:38080"
    local page=/plugins/dynamix.vm.manager/vnc.html jar="$private/session.jar"
    local ws_port=${1:-} password shadow_hash reply i fpm_pid= nginx_pid= mounted=0 language_mounted=0
    if [[ -n $ws_port ]]; then
        [[ $ws_port =~ ^[1-9][0-9]{0,4}$ ]] && (( ws_port <= 65535 && ws_port != 38080 )) || exit 1
    fi
    [[ ! -e /var/run/php-fpm.sock && ! -e /var/run/nginx.pid &&
       ! -e /etc/nginx/conf.d/servers.conf && ! -e /etc/nginx/conf.d/locations.conf ]] ||
        { echo "Expected fresh guest service state" >&2; exit 1; }
    mkdir -m 700 "$private"
    trap 'if (( $? != 0 )); then
        [[ -z $nginx_pid ]] || kill "$nginx_pid" 2>/dev/null || :
        [[ -z $fpm_pid ]] || kill "$fpm_pid" 2>/dev/null || :
        (( language_mounted == 0 )) || umount /usr/local/emhttp/languages/en_US || :
        (( mounted == 0 )) || umount /etc/shadow || :
    fi' EXIT
    # Provision one local test principal in a NEW file on guest RAM. Never
    # copy or edit a pre-existing account database or run a password command
    # against the original shadow file. PHP validates the normal login form.
    password=$(openssl rand -hex 32)
    shadow_hash=$(printf '%s\n' "$password" | openssl passwd -6 -stdin)
    [[ $shadow_hash == '$6$'* ]] || exit 1
    printf 'root:%s:1:0:99999:7:::\n' "$shadow_hash" >"$private/shadow"
    chmod 600 "$private/shadow"
    mount --bind "$private/shadow" /etc/shadow
    mounted=1
    [[ $(stat -Lc '%d:%i' /etc/shadow) == "$(stat -Lc '%d:%i' "$private/shadow")" ]] || exit 1
    unset shadow_hash
    # The full release normally has a writable /usr overlay. Only the English
    # help directory needs a private upper copy for the login page: stock
    # Translations.php generates helptext.dot on first use. Keep /usr read-only.
    local english=/usr/local/emhttp/languages/en_US
    cp -a -- "$english" "$private/en_US"
    mount --bind "$private/en_US" "$english"
    language_mounted=1
    mkdir -p /var/log/pwfail /var/local/emhttp /var/lib/nginx /var/log/nginx /var/lib/php
    if [[ ! -e /var/local/emhttp/var.ini ]]; then
        printf 'START_PAGE="Main"\n' >/var/local/emhttp/var.ini
    fi
    [[ -d /usr/local/emhttp/state && -d /usr/local/emhttp/webGui/include ]] || {
        echo "Stock WebGUI state and include directories required" >&2; exit 1; }
    openssl req -x509 -newkey rsa:2048 -nodes -days 2 -subj '/CN=Disposable console test CA' \
        -addext 'basicConstraints=critical,CA:TRUE' -addext 'keyUsage=critical,keyCertSign,cRLSign' \
        -keyout "$private/ca.key" -out "$private/ca.pem" 2>"$private/cert.log"
    openssl req -new -newkey rsa:2048 -nodes -subj '/CN=127.0.0.1' \
        -keyout "$private/server.key" -out "$private/server.csr" 2>>"$private/cert.log"
    printf 'subjectAltName=IP:127.0.0.1,IP:::1\nextendedKeyUsage=serverAuth\nbasicConstraints=critical,CA:FALSE\n' >"$private/server.ext"
    openssl x509 -req -in "$private/server.csr" -CA "$private/ca.pem" -CAkey "$private/ca.key" \
        -CAcreateserial -days 2 -extfile "$private/server.ext" -out "$private/server.pem" 2>>"$private/cert.log"
    if [[ ! -e /etc/nginx/dhparam.pem ]]; then
        openssl genpkey -genparam -algorithm DH -pkeyopt group:ffdhe2048 -out /etc/nginx/dhparam.pem
    fi
    # Run only the release's location generator, checked against the published
    # archive above. The full startup script also manages Unraid Connect, API
    # and host network discovery. Supply only the isolated TLS server context.
    local START_PAGE=Main LOCATIONS=/etc/nginx/conf.d/locations.conf
    sed -n '/^build_locations(){$/,/^}$/p' /usr/local/etc/rc.d/rc.nginx >"$private/locations-generator.sh"
    . "$private/locations-generator.sh"
    build_locations
    cat >/etc/nginx/conf.d/servers.conf <<EOF
server {
    listen $web_host:38080 ssl;
    server_name $web_host;
    ssl_certificate $private/server.pem;
    ssl_certificate_key $private/server.key;
    location ~ /wsproxy/38080/ { return 403; }
    include /etc/nginx/conf.d/locations.conf;
}
EOF
    /usr/sbin/php-fpm --nodaemonize --allow-to-run-as-root --fpm-config /etc/php-fpm.conf \
        --pid "$private/php-fpm.pid" >"$private/fpm.log" 2>&1 &
    fpm_pid=$!
    for ((i=0; i<150; i++)); do
        [[ ! -S /var/run/php-fpm.sock ]] || break
        kill -0 "$fpm_pid" || exit 1
        sleep 0.1
    done
    [[ -S /var/run/php-fpm.sock ]] || { echo "PHP-FPM socket unavailable" >&2; exit 1; }
    /usr/sbin/nginx -t -c /etc/nginx/nginx.conf >"$private/nginx-test.log" 2>&1
    /usr/sbin/nginx -g 'daemon off;' -c /etc/nginx/nginx.conf >"$private/nginx.log" 2>&1 &
    nginx_pid=$!
    local -a client=(/usr/bin/curl -q --silent --show-error --http1.1 --noproxy '*' --cacert "$private/ca.pem" --max-time 10)
    for ((i=0; i<150; i++)); do
        kill -0 "$nginx_pid" || exit 1
        if "${client[@]}" --output /dev/null "$origin/login" 2>/dev/null; then break; fi
        sleep 0.1
    done
    reply=$("${client[@]}" -o /dev/null -w '%{http_code} %{redirect_url}' "$origin$page")
    [[ $reply == "302 $origin/login" ]] || { echo "Expected anonymous console redirect" >&2; exit 1; }
    if [[ -n $ws_port ]]; then
        reply=$("${client[@]}" -o /dev/null -w '%{http_code} %{redirect_url}' \
            -H 'Connection: Upgrade' -H 'Upgrade: websocket' -H 'Sec-WebSocket-Version: 13' \
            -H "Sec-WebSocket-Key: $(openssl rand -base64 16)" "$origin/wsproxy/$ws_port/")
        [[ $reply == "302 $origin/login" ]] || { echo "Expected anonymous WebSocket redirect" >&2; exit 1; }
    fi
    reply=$("${client[@]}" -o "$private/login.html" -w '%{http_code}' "$origin/login")
    [[ $reply == 200 ]] && grep -q 'name="username"' "$private/login.html" &&
        grep -q 'name="password"' "$private/login.html" || { _stock_login_diagnosis "$reply" "$private/login.html"; echo "Expected normal WebGUI login form" >&2; exit 1; }
    reply=$(printf '%s' "$password" | "${client[@]}" -o /dev/null -c "$jar" \
        -w '%{http_code} %{redirect_url}' --data-urlencode username=root --data-urlencode 'password@-' "$origin/login")
    unset password
    [[ $reply == "302 $origin/"* && $reply != "302 $origin/login" && -s $jar ]] ||
        { echo "Stock form login did not establish its session" >&2; exit 1; }
    reply=$("${client[@]}" -b "$jar" -o "$private/console.html" -w '%{http_code}' "$origin$page")
    [[ $reply == 200 ]] && cmp -s "$private/console.html" "/usr/local/emhttp$page" ||
        { echo "Authenticated noVNC page differs from release" >&2; exit 1; }
    if (( installed_root )); then
        printf '%s\n' "$origin" >"$private/verified-origin"
    fi
    printf 'STOCK_WEBGUI_LOGIN origin=%s anonymous_page=302 authenticated_page=200 stock_files=verified\n' "$origin"
    if [[ -n $ws_port ]]; then printf 'STOCK_WEBGUI_WEBSOCKET anonymous=302\n'; fi
)

start_stock_webgui() {
    local helper
    helper=$(realpath -- "${BASH_SOURCE[0]}") || return 1
    # A fresh Bash process keeps errexit active even when callers use an if/||.
    /bin/bash --noprofile --norc "$helper" --provision "$@" || return $?
    export CONSOLE_ORIGIN="https://$(_console_webui_host):38080"
    export CONSOLE_CA=/run/unraid-console-webgui/ca.pem
    export CONSOLE_COOKIES=/run/unraid-console-webgui/session.jar
}

if [[ ${BASH_SOURCE[0]} == "$0" ]]; then
    [[ ${1:-} == --provision && $# -le 2 ]] || { echo "Source this file and call start_stock_webgui [console_port]" >&2; exit 2; }
    shift
    _stock_start_webgui "$@"
fi
