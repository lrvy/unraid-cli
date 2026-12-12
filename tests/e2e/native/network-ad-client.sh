#!/bin/bash
# Called by the private AD controller harness inside its client namespaces.
# The outer harness owns the disposable controller, realm and Samba config.
set +x
set -Eeuo pipefail
umask 077
export LC_ALL=C
stage=guest-identity
trap 'printf "FAIL AD client during %s at line %s\n" "$stage" "$LINENO" >&2' ERR

: "${TEST_AGENT:?}" "${TEST_CLI:?}" "${AD_PRIVATE:?}" "${AD_PASSWORD_FILE:?}"
account=${AD_ACCOUNT:-Administrator}
realm=FIXTURE.TEST
dc=dc.fixture.test
[[ $EUID == 0 && $(uname -r) == *-Unraid && $(hostname -s) == member ]]
grep -Fxq 'version="7.4.1"' /etc/unraid-version
# The private /run has no udev database. Read the NVMe serial and the
# SCSI unit serial directly from the read-only sysfs mount.
[[ $(tr -d '[:space:]' </sys/block/nvme0n1/device/serial) == DEVBOOT1 ]]
[[ $(tail -c +5 /sys/block/sda/device/vpd_pg80 | tr -d '[:space:]') == DEVDATA1 ]]
[[ -x $TEST_AGENT && -x $TEST_CLI && -d $AD_PRIVATE && -f $AD_PASSWORD_FILE && ! -L $AD_PASSWORD_FILE ]]
[[ $account =~ ^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,39}$ ]]
[[ $(stat -c %a "$AD_PASSWORD_FILE") == 600 || $(stat -c %a "$AD_PASSWORD_FILE") == 400 ]]
[[ -s $AD_PASSWORD_FILE && $(wc -l <"$AD_PASSWORD_FILE") == 0 ]]
for path in /boot/config /var/lib/samba /var/local/emhttp /run; do
    # The 7.4.1 findmnt lists shadowed mounts too (notably the original /boot).
    # Verify both the filesystem reached by path lookup and the top mount.
    [[ $(stat -f -c %T "$path") == tmpfs ]]
    case "$path" in /boot/*) target=/boot ;; /var/*) target=/var ;; /run) target=/run ;; esac
    [[ $(findmnt -n -r -o TARGET,PROPAGATION,FSTYPE --target "$path" | tail -n 1) == "$target private tmpfs" ]]
done
ip -j link show | jq -e 'map(select((.flags // []) | index("UP"))) | length==1 and .[0].ifname=="lo"' >/dev/null
for family in -4 -6; do [[ -z $(ip "$family" route show default) ]]; done
getent ahostsv4 "$dc" | awk '$1!="192.0.2.2"{bad=1} {n++} END{exit !(n && !bad)}'
if [[ -n ${AD_DC_ROOT:-} ]]; then
    [[ $AD_DC_ROOT = /* && $AD_DC_ROOT != / && -x $AD_DC_ROOT/usr/bin/samba-tool ]]
fi

work=$(mktemp -d "$AD_PRIVATE/ad-client.XXXXXXXX")
pid=
diagnose_failure() {
    local symbol
    local -a logs=()
    case "$stage" in
        samba-discovery) logs=("$work/info" "$work/net.err") ;;
        *directory|initial-state) logs=("$work/directory.err" "$work/trust.err") ;;
        *trust) logs=("$work/trust.err" "$work/trust") ;;
        network.smb.ad.join|network.smb.ad.leave)
            # Native commands keep their output private. Repeat only the sealed
            # lookup of this fixture's machine object to classify a failed run.
            { cat -- "$AD_PASSWORD_FILE"; printf '\n'; } |
                timeout 8 env -i HOME=/root LC_ALL=C PATH=/usr/local/sbin:/usr/sbin:/usr/bin:/sbin:/bin PASSWD_FD=0 \
                /usr/bin/net ads search '(&(objectClass=computer)(sAMAccountName=MEMBER$))' sAMAccountName \
                -S "$dc" -U "$account@$realm" --use-kerberos=required --client-protection=encrypt \
                >"$work/diagnostic" 2>"$work/diagnostic.err"
            if (($? == 0)); then
                if grep -Eq '^Got 0 replies$' "$work/diagnostic"; then echo 'AD lookup: machine absent'
                elif grep -Eiq '^sAMAccountName:[[:space:]]*MEMBER\$$' "$work/diagnostic"; then echo 'AD lookup: machine present'
                else echo 'AD lookup: unexpected response format'
                fi
            else echo 'AD lookup: command failed'
            fi
            logs=("$work/diagnostic" "$work/diagnostic.err")
            ;;
    esac
    for symbol in NT_STATUS_LOGON_FAILURE NT_STATUS_ACCESS_DENIED NT_STATUS_NO_LOGON_SERVERS \
            NT_STATUS_NO_TRUST_SAM_ACCOUNT NT_STATUS_TRUSTED_RELATIONSHIP_FAILURE NT_STATUS_IO_TIMEOUT \
            NT_STATUS_INVALID_PARAMETER NT_STATUS_DOMAIN_CONTROLLER_NOT_FOUND WERR_ACCESS_DENIED \
            WERR_NO_SUCH_DOMAIN WERR_INVALID_PARAMETER WERR_BAD_NETPATH; do
        if ((${#logs[@]})) && grep -Fq "$symbol" "${logs[@]}" 2>/dev/null; then printf 'AD status: %s\n' "$symbol"; fi
    done
    if ((${#logs[@]})); then
        if grep -Eiq 'cannot find KDC|cannot contact any KDC|unable to reach any KDC' "${logs[@]}" 2>/dev/null; then echo 'AD category: KDC unavailable'; fi
        if grep -Eiq 'clock skew too great' "${logs[@]}" 2>/dev/null; then echo 'AD category: time skew'; fi
        if grep -Eiq 'preauthentication failed|pre-authentication failed|password incorrect' "${logs[@]}" 2>/dev/null; then echo 'AD category: authentication failed'; fi
    fi
    if [[ -s $work/cli.err ]]; then
        awk '/^agent returned HTTP [1-5][0-9][0-9]$/ {print "AD CLI HTTP " $4}' "$work/cli.err"
    fi
    if [[ -s $work/receipt ]]; then
        jq -r '((.code // empty) | ascii_upcase | select(IN("CAPABILITY_UNAVAILABLE","UNAUTHORIZED","FORBIDDEN","INVALID_INPUT","PREFLIGHT_FAILED","TARGET_UNAVAILABLE","ACTION_UNAVAILABLE")) | "AD CLI code " + .),
            ((.status // empty) | select(IN("failed","denied","unknown","pending","succeeded")) | "AD run status " + .)' "$work/receipt" 2>/dev/null
    fi
}
cleanup() {
    local rc=$?
    trap - EXIT ERR
    set +e
    if ((rc != 0)); then diagnose_failure >&2; fi
    if [[ -n $pid ]]; then kill "$pid" 2>/dev/null; wait "$pid" 2>/dev/null; fi
    rm -rf -- "$work"
    exit "$rc"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
unset HTTP_PROXY HTTPS_PROXY ALL_PROXY http_proxy https_proxy all_proxy PASSWD PASSWD_FD PASSWD_FILE
export NO_PROXY=127.0.0.1 no_proxy=127.0.0.1
endpoint=https://127.0.0.1:19447
admin() { "$TEST_AGENT" --state-dir "$work/state" "$@"; }
cli() {
    local token=$1
    shift
    "$TEST_CLI" --json --server "$endpoint" --token-file "$work/$token.token" "$@"
}

stage=samba-discovery
/usr/bin/net ads info >"$work/info" 2>"$work/net.err"
awk -F ': *' 'tolower($1)=="ldap server name" && tolower($2)=="dc.fixture.test"{dc=1}
    tolower($1)=="realm" && toupper($2)=="FIXTURE.TEST"{realm=1} END{exit !(dc&&realm)}' "$work/info"

# When the harness provides its chroot, observe the machine object directly
# in the fixture controller's directory using its own Samba installation.
# Otherwise query the same controller explicitly with sealed Kerberos LDAP.
directory_account() {
    local expected=$1
    if [[ -n ${AD_DC_ROOT:-} ]]; then
        chroot "$AD_DC_ROOT" /usr/bin/samba-tool computer list -s "${AD_DC_CONFIG:-/etc/samba/smb.conf}" \
            >"$work/directory" 2>"$work/directory.err"
        awk -v expected="$expected" 'toupper($0)~/^DC\$?$/{dc++}
            toupper($0)~/^MEMBER\$?$/{member++} END{exit !(dc==1 && member+0==expected)}' "$work/directory"
    else
        PASSWD_FD=0 /usr/bin/net ads search '(&(objectClass=computer)(sAMAccountName=MEMBER$))' sAMAccountName \
            -S "$dc" -U "$account@$realm" --use-kerberos=required --client-protection=encrypt \
            <"$AD_PASSWORD_FILE" >"$work/directory" 2>"$work/directory.err"
        awk -v expected="$expected" '/^Got [0-9]+ repl(y|ies)$/{n=$2;headers++}
            toupper($0)~/^[ \t]*SAMACCOUNTNAME:[ \t]*MEMBER\$$/{member++}
            END{exit !(headers==1 && n==expected && member+0==expected)}' "$work/directory"
    fi
}

trust() {
    local expected=$1
    shift
    if /usr/bin/net ads testjoin -S "$dc" "$@" >"$work/trust" 2>"$work/trust.err"; then
        [[ $expected = joined ]]
        grep -Fxq 'Join is OK' "$work/trust"
    else
        [[ $expected = removed ]]
    fi
}
stage=initial-state
directory_account 0
trust removed

stage=private-agent
admin token init >/dev/null
admin policy set --only-write-domain network >/dev/null
for op in join leave; do admin token issue --actions "network.smb.ad.$op" --targets host --out "$work/$op.token" >/dev/null; done
export SSL_CERT_FILE=$work/server.crt
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj '/CN=private-ad-e2e' \
    -addext 'subjectAltName=IP:127.0.0.1' -keyout "$work/server.key" -out "$SSL_CERT_FILE" >/dev/null 2>&1
"$TEST_AGENT" --state-dir "$work/state" --adapters native --listen 127.0.0.1:19447 \
    --tls-cert "$SSL_CERT_FILE" --tls-key "$work/server.key" >"$work/agent.log" 2>&1 &
pid=$!
ready=false
for ((i=0; i<30; i++)); do
    kill -0 "$pid"
    if [[ $(curl --silent --max-time 1 --cacert "$SSL_CERT_FILE" -o /dev/null -w '%{http_code}' "$endpoint/api/v2/openapi.json") = 401 ]]; then ready=true; break; fi
    sleep 1
done
[[ $ready = true ]]

for op in join leave; do
    action=network.smb.ad.$op
    if [[ $op = join ]]; then expected=joined; count=1; else expected=removed; count=0; fi
    stage=$action-credential
    cli "$op" credential put --target host --action "$action" --file "$AD_PASSWORD_FILE" >"$work/credential" 2>"$work/cli.err"
    jq -e --arg r "$realm" --arg a "$account" '{realm:$r,account:$a,credential_ref:(.ref|select(type=="string" and length>0))}' \
        "$work/credential" >"$work/input"
    stage=$action
    cli "$op" call "$action" --input-file "$work/input" --apply >"$work/receipt" 2>"$work/cli.err"
    jq -e --arg a "$action" --arg e "$expected" '.action==$a and .status=="succeeded" and .targets==["host"] and
        (.results|length)==1 and (.results[0]|.target=="host" and .status=="succeeded" and
        .evidence.ref==("ad:FIXTURE.TEST:MEMBER:"+$e) and .evidence.values.machine_account==$e and
        (.evidence.values.webui_state | IN("unverified","joined","not_joined")))' "$work/receipt" >/dev/null
    jq -ec '{action,id:(.id|select(type=="string" and test("^[0-9a-f]{64}$"))),status,targets,
        machine_account:.results[0].evidence.values.machine_account,webui_state:.results[0].evidence.values.webui_state}' "$work/receipt"
    stage=$action-directory
    directory_account "$count"
    stage=$action-trust
    trust "$expected"
    [[ -s /boot/config/secrets.tdb && -s /var/lib/samba/private/secrets.tdb ]]
    # Verify that a fresh private dir made from the agent's boot-device
    # backup reproduces this trust state. tdbbackup can rewrite a TDB's layout.
    saved=$work/private-$op
    mkdir -m 0700 "$saved"
    install -m 0600 /boot/config/secrets.tdb "$saved/secrets.tdb"
    stage=$action-restored-trust
    trust "$expected" "--option=private dir=$saved"
    rm -rf -- "$saved"
    echo "PASS $action local trust, machine object and persisted trust copy"
done
echo 'NETWORK_SMB_AD_CLIENT_ACCEPTANCE_PASS'
