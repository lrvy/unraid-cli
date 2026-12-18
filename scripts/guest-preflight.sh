#!/bin/bash
# unraid-cli installed-guest preflight (run ON the guest, bash only — Unraid
# has no python3 in the base image). Read-only: it creates nothing and
# changes nothing. Exit 0 when the four installed-plugin suites can run.
#
# Required env (see docs/TESTING.md §3):
#   TEST_BOOT_SERIAL   lsblk -ndo SERIAL $TEST_BOOT_DISK | xargs
# Optional:
#   TEST_BOOT_DISK     /dev/sda
#   TEST_CLI           /usr/local/sbin/unraid-cli
#   TEST_AGENT         /usr/local/sbin/unraid-agent
#   TEST_STATE_DIR     /boot/config/plugins/unraid-cli/state
#   EXPECTED_VERSION   e.g. v2026.12.17.0006
#   TEST_ENDPOINT      e.g. http://127.0.0.1:19443
#   TEST_MANIFEST      manifest path (defaults to the installed basename)
#   TEST_OPENAPI_OUT, TEST_OLD_PACKAGE_DIR, TEST_PACKAGE_DIR (package suites)
#
# Prints one line per resolved setting, then PROBLEM: lines, then
# preflight=ok|FAIL. Missing package-staging dirs are reported as WARN for the
# guest-auth/service-events/scoped-openapi run and counted when --package is
# passed.
set -uo pipefail

BOOT_DISK=${TEST_BOOT_DISK:-/dev/sda}
CLI=${TEST_CLI:-/usr/local/sbin/unraid-cli}
AGENT=${TEST_AGENT:-/usr/local/sbin/unraid-agent}
STATE_DIR=${TEST_STATE_DIR:-/boot/config/plugins/unraid-cli/state}
CFG=/boot/config/plugins/unraid-cli/unraid-cli.cfg
VAR_INI=/var/local/emhttp/var.ini
EXPECTED=${EXPECTED_VERSION:-}
ENDPOINT=${TEST_ENDPOINT:-}
MANIFEST=${TEST_MANIFEST:-}
want_package=0
[[ ${1:-} == --package ]] && want_package=1

problems=0
warns=0
say()  { printf '  %s\n' "$*"; }
prob() { printf '  PROBLEM: %s\n' "$*"; problems=$((problems + 1)); }
warn() { printf '  WARN: %s\n' "$*"; warns=$((warns + 1)); }

guest=0
[[ -f /etc/unraid-version ]] && guest=1

# 1. guest identity
if [[ $guest == 1 ]]; then
    ver=$(tr -d '\n' </etc/unraid-version)
    say "unraid-version=$ver"
    [[ $ver == 'version="7.4.1"' ]] || prob "unraid-version is not 7.4.1"
else
    prob "not an Unraid guest: /etc/unraid-version missing"
fi

# 2. boot disk + serial
serial=''
if [[ $guest == 1 ]]; then
    serial=$(lsblk -ndo SERIAL "$BOOT_DISK" 2>/dev/null | xargs || true)
    say "boot_disk=$BOOT_DISK serial=$serial"
    if [[ -z ${TEST_BOOT_SERIAL:-} ]]; then
        prob "TEST_BOOT_SERIAL unset (use: export TEST_BOOT_SERIAL=\$(lsblk -ndo SERIAL $BOOT_DISK | xargs))"
    elif [[ $serial != "$TEST_BOOT_SERIAL" ]]; then
        prob "TEST_BOOT_SERIAL=$TEST_BOOT_SERIAL does not match $BOOT_DISK serial $serial"
    fi
fi

# 3. both binaries, same version
if [[ $guest == 1 ]]; then
    v_cli=$("$CLI" --version 2>/dev/null | xargs || true)
    v_agent=$("$AGENT" --version 2>/dev/null | xargs || true)
    say "cli_version=${v_cli:-<missing>} agent_version=${v_agent:-<missing>}"
    [[ -x $CLI ]] || prob "TEST_CLI not executable: $CLI"
    [[ -x $AGENT ]] || prob "TEST_AGENT not executable: $AGENT"
    [[ -n $v_cli && $v_cli == "$v_agent" ]] || prob "CLI and agent versions differ (${v_cli:-?} vs ${v_agent:-?})"
    version=${EXPECTED:-$v_cli}
    if [[ ! $version =~ ^v([0-9]+\.[0-9]+\.[0-9]+|[0-9]{4}\.[0-9]{2}\.[0-9]{2}\.[0-9]{4})$ ]]; then
        prob "version '$version' is not vMAJOR.MINOR.PATCH or vYYYY.MM.DD.NNNN"
    fi
    if [[ -n $EXPECTED && -n $v_cli && $EXPECTED != "$v_cli" ]]; then
        prob "EXPECTED_VERSION=$EXPECTED != built $v_cli"
    fi
fi

# 4. state dir, cfg, listener
listen=''
if [[ $guest == 1 ]]; then
    [[ -f $STATE_DIR/state.json ]] || prob "state.json missing under TEST_STATE_DIR $STATE_DIR"
    if [[ -f $CFG ]]; then
        listen=$(sed -n 's/^LISTEN="\?\([^"]*\)"\?$/\1/p' "$CFG" | head -1)
        tls=$(sed -n 's/^TLS_CERT="\?\([^"]*\)"\?$/\1/p' "$CFG" | head -1)
        say "cfg=$CFG LISTEN=${listen:-<none>} TLS_CERT=${tls:-<none>}"
    else
        prob "plugin cfg missing: $CFG"
        tls=''
    fi
fi

# 5. var.ini registration state
if [[ $guest == 1 && -f $VAR_INI ]]; then
    md=$(sed -n 's/^mdState="\(.*\)"$/\1/p' "$VAR_INI")
    guid=$(sed -n 's/^flashGUID="\(.*\)"$/\1/p' "$VAR_INI")
    rc=$(sed -n 's/^regCheck="\(.*\)"$/\1/p' "$VAR_INI")
    rt=$(sed -n 's/^regTy="\(.*\)"$/\1/p' "$VAR_INI")
    say "var.ini: mdState=${md:-?} flashGUID=${guid-?} regCheck=${rc:-?} regTy=${rt:-?}"
    [[ $md == STARTED ]] || warn "mdState=${md:-?}: array rows and array-backed shares cannot be proven here"
    [[ -n $guid ]] || warn "flashGUID empty: emhttpd is in flash-error state, capability probe hides actions"
fi

# 6. manifest (installed basename or the plain name)
if [[ $guest == 1 ]]; then
    if [[ -z $MANIFEST ]]; then
        if [[ -f /boot/config/plugins/unraid-cli.plg ]]; then
            MANIFEST=/boot/config/plugins/unraid-cli.plg
        else
            for f in /boot/config/plugins/unraid-cli-*.plg; do
                [[ -f $f ]] && MANIFEST=$f && break
            done
        fi
    fi
    if [[ -n $MANIFEST && -f $MANIFEST ]]; then
        say "manifest=$MANIFEST"
    else
        prob "no manifest at /boot/config/plugins/unraid-cli*.plg"
    fi
fi

# 7. endpoint: default http://127.0.0.1:19443 when the agent has no TLS cert
if [[ $guest == 1 && -z $ENDPOINT && -n $listen ]]; then
    if [[ -z $tls ]]; then
        ENDPOINT=http://127.0.0.1:19443
        say "TEST_ENDPOINT defaulted from cfg (no TLS_CERT): $ENDPOINT"
    fi
fi
if [[ -n $ENDPOINT && $ENDPOINT != http://* && $ENDPOINT != https://* ]]; then
    prob "TEST_ENDPOINT must be a URL: $ENDPOINT"
fi

# 8. package staging dirs (only for package-lifecycle)
if [[ -n ${TEST_OLD_PACKAGE_DIR:-} || -n ${TEST_PACKAGE_DIR:-} || $want_package == 1 ]]; then
    for d in "${TEST_OLD_PACKAGE_DIR:-}" "${TEST_PACKAGE_DIR:-}"; do
        if [[ -z $d ]]; then
            warn "package staging dir unset (TEST_OLD_PACKAGE_DIR / TEST_PACKAGE_DIR)"
        elif [[ ! -d $d ]]; then
            prob "package staging dir missing: $d"
        fi
    done
fi

[[ -z ${TEST_OPENAPI_OUT:-} ]] && warn "TEST_OPENAPI_OUT unset: scoped-openapi will run without a JSON output dir"

if [[ $problems == 0 ]]; then
    printf 'preflight=ok (warnings=%d)\n' "$warns"
    exit 0
fi
printf 'preflight=FAIL (problems=%d warnings=%d)\n' "$problems" "$warns"
exit 1
