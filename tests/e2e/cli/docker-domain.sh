#!/bin/bash
# Docker domain acceptance: template -> create -> reads -> lifecycle -> remove.
set -uo pipefail
STATE=/boot/config/plugins/unraid-cli/local-test/state
CERT=/boot/config/plugins/unraid-cli/local-test/cert.pem
A=/usr/local/sbin/unraid-agent
CLI=/usr/local/sbin/unraid-cli
TPL_DIR=/boot/config/plugins/dockerMan/templates-user
TPL=$TPL_DIR/my-clitest.xml
APPROVED=/boot/config/plugins/unraid-cli/approved-files
W=$(mktemp -d)
pass=0; fail=0
P() { echo "PASS  $*"; pass=$((pass+1)); }
F() { echo "FAIL  $*"; fail=$((fail+1)); }

echo "== prepare template + approval =="
mkdir -p "$TPL_DIR"
cat > "$TPL" <<'XML'
<?xml version="1.0"?>
<Container version="2">
  <Name>clitest</Name>
  <Repository>nginx:alpine</Repository>
  <Network>bridge</Network>
</Container>
XML
grep -qxF "$TPL" "$APPROVED" 2>/dev/null || echo "$TPL" >> "$APPROVED"
/etc/rc.d/rc.unraid-cli restart >/dev/null 2>&1
sleep 3
/etc/rc.d/rc.unraid-cli status | tail -1
docker pull -q nginx:alpine >/dev/null 2>&1 || echo "prepull failed"
docker rmi alpine:3.19 >/dev/null 2>&1 || true

echo "== policy + token =="
$A --state-dir "$STATE" policy set --only-write-domain docker >/dev/null
ACTIONS=docker.image.pull,docker.image.list,docker.image.remove,docker.template.list,docker.container.create,docker.container.remove,docker.container.inspect,docker.container.logs.get,docker.container.size.get,docker.container.stats.get,docker.inspect.get,docker.lifecycle.start,docker.lifecycle.stop,docker.lifecycle.restart,docker.lifecycle.pause,docker.lifecycle.unpause,docker.autostart.update,docker.volume.create,docker.volume.list,docker.volume.remove,docker.network.create,docker.network.delete
REC=$($A --state-dir "$STATE" token issue --actions "$ACTIONS" --out "$W/t")
cli() { SSL_CERT_FILE=$CERT $CLI --json --server https://127.0.0.1:9443 --token-file "$W/t" "$@"; }
apply() { cli call "$1" --input "$2" --apply 2>"$W/err" | jq -e '.status=="succeeded"' >/dev/null 2>&1; }
cid() { docker ps -aq --no-trunc --filter "name=clitest" | head -1; }
state() { docker inspect -f '{{.State.Status}}' "$1" 2>/dev/null; }

echo "== pull alpine:3.19 =="
apply docker.image.pull '{"target":"alpine:3.19"}' && P "docker.image.pull" || { F "docker.image.pull"; head -c 200 "$W/err"; echo; }
docker images --format '{{.Repository}}:{{.Tag}}' | grep -q '^alpine:3.19$' && P "image present" || F "image missing"
cli call docker.image.list --input '{}' | jq -e '.items | length > 0' >/dev/null && P "docker.image.list" || F "docker.image.list"

echo "== template + create =="
cli call docker.template.list --input '{}' | jq -e '.items | index("clitest")' >/dev/null && P "docker.template.list" || F "docker.template.list"
apply docker.container.create '{"target":"clitest","start":true}' && P "docker.container.create" || { F "docker.container.create"; head -c 300 "$W/err"; echo; }
ID=$(cid); [ -n "$ID" ] && P "container created" || F "container missing"
[ "$(state "$ID")" = "running" ] && P "container running" || F "state=$(state "$ID")"

echo "== reads =="
cli call docker.inspect.get --input "{\"target\":\"$ID\"}" | jq -e '.state' >/dev/null 2>&1 && P "docker.inspect.get" || F "docker.inspect.get"
cli call docker.container.inspect --input "{\"target\":\"$ID\"}" | jq -e '.State.Status' >/dev/null 2>&1 && P "docker.container.inspect" || F "docker.container.inspect"
cli call docker.container.logs.get --input "{\"target\":\"$ID\",\"tail\":50}" | jq -e '.stdout != null' >/dev/null 2>&1 && P "docker.container.logs.get" || F "docker.container.logs.get"
cli call docker.container.size.get --input "{\"target\":\"$ID\"}" | jq -e '.root_fs_bytes' >/dev/null 2>&1 && P "docker.container.size.get" || F "docker.container.size.get"
cli call docker.container.stats.get --input "{\"target\":\"$ID\"}" | jq -e '.read_at' >/dev/null 2>&1 && P "docker.container.stats.get" || F "docker.container.stats.get"

echo "== lifecycle =="
apply docker.lifecycle.stop "{\"target\":\"$ID\"}" && P "lifecycle.stop" || F "lifecycle.stop"
sleep 2; [ "$(state "$ID")" = "exited" ] && P "stopped" || F "state=$(state "$ID")"
apply docker.lifecycle.start "{\"target\":\"$ID\"}" && P "lifecycle.start" || F "lifecycle.start"
sleep 2; [ "$(state "$ID")" = "running" ] && P "started" || F "state=$(state "$ID")"
apply docker.lifecycle.restart "{\"target\":\"$ID\"}" && P "lifecycle.restart" || F "lifecycle.restart"
sleep 2; [ "$(state "$ID")" = "running" ] && P "restarted" || F "state=$(state "$ID")"
apply docker.lifecycle.pause "{\"target\":\"$ID\"}" && P "lifecycle.pause" || F "lifecycle.pause"
sleep 2; [ "$(state "$ID")" = "paused" ] && P "paused" || F "state=$(state "$ID")"
apply docker.lifecycle.unpause "{\"target\":\"$ID\"}" && P "lifecycle.unpause" || F "lifecycle.unpause"
sleep 2; [ "$(state "$ID")" = "running" ] && P "unpaused" || F "state=$(state "$ID")"
apply docker.autostart.update "{\"target\":\"$ID\",\"enabled\":false}" && P "autostart.update" || F "autostart.update"

echo "== volume + network =="
apply docker.volume.create '{"target":"clitest-vol"}' && P "docker.volume.create" || { F "volume.create"; head -c 200 "$W/err"; echo; }
sleep 1
cli call docker.volume.list --input '{}' | jq -e '.items | map(.name) | index("clitest-vol")' >/dev/null && P "volume.list" || { F "volume.list"; cli call docker.volume.list --input '{}' | head -c 200; echo; }
apply docker.volume.remove '{"target":"clitest-vol"}' && P "volume.remove" || { F "volume.remove"; head -c 200 "$W/err"; echo; }
apply docker.network.create '{"target":"clitest-net","subnet":"172.31.250.0/24","gateway":"172.31.250.1"}' && P "network.create" || { F "network.create"; head -c 200 "$W/err"; echo; }
docker network ls --format '{{.Name}}' | grep -qx clitest-net && P "network present" || F "network missing"
apply docker.network.delete '{"target":"clitest-net"}' && P "network.delete" || { F "network.delete"; head -c 200 "$W/err"; echo; }

echo "== remove + image cleanup =="
apply docker.lifecycle.stop "{\"target\":\"$ID\"}" >/dev/null 2>&1
apply docker.container.remove "{\"target\":\"$ID\"}" && P "docker.container.remove" || { F "container.remove"; head -c 200 "$W/err"; echo; }
[ -z "$(cid)" ] && P "container gone" || F "container remains"
IMGID=$(docker inspect -f '{{.Id}}' alpine:3.19 2>/dev/null)
echo "image id: $IMGID"
apply docker.image.remove "{\"target\":\"$IMGID\"}" && P "docker.image.remove" || { F "image.remove"; head -c 200 "$W/err"; echo; }
docker images --format '{{.Repository}}:{{.Tag}}' | grep -q '^alpine:3.19$' && F "image still present" || P "image gone"

echo "== cleanup =="
if [ -f "$APPROVED" ]; then
  grep -vxF "$TPL" "$APPROVED" > "$W/appr" 2>/dev/null || true
  mv "$W/appr" "$APPROVED"
fi
rm -f "$TPL"
/etc/rc.d/rc.unraid-cli restart >/dev/null 2>&1
$A --state-dir "$STATE" token revoke "$REC" >/dev/null
$A --state-dir "$STATE" policy set --global read_only >/dev/null
echo "SUMMARY pass=$pass fail=$fail"
