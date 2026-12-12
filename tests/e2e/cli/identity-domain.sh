#!/bin/bash
# Identity domain acceptance: users, share access, install_key, API keys.
set -uo pipefail
S=/boot/config/plugins/unraid-cli/local-test/state
C=/boot/config/plugins/unraid-cli/local-test/cert.pem
A=/usr/local/sbin/unraid-agent
CLI=/usr/local/sbin/unraid-cli
export SSL_CERT_FILE=$C
W=$(mktemp -d)
pass=0; fail=0
P() { echo "PASS  $*"; pass=$((pass+1)); }
F() { echo "FAIL  $*"; fail=$((fail+1)); }
mdstate() { grep -o 'mdState="[^"]*"' /var/local/emhttp/var.ini; }
cli() { SSL_CERT_FILE=$C $CLI --json --server https://127.0.0.1:9443 --token-file "$W/t" "$@"; }
apply() { cli call "$1" --input "$2" --apply 2>"$W/err" | jq -e '.status=="succeeded"' >/dev/null 2>&1; }

echo "== array + probe share =="
DOMAINS="docker hardware identity network shares software storage system vm"
DARGS=(); for d in $DOMAINS; do DARGS+=(--domain "$d=read_write"); done
$A --state-dir "$S" policy set --global read_write "${DARGS[@]}" >/dev/null
ACTIONS=shares.global.settings.update,identity.users.create,identity.users.get,identity.users.update,identity.users.delete,identity.users.password.set,identity.share_access.update,identity.registration.install_key,identity.registration.status,identity.account.status,shares.create,shares.delete,storage.array.start,storage.array.stop
REC=$($A --state-dir "$S" token issue --actions "$ACTIONS" --out "$W/t")
STARTED=0
if [ "$(mdstate)" != 'mdState="STARTED"' ]; then
  apply storage.array.start '{"target":"host"}' >/dev/null
  for i in $(seq 1 30); do [ "$(mdstate)" = 'mdState="STARTED"' ] && break; sleep 2; done
  STARTED=1
fi
echo "array: $(mdstate)"
sleep 1

echo "== users =="
# Leftovers from an interrupted run would make users.create fail.
apply identity.users.delete '{"target":"clitest","confirm":true}' >/dev/null 2>&1 || true
printf 'pass-%s\n' "$(od -An -N6 -tx1 /dev/urandom | tr -d ' \n')" > "$W/pw1"; chmod 600 "$W/pw1"
REF=$($CLI --json --server https://127.0.0.1:9443 --token-file "$W/t" credential put --file "$W/pw1" --action identity.users.create --target user:clitest 2>&1 | jq -r .ref)
echo "credential ref: $REF"
apply identity.users.create "{\"target\":\"clitest\",\"credential_ref\":\"$REF\",\"description\":\"acceptance user\"}" && P "users.create" || { F "users.create"; head -c 200 "$W/err"; echo; }
cli call identity.users.get --input '{}' | jq -e '.items | index("clitest")' >/dev/null && P "users.get contains clitest" || { F "users.get"; cli call identity.users.get --input '{}' | head -c 200; echo; }
apply identity.users.update '{"target":"clitest","description":"acceptance updated"}' && P "users.update" || { F "users.update"; head -c 200 "$W/err"; echo; }
printf 'newpass-%s\n' "$(od -An -N6 -tx1 /dev/urandom | tr -d ' \n')" > "$W/pw2"; chmod 600 "$W/pw2"
REF2=$($CLI --json --server https://127.0.0.1:9443 --token-file "$W/t" credential put --file "$W/pw2" --action identity.users.password.set --target user:clitest 2>&1 | jq -r .ref)
apply identity.users.password.set "{\"target\":\"clitest\",\"credential_ref\":\"$REF2\"}" && P "users.password.set" || { F "password.set"; head -c 200 "$W/err"; echo; }

echo "== share access =="
# User shares must be enabled for the share forms to apply.
apply shares.global.settings.update '{"target":"host","user_shares":"yes"}' >/dev/null 2>&1
# emhttp reloads users.ini asynchronously after each user write; the share
# forms are only applicable once it reports Started again.
for i in 1 2 3 4 5; do
  cli call shares.create --input '{"target":"identityprobe"}' --apply > "$W/rec" 2>"$W/err"
  jq -e '.status=="succeeded"' "$W/rec" >/dev/null 2>&1 && break
  grep -q 'HTTP 502' "$W/rec" && sleep 4 || break
done
if jq -e '.status=="succeeded"' "$W/rec" >/dev/null 2>&1; then P "probe share created"; else F "probe share"; head -c 400 "$W/rec"; echo; fi
# emhttp publishes the new share to sec.ini asynchronously.
for i in 1 2 3 4; do
  apply identity.share_access.update '{"target":"clitest","shares":["identityprobe"],"access":"read"}' && break
  sleep 3
done && P "share_access.update read" || { F "share_access.read"; head -c 200 "$W/err"; echo; }
for i in 1 2 3 4; do
  apply identity.share_access.update '{"target":"clitest","shares":["identityprobe"],"access":"none"}' && break
  sleep 3
done && P "share_access.update none" || { F "share_access.none"; head -c 200 "$W/err"; echo; }
apply shares.delete '{"target":"identityprobe","confirm":true}' && P "probe share removed" || { F "probe share delete"; head -c 200 "$W/err"; echo; }

echo "== install_key (idempotent reinstall of the current trial key) =="
if [ -f /boot/config/Trial.key ]; then
  # The action carries a JSON envelope; the key bytes ride base64 inside it.
  php -r '$b=file_get_contents("/boot/config/Trial.key"); echo json_encode(["name"=>"Trial.key","contents"=>base64_encode($b)]);' > "$W/trial.json"
  chmod 600 "$W/trial.json"
  REF3=$($CLI --json --server https://127.0.0.1:9443 --token-file "$W/t" credential put --file "$W/trial.json" --action identity.registration.install_key --target host 2>&1 | jq -r .ref)
  apply identity.registration.install_key "{\"target\":\"host\",\"credential_ref\":\"$REF3\"}" && P "registration.install_key" || { F "install_key"; head -c 200 "$W/err"; echo; }
  cli call identity.registration.status --input '{"target":"host"}' | jq -e '.state=="TRIAL"' >/dev/null && P "registration still TRIAL" || F "registration state"
else
  F "Trial.key missing"
fi

echo "== cleanup =="
apply identity.users.delete '{"target":"clitest","confirm":true}' && P "users.delete" || { F "users.delete"; head -c 200 "$W/err"; echo; }
cli call identity.users.get --input '{}' | jq -e '.items | index("clitest") | not' >/dev/null 2>&1 && P "user gone" || F "user remains"
apply shares.delete '{"target":"identityprobe","confirm":true}' >/dev/null 2>&1 || true
if [ "$STARTED" = "1" ]; then
  apply storage.array.stop '{"target":"host"}' >/dev/null
  for i in $(seq 1 20); do [ "$(mdstate)" = 'mdState="STOPPED"' ] && break; sleep 2; done
fi
$A --state-dir "$S" token revoke "$REC" >/dev/null
$A --state-dir "$S" policy set --global read_only >/dev/null
for d in $DOMAINS; do $A --state-dir "$S" policy set --domain "$d=inherit" >/dev/null 2>&1 || true; done
echo "SUMMARY pass=$pass fail=$fail array=$(mdstate)"
