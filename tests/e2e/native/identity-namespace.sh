#!/bin/bash
# Run on the disposable Unraid QEMU guest with its installed native API.
set -euo pipefail
umask 077
if [[ ${UNRAID_NATIVE_NAMESPACE_E2E:-} != 1 || $# != 4 ]]; then
  echo "usage: UNRAID_NATIVE_NAMESPACE_E2E=1 bash identity-namespace.sh onboarding|sso|subject AGENT CLI TEST" >&2
  exit 2
fi
mode=$1
case "$mode" in onboarding|sso|subject) ;; *) exit 2;; esac
test "$(id -u)" = 0
test "$(uname -m)" = x86_64
test "$(cat /sys/class/dmi/id/sys_vendor)" = QEMU
test "$(sed -n 's/^version="\([^"]*\)"$/\1/p' /etc/unraid-version)" = 7.4.1
agent=$(realpath -e -- "$2")
cli=$(realpath -e -- "$3")
suite=$(realpath -e -- "$4")
for bin in "$agent" "$cli" "$suite"; do test -f "$bin" && test -x "$bin"; done
d=$(mktemp -d /tmp/unraid-identity-namespace.XXXXXXXX)
mkdir "$d/root"
trap 'rm -rf "$d"' EXIT
cat > "$d/prepare" <<'PREP'
set -euo pipefail
umask 077
d=$1
j=$d/root
mount --make-rprivate /
mount -t tmpfs -o size=300m,nodev,nosuid tmpfs "$j"
ip link set lo up
mkdir -p "$j"/{dev,etc,proc,tmp,root,run,var,sys,boot,mnt,fixture,usr/local/bin}
ro() {
 local from=$1 path=$2
 if [[ -d "$from" ]]; then mkdir -p "$j$path"; else mkdir -p "$(dirname "$j$path")"; touch "$j$path"; fi
 mount --bind "$from" "$j$path"
 mount -o remount,ro,bind "$j$path"
}
for name in /bin /lib64 /usr/lib64 /usr/bin /usr/local/unraid-api /usr/local/bin/node /etc/unraid-version; do ro "$name" "$name"; done
for dev in null zero urandom random; do touch "$j/dev/$dev"; mount --bind "/dev/$dev" "$j/dev/$dev"; done
mount -t proc -o ro,nosuid,nodev,noexec proc "$j/proc"
ro "$3" /fixture/cli
ro "$4" /fixture/native.test
ro "$2" /fixture/agent
ro "$d/run" /fixture/run
touch "$j/fixture/isolated-identity-root"
mkdir -p "$j"/{etc/ssl,var/log,var/local/emhttp,var/tmp,boot/config/plugins/dynamix.my.servers/configs,mnt/user}
ln -s /run "$j/var/run"
ln -s /proc/self/fd "$j/dev/fd"
echo '127.0.0.1 localhost' >"$j/etc/hosts"
echo 'nameserver 127.0.0.1' >"$j/etc/resolv.conf"
echo 'hosts: files dns' >"$j/etc/nsswitch.conf"
echo 'root:x:0:0:fixture:/root:/bin/bash' >"$j/etc/passwd"
echo 'root:x:0:' >"$j/etc/group"
echo 'isolated-identity' >"$j/etc/hostname"
cat >"$j/var/local/emhttp/var.ini" <<'VARS'
version="7.4.1"
NAME="isolated-identity"
fsState="Stopped"
regCheck="ENOKEYFILE"
regTy="unregistered"
USE_SSL="no"
VARS
echo 'NAME="isolated-identity"' >"$j/boot/config/ident.cfg"
hostname isolated-identity
# This process becomes PID 1 in the new namespace. Every process visible inside
# the new procfs has the private root and no administrative capabilities.
exec env -i HOME=/root PATH=/usr/local/bin:/usr/bin:/bin:/sbin chroot "$j" /usr/bin/setpriv --bounding-set=-all --inh-caps=-all --ambient-caps=-all --no-new-privs /bin/bash /fixture/run "$5"
PREP
cat > "$d/run" <<'INNER'
set -euo pipefail
umask 077
test "$(stat -f -c %T /)" = tmpfs
test "$(stat -f -c %T /root)" = tmpfs
test ! -S /var/run/unraid-api.sock
test "$(ls /sys | wc -l)" -eq 0
test "$(hostname)" = isolated-identity
test -z "$(ls /root)"
test "$(awk '$1=="CapEff:"{print $2}' /proc/self/status)" = 0000000000000000
test ! -e /boot/config/plugins/dynamix.my.servers/configs/onboarding-tracker.json
export SUPPRESS_LOGS=true PATHS_LOGS_FILE=/dev/null LOG_LEVEL=FATAL NODE_ENV=production ENVIRONMENT=production
export PORT=19445
cd /usr/local/unraid-api
case "$1" in
  onboarding) grants=INFO:READ_ANY,CUSTOMIZATIONS:READ_ANY,WELCOME:UPDATE_ANY ;;
  subject) grants=INFO:READ_ANY,CONFIG:UPDATE_ANY ;;
  sso)
    grants=INFO:READ_ANY,CONFIG:UPDATE_ANY
    cat >/boot/config/plugins/dynamix.my.servers/configs/oidc.json <<'OIDC'
{"providers":[{"id":"a6-private","name":"A6 private fixture","clientId":"a6-private-client","authorizationEndpoint":"https://127.0.0.1:19446/authorize","scopes":["openid"],"authorizationRules":[{"claim":"sub","operator":"equals","value":["a6-synthetic"]}]}],"defaultAllowedOrigins":[]}
OIDC
    ;;
esac
printf 'private namespace ready\n'
# All native stdout/stderr and API key material remain private. Emit only fixed
# checkpoints when startup fails.
node dist/cli.js apikey --name 'Isolated Onboarding' --create --permissions "$grants" --json >/fixture/created 2>/dev/null || { echo "official bridge issuance unavailable"; exit 1; }
jq -Rers '[split("\n")[] | fromjson? | objects | select(.name == "Isolated Onboarding") | .key | strings | select(test("^[0-9a-f]{64}$"))] | select(length == 1) | .[0]' /fixture/created >/fixture/official || {
  echo "official bridge key response unavailable"; exit 1;
}
node dist/main.js >/dev/null 2>&1 & api=$!
trap 'kill "$api" 2>/dev/null || true' EXIT
ready=0
for i in {1..100}; do
 kill -0 "$api" || { echo 'isolated official process exited'; exit 1; }
 if curl --noproxy '*' -s -o /dev/null --connect-timeout 1 http://127.0.0.1:19445/graphql; then ready=1; break; fi
 sleep .25
done
test "$ready" = 1 || { echo 'isolated official listener unavailable'; exit 1; }
printf 'official listener ready\n'
export UNRAID_NATIVE_GRAPHQL_URL=http://127.0.0.1:19445/graphql UNRAID_NATIVE_GRAPHQL_KEY_FILE=/fixture/official
run_case(){
 local test_name=$1 match
 match=$(/fixture/native.test -test.list "^$test_name$")
 test "$match" = "$test_name" || { echo 'expected integration test unavailable'; exit 1; }
 /fixture/native.test -test.v -test.run "^$test_name$"
}
if [[ "$1" = sso ]]; then
 export UNRAID_NATIVE_A6_ISOLATED_E2E=1 UNRAID_NATIVE_A6_API_PID="$api"
 run_case TestNativeIsolatedA6OIDCRedirect
 exit
fi
cat >/fixture/cert.cnf <<'CERT'
[req]
distinguished_name=dn
[dn]
CN=localhost
[extensions]
subjectAltName=IP:127.0.0.1
basicConstraints=critical,CA:TRUE
CERT
openssl req -x509 -newkey rsa:2048 -nodes -config /fixture/cert.cnf -subj /CN=localhost -extensions extensions -keyout /fixture/tls-key -out /fixture/cert -days 1 >/dev/null 2>&1 || { echo 'private TLS setup unavailable';exit 1; }
export UNRAID_GRAPHQL_URL=http://127.0.0.1:19445/graphql UNRAID_NATIVE_GRAPHQL_URL=http://127.0.0.1:19445/graphql UNRAID_GRAPHQL_API_KEY_FILE=/fixture/official UNRAID_NATIVE_GRAPHQL_KEY_FILE=/fixture/official
export UNRAID_NATIVE_ONBOARDING_E2E=1 UNRAID_NATIVE_URL=https://127.0.0.1:19444 UNRAID_NATIVE_CLI=/fixture/cli UNRAID_NATIVE_TOKEN_FILE=/fixture/op SSL_CERT_FILE=/fixture/cert
action=identity.onboarding.complete
target=host
test_name=TestNativeIsolatedOnboarding
if [[ "$1" = subject ]]; then
  action=identity.sso.subject.allow,identity.sso.subject.revoke
  target=oidc:unraid.net,oidc_subject:fixture-private-subject,oidc_config:all
  export UNRAID_NATIVE_SSO_SUBJECT_E2E=1 UNRAID_NATIVE_A6_API_PID="$api"
  test_name=TestNativeIsolatedSSOSubjectRules
fi
/fixture/agent --state-dir /fixture/state token issue --out /fixture/op --label 'private identity fixture' --actions "$action" --targets "$target" >/dev/null
/fixture/agent --state-dir /fixture/state policy set --only-write-domain identity >/dev/null
/fixture/agent --state-dir /fixture/state --listen 127.0.0.1:19444 --tls-cert /fixture/cert --tls-key /fixture/tls-key >/dev/null 2>&1 & srv=$!
trap 'kill "$api" "$srv" 2>/dev/null || true' EXIT
ready=0
for i in {1..100}; do
 kill -0 "$srv" || { echo 'isolated Agent process exited';exit 1; }
 if [[ $(curl --noproxy '*' -s -o /dev/null --connect-timeout 1 --cacert "$SSL_CERT_FILE" -w '%{http_code}' "$UNRAID_NATIVE_URL/api/v2/info") = 401 ]];then ready=1;break;fi
 sleep .15
done
test "$ready" = 1 || { echo 'isolated Agent listener unavailable'; exit 1; }
run_case "$test_name"
INNER
unshare --mount --pid --net --ipc --uts --fork --kill-child --propagation private /bin/bash "$d/prepare" "$d" "$agent" "$cli" "$suite" "$mode"
test ! -e "$d/root/fixture"
