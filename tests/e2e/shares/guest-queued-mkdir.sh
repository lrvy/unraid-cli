# Sourced only by the private queue runner inside its new mount, net and PID namespaces.
set +x
set -eEuo pipefail
umask 077
trap 'echo "queued mkdir fixture failed in ${BASH_SOURCE[0]##*/} at line $LINENO" >&2' ERR
[[ $# == 4 && ( $1 == inside-mkdir || $1 == inside-managed-mkdir ) && $$ == 1 && $EUID == 0 ]]
[[ $(readlink /proc/self/ns/mnt) != "$2" && $(readlink /proc/self/ns/net) != "$3" && $(readlink /proc/self/ns/pid) != "$4" ]]
[[ $PWD == /tmp/* && $(stat -c '%a:%u' .) == 700:0 ]]
grep -qx 'version="7.4.1"' /etc/unraid-version
[[ $(stat -f -c '%T' /var/tmp) == tmpfs && ! -x /usr/local/sbin/emcmd && ! -x /usr/local/sbin/mdcmd && ! -S /run/nginx.socket ]]
for family in -4 -6; do
    ip -j "$family" route show table all | jq -e 'all(.[]; .dst != "default" and .dst != "0.0.0.0/0" and .dst != "::/0")' >/dev/null
done
mount --bind /usr/local/emhttp /usr/local/emhttp
mount -o remount,bind,ro,nosuid,nodev /usr/local/emhttp
for frozen in /boot /run /usr/local/emhttp; do
    exec {mountfd}<"$frozen"
    mountid=$(awk '/^mnt_id:/{print $2}' "/proc/$$/fdinfo/$mountfd")
    opts=$(awk -v id="$mountid" '$1==id{print $6}' /proc/self/mountinfo)
    exec {mountfd}<&-
    [[ ,$opts, == *,ro,* ]]
done
mount -t tmpfs -o mode=0755,nosuid,nodev,size=48m cli-queued-mkdir-mnt /mnt
mount -t tmpfs -o mode=0755,nosuid,nodev,size=4m cli-queued-mkdir-state /var/local/emhttp
mkdir -m 755 -- /mnt/user /mnt/cache
mount -t tmpfs -o mode=0755,nosuid,nodev,size=8m cli-queued-mkdir-user /mnt/user
mount -t tmpfs -o mode=0755,nosuid,nodev,size=32m cli-queued-mkdir-cache /mnt/cache
[[ $(findmnt -n -M /mnt/user -o FSTYPE,SOURCE | xargs) == 'tmpfs cli-queued-mkdir-user' ]]
[[ $(findmnt -n -M /mnt/cache -o FSTYPE,SOURCE | xargs) == 'tmpfs cli-queued-mkdir-cache' ]]
a=cli-e2e-acl-a
b=cli-e2e-acl-b
for id in "$a" "$b"; do
    mkdir -m 755 -- "/mnt/cache/$id" "/mnt/cache/$id/batch"
    ln -s -- "/mnt/cache/$id" "/mnt/user/$id"
    printf '[%s]\nexclusive="yes"\n' "$id" >>/var/local/emhttp/shares.ini
done
printf '[cache]\ntype="Cache"\nfsStatus="Mounted"\n' >/var/local/emhttp/disks.ini
printf 'mdState="STARTED"\nfsState="Started"\nshareUser="e"\n' >/var/local/emhttp/var.ini
printf 'unchanged fixture sibling\n' >"/mnt/cache/$b/batch/keep"
sibling=$(sha256sum "/mnt/cache/$b/batch/keep")
fixture=$(mktemp -d /var/tmp/queued-mkdir-http.XXXXXXXX)
agent=$PWD/unraid-agent-queued-mkdir
binary=$PWD/unraid-cli
endpoint=https://127.0.0.1:19446
export NO_PROXY='*' no_proxy='*' SSL_CERT_FILE="$fixture/cert"
[[ -z $(ss -H -ltn '( sport = :19446 )') ]]
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj /CN=127.0.0.1 -addext 'subjectAltName=IP:127.0.0.1' \
    -keyout "$fixture/key" -out "$fixture/cert" >/dev/null 2>&1
admin() { "$agent" --state-dir "$fixture/state" "$@"; }
issue() { admin token issue --label "$1" --out "$fixture/$1" --actions "$2" --targets "$3" >/dev/null; }
as_token() { local subject=$1; shift; "$binary" --server "$endpoint" --token-file "$fixture/$subject" "$@"; }
denied() {
    local status=$1
    shift
    if "$@" >"$fixture/denied.out" 2>"$fixture/denied.err"; then
        echo "unexpected success; expected HTTP $status" >&2
        return 1
    fi
    grep -Fx "agent returned HTTP $status" "$fixture/denied.err" >/dev/null
}
start=shares.jobs.start
create=shares.directory.create
queue_read=shares.jobs.queue.get
admin policy set --only-write-domain shares >/dev/null
issue allowed "$start,$create,$queue_read,shares.jobs.active.get,shares.files.list" "host,share:$a"
issue no_create "$start" "host,share:$a"
issue no_host "$start,$create" "share:$a"
issue wrong_share "$start,$create" "host,share:$b"
manager=/usr/local/emhttp/plugins/dynamix/nchan/file_manager
agent_pid= agent_tick= worker_pid= worker_tick=
proc_tick() { awk '{sub(/^.*\) /,""); print $20}' "/proc/$1/stat"; }
start_agent() {
    "$agent" --adapters native --state-dir "$fixture/state" --listen 127.0.0.1:19446 \
        --tls-cert "$fixture/cert" --tls-key "$fixture/key" >>"$fixture/agent.log" 2>&1 &
    agent_pid=$!
    agent_tick=$(proc_tick "$agent_pid")
}
wait_ready() {
    local i
    for i in {1..100}; do
        if as_token allowed info >"$fixture/info" 2>/dev/null && \
            jq -e --arg v "$expected" '.capabilities.keys.local.version==$v' "$fixture/info" >/dev/null; then return 0; fi
        sleep .1
    done
    return 1
}
# Pin the process before checking its parent, birth time, namespaces, executable
# inode and argv. All subsequent signals address that same kernel process.
fixture_signal() {
    local role=$1 sig=$2 pid tick exe
    case "$role" in
        agent) pid=$agent_pid; tick=$agent_tick; exe=$agent ;;
        worker) pid=$worker_pid; tick=$worker_tick; exe=/usr/bin/php ;;
        *) return 1 ;;
    esac
    [[ $pid =~ ^[0-9]+$ && $tick =~ ^[0-9]+$ && $$ == 1 ]] || return 1
    perl - "$$" "$pid" "$tick" "$exe" "$role" "$sig" "$manager" "$fixture/state" <<'PERL'
use strict;
use warnings;
use POSIX qw(SIGSTOP SIGCONT SIGTERM SIGKILL);
my ($parent,$who,$start,$exe,$role,$signal,$script,$state)=@ARGV;
my $pid=0+$who;
my $fd=syscall(434,$pid,0);                    # pidfd_open on the x86_64 guest
die "cannot pin fixture child\n" if $fd<0;
sub readfile { open my $f,"<:raw",$_[0] or die "missing child metadata\n"; local $/; return scalar <$f>; }
my $stat=readfile("/proc/$pid/stat");
$stat =~ s/^.*\) //s or die "invalid child stat\n";
my @f=split ' ',$stat;
die "unexpected process identity\n" unless $f[1] eq $parent && $f[19] eq $start && $f[0] ne "Z";
for my $ns (qw(pid mnt net)) {
    my $child=readlink("/proc/$pid/ns/$ns"); my $own=readlink("/proc/self/ns/$ns");
    die "unexpected namespace\n" unless defined($child) && defined($own) && $child eq $own;
}
my @got=stat("/proc/$pid/exe"); my @want=stat($exe);
die "unexpected executable\n" unless @got && @want && $got[0]==$want[0] && $got[1]==$want[1];
my @args=split /\0/,readfile("/proc/$pid/cmdline");
if ($role eq "worker") {
    die "unexpected worker\n" unless (@args==2 || (@args==3 && $args[1] eq "-q")) && $args[-1] eq $script;
} else {
    die "unexpected agent\n" unless @args>=5 && $args[0] eq $exe && $args[1] eq "--adapters" &&
        $args[2] eq "native" && $args[3] eq "--state-dir" && $args[4] eq $state;
}
my %signals=(CHECK=>0, STOP=>SIGSTOP, CONT=>SIGCONT, TERM=>SIGTERM, KILL=>SIGKILL);
die "invalid signal\n" unless exists $signals{$signal};
my $sig=0+$signals{$signal};
die "cannot signal fixture child\n" if syscall(424,$fd,$sig,0,0)<0;   # pidfd_send_signal
PERL
}
stop_fixture_worker() {
    fixture_signal worker STOP
    for _ in {1..50}; do
        if grep -Eq '^State:[[:space:]]+T' "/proc/$worker_pid/status"; then break; fi
        sleep .05
    done
    grep -Eq '^State:[[:space:]]+T' "/proc/$worker_pid/status"
}
shutdown_fixture() {
    local result=$?
    trap - EXIT ERR
    [[ -z $worker_pid ]] || fixture_signal worker TERM 2>/dev/null || true
    [[ -z $agent_pid ]] || fixture_signal agent TERM 2>/dev/null || true
    exit "$result" # namespace PID 1 exiting also releases stopped descendants
}
trap shutdown_fixture EXIT
expected="boot:$(tr -d '\n' </proc/sys/kernel/random/boot_id | sha256sum | cut -d' ' -f1)"
start_agent
"$manager" >"$fixture/worker.log" 2>&1 &
worker_pid=$!
worker_tick=$(proc_tick "$worker_pid")
wait_ready
fixture_signal agent CHECK
fixture_signal worker CHECK
as_token allowed call shares.jobs.active.get | jq -e '.values.active=="no"' >/dev/null
as_token allowed call "$queue_read" | jq -e '.items==[]' >/dev/null
queue=/var/tmp/file.manager.jobs
[[ ! -e "$queue" && ! -L "$queue" ]]
# Compare the saved response to independent lookup and same-key replay.
check_mkdir_receipt() {
    local subject=$1 action=$2 plan_id=$3 key=$4 input=$5 original=$6 canonical="$fixture/check-receipt.json"
    jq -Se . "$original" >"$canonical"
    as_token "$subject" run lookup "$key" | jq -Se . | cmp - "$canonical"
    as_token "$subject" call "$action" --apply --plan "$plan_id" --request-id "$key" --input "$input" | jq -Se . | cmp - "$canonical"
}

if [[ $1 == inside-managed-mkdir ]]; then
    source ./guest-managed-mkdir.sh
    return 0
fi
# The distro Control.php emits the input row, including stock default options
# and PHP slash escaping. The product alone performs the subsequent start.
stock_mkdir() {
    local leaf=$1 parent="/mnt/user/$a/batch"
    [[ ! -s $queue && ! -L $queue && ! -e /var/tmp/file.manager.active && ! -e /var/tmp/file.manager.pid ]]
    php -d short_open_tag=1 -r '
        $_SERVER["DOCUMENT_ROOT"]="/usr/local/emhttp";
        $_POST=["mode"=>"file","action"=>"0","source"=>$argv[1],"target"=>$argv[2],"title"=>"Create folder","task"=>"Create folder"];
        require "/usr/local/emhttp/plugins/dynamix/include/Control.php";
    ' "$parent" "$leaf"
    [[ -f $queue && ! -L $queue && $(wc -l <"$queue") == 1 ]]
    original_job=$(php -r '
        $b=file_get_contents($argv[1]); $j=json_decode($b,true,32,JSON_THROW_ON_ERROR);
        if ($j["action"]!==0 || $j["source"]!==$argv[2] || $j["target"]!==$argv[3] || !str_ends_with($b,"\n")) exit(1);
        echo hash("sha256",substr($b,0,-1));
    ' "$queue" "$parent" "$leaf")
    raw_sha=$(sha256sum "$queue")
    as_token allowed call "$queue_read" >"$fixture/before.json"
    generation=$(jq -er --arg j "$original_job" 'select(.items==[{id:$j,operation:"mkdir"}])|.generation' "$fixture/before.json")
    form=$(jq -cn --arg g "$generation" --arg j "$original_job" --arg s "$a" --arg path "batch/$leaf" \
        '{operation:"mkdir",share:$s,path:$path,job:$j,generation:$g}')
}
stock_mkdir "new child"
for identity in no_create wrong_share; do denied 403 as_token "$identity" plan "$start" --input "$form"; done
# Discovery hides the action from a token lacking host. Also exercise its
# direct HTTP plan endpoint to verify the same 403 at the gateway boundary.
jq -nc --argjson input "$form" --arg a "$start" '{action:$a,input:$input}' >"$fixture/denied-form"
printf 'Authorization: Bearer %s\n' "$(<"$fixture/no_host")" >"$fixture/no-host.headers"
http=$(curl -sS --noproxy '*' --cacert "$fixture/cert" -o "$fixture/direct-denial.json" -w '%{http_code}' \
    -H "@$fixture/no-host.headers" -H 'Content-Type: application/json' --data-binary "@$fixture/denied-form" "$endpoint/api/v2/workflows/shares.jobs/plans")
[[ $http == 403 ]]
rm -- "$fixture/no-host.headers"
[[ $(sha256sum "$queue") == "$raw_sha" && ! -e "/mnt/cache/$a/batch/new child" && ! -e "/mnt/cache/$b/batch/new child" ]]
as_token allowed plan "$start" --input "$form" >"$fixture/plan.json"
jq -e --arg v "$expected" --arg t "share:$a" '.backend=="local" and .native_version==$v and .targets==["host",$t] and (.versions|keys)==["host",$t]' "$fixture/plan.json" >/dev/null
# The native destination changes *after* planning. The stale request must leave
# that now-existing directory and its contents untouched and retain the raw job.
dest="/mnt/cache/$a/batch/new child"
mkdir -m 700 "$dest"
printf 'preexisting\n' >"$dest/keep"
denied 409 as_token allowed call "$start" --apply --plan "$(jq -er .id "$fixture/plan.json")" --input "$form"
[[ $(sha256sum "$queue") == "$raw_sha" && $(<"$dest/keep") == preexisting && $(stat -c '%u:%a' "$dest") == 0:700 ]]
rm -- "$dest/keep"
rmdir -- "$dest"
echo 'PASS start without create, missing host, and sibling grants returned 403; native target collision after plan returned 409 with the input row intact'
as_token allowed plan "$start" --input "$form" >"$fixture/fresh-plan.json"
plan=$(jq -er .id "$fixture/fresh-plan.json")
request=$(cat /proc/sys/kernel/random/uuid)
as_token allowed call "$start" --apply --plan "$plan" --request-id "$request" --input "$form" >"$fixture/receipt.json"
as_token allowed call "$queue_read" >"$fixture/after.json"
after=$(jq -er --arg g "$generation" 'select(.items==[] and .generation!=$g)|.generation' "$fixture/after.json")
jq -e --arg r "$request" --arg j "$original_job" --arg g "$after" --arg t "share:$a" '
    .status=="succeeded" and .request_id==$r and .targets==["host",$t] and (.results|length)>0 and
    all(.results[]; .status=="succeeded" and .evidence.ref==$j and
        (.evidence.values|.state=="created" and .job==$j and .generation==$g and .uid=="99" and .gid=="100" and .mode=="777"))
' "$fixture/receipt.json" >/dev/null
[[ -d "$dest" && ! -L "$dest" && $(stat -c '%u:%g:%a' "$dest") == 99:100:777 ]]
[[ -z $(find "$dest" -mindepth 1 -maxdepth 1 -print -quit) ]]
instance=$(stat -c '%d:%i' "$dest")
[[ $(stat -c '%d:%i' "/mnt/user/$a/batch/new child") == "$instance" ]]
as_token allowed call shares.files.list --input "$(jq -nc --arg s "$a" '{target:$s,path:"batch"}')" | jq -e '.items==["new child"]' >/dev/null
[[ $(sha256sum "/mnt/cache/$b/batch/keep") == "$sibling" && ! -e "/mnt/cache/$b/batch/new child" ]]
[[ ! -s "$queue" && ! -e /var/tmp/file.manager.active && ! -e /var/tmp/file.manager.pid ]]
as_token allowed call shares.jobs.active.get | jq -e '.values.active=="no"' >/dev/null
check_mkdir_receipt allowed "$start" "$plan" "$request" "$form" "$fixture/receipt.json"
[[ $(stat -c '%d:%i' "$dest") == "$instance" ]]
as_token allowed call "$queue_read" | jq -e --arg g "$after" '.items==[] and .generation==$g' >/dev/null
if findmnt -rn -o TARGET | awk '/^\/mnt\/\.unraid-cli-mkdir\// {seen=1} END {exit !seen}'; then echo 'queued mkdir staged mount still attached' >&2; exit 1; fi
jq -c --arg j "$original_job" --arg i "$instance" --arg g "$after" '{scenario:"stock_queued_mkdir",job:$j,request_id,run:.id,state:.results[0].evidence.values.state,uid:99,gid:100,mode:"777",inode:$i,queue_generation:$g}' "$fixture/receipt.json"
echo 'PASS original case-0 job digest, TLS plan and apply, real worker, empty native queue, directory inode and metadata, unchanged sibling, persisted lookup and same-request replay'

# Keep the worker alive with the same boot and start time across an abrupt
# gateway death. The private kernel mount and the two independent receipts
# (queue intent and HTTP run) survive the gateway process.
stock_mkdir "recovered child"
recovered="/mnt/cache/$a/batch/recovered child"
[[ ! -e $recovered && ! -L $recovered ]]
as_token allowed plan "$start" --input "$form" >"$fixture/recovery-plan.json"
recovery_plan=$(jq -er .id "$fixture/recovery-plan.json")
recovery_request=$(cat /proc/sys/kernel/random/uuid)
owner=$(jq -er .owner "$fixture/receipt.json")
recovery_run=$(jq -cnj --arg o "$owner" --arg k "$recovery_request" '[$o,$k]' | sha256sum | cut -d' ' -f1)
journal="$fixture/state/queue-mkdir-v1/$recovery_run/intent"
[[ ! -e $journal && ! -L $journal ]]

stop_fixture_worker
"$binary" --server "$endpoint" --token-file "$fixture/allowed" call "$start" --apply --plan "$recovery_plan" \
    --request-id "$recovery_request" --input "$form" >"$fixture/first-attempt.out" 2>"$fixture/first-attempt.err" &
client_pid=$!
published() {
    [[ -f $journal && ! -L $journal ]] && jq -e --arg run "$recovery_run" --arg job "$original_job" --arg share "$a" \
        '.Phase=="published" and .Run==$run and .Job==$job and .Share==$share and .Relative=="batch/recovered child"' "$journal" >/dev/null
}
for _ in {1..160}; do
    if published; then break; fi
    sleep .05
done
published
private_id=$(jq -er '.ID|select(test("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$"))' "$journal")
stage="/mnt/cache/$a/batch/.unraid-cli-$private_id"
anchor="/mnt/.unraid-cli-mkdir/$private_id/work"
leaf="$stage/new-directory"
php -r '
    $row=file_get_contents($argv[1]);
    $r=json_decode($row,true,32,JSON_THROW_ON_ERROR);
    if (!str_ends_with($row,"\n") || hash("sha256",substr($row,0,-1))!==$argv[3] ||
        $r["action"]!==0 || $r["source"]!==$argv[2] || $r["target"]!=="new-directory") exit(1);
' /var/tmp/file.manager.active "$anchor" "$(jq -er .RowHash "$journal")"
[[ ! -e $leaf && ! -e $recovered ]]
fixture_signal agent KILL
agent_status=0
wait "$agent_pid" 2>/dev/null || agent_status=$?
[[ $agent_status == 137 ]]
agent_pid=
client_status=0
wait "$client_pid" || client_status=$?
[[ $client_status == 3 && ! -s $fixture/first-attempt.out ]]
grep -Fx 'agent connection failed; check URL, TLS and connectivity' "$fixture/first-attempt.err" >/dev/null
fixture_signal worker CONT
for _ in {1..200}; do
    if [[ -d $leaf && ! -L $leaf && ! -e /var/tmp/file.manager.active && ! -e /var/tmp/file.manager.pid ]]; then break; fi
    sleep .05
done
[[ -d $leaf && ! -L $leaf && $(stat -c '%u:%g:%a' "$leaf") == 99:100:777 ]]
[[ ! -e $recovered && ! -L $recovered && ! -s $queue && ! -e /var/tmp/file.manager.active && ! -e /var/tmp/file.manager.pid ]]
[[ -z $(find "$leaf" -mindepth 1 -maxdepth 1 -print -quit) ]]
staged_inode=$(stat -c '%d:%i' "$leaf")
[[ $(stat -c '%d:%i' "$anchor/new-directory") == "$staged_inode" ]]
journal_sha=$(sha256sum "$journal")
start_agent
wait_ready
fixture_signal agent CHECK
as_token allowed run lookup "$recovery_request" >"$fixture/lost.json"
jq -e --arg run "$recovery_run" --arg job "$original_job" '
  .id==$run and .status=="unknown" and (.results|length)==2 and
  all(.results[]; .status=="unknown" and .evidence.values.operation=="mkdir" and .evidence.values.original_job==$job)
' "$fixture/lost.json" >/dev/null
[[ $(sha256sum "$journal") == "$journal_sha" && $(stat -c '%d:%i' "$leaf") == "$staged_inode" && ! -e $recovered && ! -L $recovered ]]
[[ -z $(find "$leaf" -mindepth 1 -maxdepth 1 -print -quit) && $(stat -c '%u:%g:%a' "$leaf") == 99:100:777 ]]
as_token allowed call "$start" --apply --plan "$recovery_plan" --request-id "$recovery_request" --input "$form" >"$fixture/recovered.json"
recovery_after=$(as_token allowed call "$queue_read" | jq -er 'select(.items==[])|.generation')
jq -e --arg j "$original_job" --arg r "$recovery_run" --arg k "$recovery_request" --arg g "$recovery_after" --arg t "share:$a" '
  .status=="succeeded" and .id==$r and .request_id==$k and .targets==["host",$t] and (.results|length)==2 and
  all(.results[]; .status=="succeeded" and .evidence.ref==$j and
    (.evidence.values|.original_job==$j and .job==$j and .generation==$g and .state=="created" and .mode=="777" and .uid=="99" and .gid=="100"))
' "$fixture/recovered.json" >/dev/null
jq -e '.Phase=="committed" and .Outcome=="committed"' "$journal" >/dev/null
[[ -d $recovered && ! -L $recovered && $(stat -c '%d:%i' "$recovered") == "$staged_inode" ]]
[[ $(stat -c '%d:%i' "/mnt/user/$a/batch/recovered child") == "$staged_inode" && $(stat -c '%u:%g:%a' "$recovered") == 99:100:777 ]]
[[ -z $(find "$recovered" -mindepth 1 -maxdepth 1 -print -quit) ]]
[[ ! -e $stage && ! -L $stage && ! -e /mnt/.unraid-cli-mkdir/$private_id && ! -L /mnt/.unraid-cli-mkdir/$private_id ]]
[[ ! -e /var/tmp/.unraid-cli-mkdir-claims/$private_id && ! -L /var/tmp/.unraid-cli-mkdir-claims/$private_id ]]
check_mkdir_receipt allowed "$start" "$recovery_plan" "$recovery_request" "$form" "$fixture/recovered.json"
as_token allowed call "$queue_read" | jq -e --arg g "$recovery_after" '.items==[] and .generation==$g' >/dev/null
as_token allowed call shares.jobs.active.get | jq -e '.values.active=="no"' >/dev/null
as_token allowed call shares.files.list --input "$(jq -nc --arg s "$a" '{target:$s,path:"batch"}')" | \
    jq -e '(.items|sort)==["new child","recovered child"]' >/dev/null
[[ $(stat -c '%d:%i' "$dest") == "$instance" && $(stat -c '%d:%i' "$recovered") == "$staged_inode" ]]
[[ $(sha256sum "/mnt/cache/$b/batch/keep") == "$sibling" && $(find "/mnt/cache/$b/batch" -mindepth 1 -maxdepth 1 -printf '%f\n') == keep ]]
[[ ! -s $queue && ! -e /var/tmp/file.manager.active && ! -e /var/tmp/file.manager.pid ]]
if findmnt -rn -o TARGET | awk '/^\/mnt\/\.unraid-cli-mkdir\// {seen=1} END {exit !seen}'; then echo 'recovery left a staged mount attached' >&2; exit 1; fi
jq -c --arg i "$staged_inode" '{scenario:"stock_queued_mkdir_agent_restart",job:.results[0].evidence.ref,request_id,run:.id,get_before_resume:"unknown",staged_and_published_inode:$i,state:.results[0].evidence.values.state}' "$fixture/recovered.json"
echo 'PASS published case-0 survived Agent SIGKILL; restarted GET left the staged inode untouched; authorized replay published that same inode once and cleaned the private mounts'
