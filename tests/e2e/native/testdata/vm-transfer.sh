# This file is sourced inside the guarded, private namespace in vm-private-libvirt.sh.
# Both ends use real TLS. The archive supplies a generated ISO-descriptor fixture.
stage=loopback-driver-transfer
dd if=/dev/zero of=origin.iso bs=2048 count=32 status=none
printf '\001CD001\001' | dd of=origin.iso bs=1 seek=32768 conv=notrunc status=none
digest=$(sha256sum origin.iso | cut -d' ' -f1)
name=virtio-win-0.0.0-3.iso
transfer=05d2a727-d32d-4ea4-aa6a-85eaea7e0630
capture=41cb646e-1d20-4d54-84e4-62b2aafcaa50
owner=64ef6a30-7f9f-4da9-8659-83bb4456806f
complete=825668e3-4f3b-4f05-af18-a6e2b2808a2e
restricted=$(admin token issue --out /tmp/vm-transfer-token --label archive --actions vm.virtio.download,vm.virtio.cancel,vm.virtio.info --targets "vm-media:$name")
transfercli(){ ./unraid-cli --json --server "$server" --token-file /tmp/vm-transfer-token "$@"; }
download=$(jq -nc --arg n "$name" --arg s "$digest" --arg id "$transfer" '{target:$n,sha256:$s,transfer_id:$id}')
cancel=$(jq -nc --arg n "$name" --arg id "$transfer" '{target:$n,transfer_id:$id}')
reset_agent(){
  kill -KILL "$agent"; wait "$agent" 2>/dev/null || true
  start_agent
}
wait_origin(){ for _ in {1..150};do if [[ -f origin-requests && $(wc -l <origin-requests) -eq $1 ]];then return 0;fi;sleep .05;done;return 1; }
until_result(){ local key=$1;local expected=$2;for _ in {1..150};do transfercli run lookup "$key" >lookup.json 2>/dev/null && jq -e --arg s "$expected" '.status==$s' lookup.json >/dev/null && return 0;sleep .1;done;return 1; }
php -d auto_prepend_file= "$binroot/vm-archive.php" "$VM_LAB_DIR" >origin-log 2>&1 & origin=$!
for _ in {1..100};do if ss -Hlnpt 'sport = :443' | grep -Fq "pid=$origin,";then break;fi;sleep .05;done
ss -Hlnpt 'sport = :443' | grep -Fq "pid=$origin,"
[[ $(curl --max-time 3 --noproxy '*' --cacert cert.pem -sS -o /dev/null -w '%{http_code}' https://fedorapeople.org/probe) == 404 ]]
# A second gateway process shares the durable request state and native ISO leases.
./unraid-agent --state-dir "$VM_LAB_DIR/state" --adapters native --listen 127.0.0.2:19452 --tls-cert cert.pem --tls-key key.pem >peer-agent.log 2>&1 & peer=$!
for _ in {1..100};do if ss -Hlnpt 'sport = :19452' | grep -Fq "pid=$peer,";then break;fi;sleep .05;done
peercli(){ ./unraid-cli --json --server https://127.0.0.2:19452 --token-file /tmp/vm-transfer-token "$@"; }
touch origin-hold
plan=$(transfercli plan vm.virtio.download --input "$download" | jq -er '.id')
transfercli call vm.virtio.download --input "$download" --apply --plan "$plan" --request-id "$capture" >first.json 2>first-error & pending=$!
wait_origin 1
peercli call vm.virtio.download --input "$download" --apply --plan "$plan" --request-id "$capture" >repeat.json 2>repeat-error
jq -e '.status=="pending" or .status=="running"' repeat.json >/dev/null
transfercli call vm.virtio.info --input "$(jq -nc --arg n "$name" '{target:$n}')" >progress.json
jq -e --arg t "$transfer" '.values.status=="downloading" and .values.transfer_id==$t' progress.json >/dev/null
if peercli call vm.virtio.download --input "$download" --apply --plan "$plan" --request-id "$owner" >conflict.json 2>conflict-error;then exit 1;fi
[[ $(wc -l <origin-requests) == 1 ]]
transfercli call vm.virtio.cancel --input "$cancel" --apply >cancel.json 2>cancel-error
jq -e '.status=="succeeded" and .results[0].evidence.values.status=="canceled"' cancel.json >/dev/null
jq -c '{action,status,targets}' cancel.json >>actions.log
wait "$pending" || true;rm origin-hold
until_result "$capture" failed
[[ ! -e /mnt/user/isos/$name && -z $(find /mnt/user/isos -type f -name '.unraid-virtio-*.part') ]]
echo 'PASS same-request replay, competing approved request rejected, one origin fetch, live progress and cancellation'
# Interrupt the HTTP caller after the origin accepts. The native writer still owns the request lease.
touch origin-hold
transfercli call vm.virtio.download --input "$download" --apply --request-id "$complete" >second.json 2>second-error & caller=$!
wait_origin 2
kill -KILL "$caller";wait "$caller" 2>/dev/null || true
rm origin-hold
until_result "$complete" succeeded
jq -c '{action,status,targets}' lookup.json >>actions.log
[[ $(sha256sum "/mnt/user/isos/$name" | cut -d' ' -f1) == "$digest" ]]
reset_agent
transfercli call vm.virtio.download --input "$download" --apply --request-id "$complete" >recovered.json 2>recovered-error
jq -e '.status=="succeeded"' recovered.json >/dev/null
if transfercli call vm.virtio.cancel --input "$cancel" --apply >late.json 2>late-error;then exit 1;fi
[[ $(wc -l <origin-requests) == 2 ]]
# Verify that a download interrupted with its Agent process is observable but
# never replayed. A newly approved transfer can retire only its old staging file.
remove_input=$(jq -nc --arg n "$name" --arg s "$digest" '{target:$n,sha256:$s,confirm:true}')
apply vm.virtio.remove "$remove_input"
crash=ef873425-5597-4adf-b878-f8bbf4043159
touch origin-hold
transfercli call vm.virtio.download --input "$download" --apply --request-id "$crash" >crash.json 2>crash-error & interrupted=$!
wait_origin 3
for _ in {1..100};do [[ -n $(find /mnt/user/isos -type f -name '.unraid-virtio-*.part') ]] && break;sleep .03;done
[[ -n $(find /mnt/user/isos -type f -name '.unraid-virtio-*.part') ]]
reset_agent;wait "$interrupted" || true;rm origin-hold
until_result "$crash" unknown
transfercli call vm.virtio.download --input "$download" --apply --request-id "$crash" >crash-replay.json 2>crash-replay-error || true
jq -e '.status=="unknown"' crash-replay.json >/dev/null
[[ $(wc -l <origin-requests) == 3 && ! -e /mnt/user/isos/$name ]]
touch origin-hold
race=8d682b66-7bd7-40aa-ad0d-e61a3816a388
transfercli call vm.virtio.download --input "$download" --apply --request-id "$race" >race.json 2>race-error & racer=$!
wait_origin 4
cancel_plan=$(peercli plan vm.virtio.cancel --input "$cancel" | jq -er '.id')
peercli call vm.virtio.cancel --input "$cancel" --apply --plan "$cancel_plan" >race-cancel.json 2>race-cancel-error & competitor=$!
rm origin-hold
wait "$competitor" || true;wait "$racer" || true
if [[ -f /mnt/user/isos/$name ]];then
  until_result "$race" succeeded
  [[ $(sha256sum "/mnt/user/isos/$name" | cut -d' ' -f1) == "$digest" ]]
  if jq -e '.status=="succeeded"' race-cancel.json >/dev/null 2>&1;then exit 1;fi
else
  until_result "$race" failed
  jq -e '.status=="succeeded"' race-cancel.json >/dev/null
fi
[[ -z $(find /mnt/user/isos -type f -name '.unraid-virtio-*.part') && $(wc -l <origin-requests) == 4 ]]
echo 'PASS interrupted Agent recovery, stale transfer cleanup and publication racing cancellation'
admin token revoke "$restricted" >/dev/null
if transfercli run lookup "$complete" >revoked.json 2>revoked-error;then exit 1;fi
kill "$peer";wait "$peer" || true
echo 'PASS lost caller, verified publication, post-restart receipt replay, late cancel refusal and revocation'
