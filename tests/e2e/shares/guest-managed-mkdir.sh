# Sourced by guest-queued-mkdir.sh in its guarded, private namespaces.
if [[ ${BASH_SOURCE[0]} == "$0" ]]; then
    echo 'run guest-private-queue.sh --managed-mkdir' >&2
    exit 1
fi
[[ $# == 4 && $1 == inside-managed-mkdir && $$ == 1 && $EUID == 0 ]] || return 1
# Use separate operator tokens for queueing and starting so that each receipt
# belongs to the subject whose operation it describes.
enqueue=shares.jobs.enqueue
issue enqueuer "$enqueue,$create,$queue_read" "host,share:$a"
issue enqueue_readonly "$enqueue" "host,share:$a"
issue enqueue_sibling "$enqueue,$create" "host,share:$b"
stock_dequeue() {
    php -d short_open_tag=1 -r '
        $_SERVER["DOCUMENT_ROOT"]="/usr/local/emhttp";
        $_POST=["mode"=>$argv[1]];
        if ($argv[1]==="undo") $_POST["row"]=$argv[2];
        require "/usr/local/emhttp/plugins/dynamix/include/Control.php";
    ' "$@"
}
managed_enqueue() {
    local relative=$1 before_gen raw_file
    before_gen=$(as_token enqueuer call "$queue_read" | jq -er 'select(.items==[]) | .generation')
    enqueue_form=$(jq -cn --arg share "$a" --arg path "$relative" --arg gen "$before_gen" '{operation:"mkdir",share:$share,path:$path,generation:$gen}')
    denied 403 as_token enqueue_readonly plan "$enqueue" --input "$enqueue_form"
    denied 403 as_token enqueue_sibling plan "$enqueue" --input "$enqueue_form"
    ep=$(as_token enqueuer plan "$enqueue" --input "$enqueue_form" | jq -er .id)
    ek=$(cat /proc/sys/kernel/random/uuid)
    as_token enqueuer call "$enqueue" --apply --plan "$ep" --request-id "$ek" --input "$enqueue_form" >"$fixture/enq.json"
    eid=$(jq -er 'select(.status=="succeeded") | .results[0].evidence | select(.values.state=="queued" and .values.job==.ref) | .ref' "$fixture/enq.json")
    enq_generation=$(as_token enqueuer call "$queue_read" | jq -er --arg j "$eid" 'select(.items==[{operation:"mkdir",id:$j}])|.generation')
    jq -e --arg g "$enq_generation" 'all(.results[];.status=="succeeded" and .evidence.values.generation==$g)' "$fixture/enq.json" >/dev/null
    [[ ! -e /mnt/cache/$a/$relative && ! -L /mnt/cache/$a/$relative && ! -e /mnt/cache/$b/$relative ]]
    anchor=$(php -r '
      $raw=file_get_contents($argv[1]); $r=json_decode($raw,true,32,JSON_THROW_ON_ERROR);
      if (!str_ends_with($raw,"\n") || hash("sha256",substr($raw,0,-1))!==$argv[2] ||
          $r["action"]!==0 || $r["target"]!=="new-directory" ||
          preg_match("~^/mnt/\\.unraid-cli-mkdir/[a-f0-9-]{36}/work$~D",$r["source"])!==1) exit(1);
      echo $r["source"];
    ' "$queue" "$eid")
    [[ -d $anchor && ! -L $anchor && ! -e $anchor/new-directory ]]
    raw_file=$(sha256sum "$queue")
    check_mkdir_receipt enqueuer "$enqueue" "$ep" "$ek" "$enqueue_form" "$fixture/enq.json"
    [[ $(sha256sum "$queue") == "$raw_file" ]]
}
managed_start() {
    local relative=$1 gen form sp sk
    gen=$(as_token allowed call "$queue_read" | jq -er .generation)
    form=$(jq -cn --arg share "$a" --arg path "$relative" --arg gen "$gen" --arg job "$eid" '{operation:"mkdir",share:$share,path:$path,generation:$gen,job:$job}')
    sp=$(as_token allowed plan "$start" --input "$form" | jq -er .id)
    sk=$(cat /proc/sys/kernel/random/uuid)
    as_token allowed call "$start" --apply --plan "$sp" --request-id "$sk" --input "$form" >"$fixture/managed-start.json"
    jq -e --arg job "$eid" 'select(.status=="succeeded")|all(.results[]; .evidence.ref==$job and .evidence.values.state=="created" and .evidence.values.mode=="777" and .evidence.values.uid=="99" and .evidence.values.gid=="100")' "$fixture/managed-start.json" >/dev/null
    [[ $(stat -c '%u:%g:%a' "/mnt/cache/$a/$relative") == 99:100:777 && ! -e /mnt/cache/$b/$relative ]]
    [[ $(sha256sum "/mnt/cache/$b/batch/keep") == "$sibling" && ! -s $queue && ! -e /var/tmp/file.manager.active && ! -e /var/tmp/file.manager.pid ]]
    check_mkdir_receipt allowed "$start" "$sp" "$sk" "$form" "$fixture/managed-start.json"
    jq -c --arg e "$ek" --arg j "$eid" '{scenario:"managed_queued_mkdir",enqueue_request:$e,start_request:.request_id,start_run:.id,job:$j,status}' "$fixture/managed-start.json"
}
managed_enqueue 'batch/agent start'
managed_start 'batch/agent start'
managed_enqueue 'batch/stock start'
stop_fixture_worker
queue_inode=$(stat -c '%d:%i' "$queue")
[[ $(stock_dequeue start) == 1 ]]
[[ ! -s $queue && $(stat -c '%d:%i' /var/tmp/file.manager.active) != "$queue_inode" ]]
[[ $(sha256sum /var/tmp/file.manager.active | cut -d' ' -f1) == "$eid" ]]
fixture_signal worker CONT
for _ in {1..240}; do
    if [[ ! -e /var/tmp/file.manager.active && ! -e /var/tmp/file.manager.pid && -d $anchor/new-directory ]]; then break; fi
    sleep .05
done
[[ $(stat -c '%u:%g:%a' "$anchor/new-directory") == 99:100:777 && ! -e "/mnt/cache/$a/batch/stock start" ]]
private_inode=$(stat -c '%d:%i' "$anchor/new-directory")
managed_start 'batch/stock start'
[[ $(stat -c '%d:%i' "/mnt/cache/$a/batch/stock start") == "$private_inode" ]]
echo 'PASS managed enqueue issued only one confined native row; independent authorized start finalized the Agent or WebGUI worker result and preserved sibling data'

undo=shares.jobs.undo
issue withdrawer "$undo,$create,$queue_read" "host,share:$a"
issue withdraw_no_create "$undo" "host,share:$a"
issue withdraw_other "$undo,$create" "host,share:$b"
issue withdraw_host "$undo" host

assert_retired_paths() {
    local relative=$1 id=$2 marker="/mnt/.unraid-cli-mkdir/$2"
    local stage="/mnt/cache/$a/batch/.unraid-cli-$id" claims="/var/tmp/.unraid-cli-mkdir-claims/$id"
    [[ -f $marker && ! -L $marker && $(stat -c '%u:%a:%h' "$marker") == 0:600:1 ]]
    [[ ! -e $marker/work && ! -L $marker/work && ! -e $stage && ! -L $stage && ! -e $claims && ! -L $claims ]]
    [[ ! -e /mnt/.unraid-cli-mkdir/.retire-$id && ! -L /mnt/.unraid-cli-mkdir/.retire-$id ]]
    awk -v p="$marker/work" '$5==p {found=1} END {exit found ? 1 : 0}' /proc/self/mountinfo
    [[ ! -e /mnt/cache/$a/$relative && ! -L /mnt/cache/$a/$relative && ! -e /mnt/user/$a/$relative && ! -L /mnt/user/$a/$relative ]]
    [[ ! -e /mnt/cache/$b/$relative && ! -L /mnt/cache/$b/$relative && $(sha256sum "/mnt/cache/$b/batch/keep") == "$sibling" ]]
    [[ $(find "/mnt/cache/$b/batch" -mindepth 1 -maxdepth 1 -printf '%f\n') == keep ]]
}

# cached is the exact row from the original managed enqueue. Copy only into an
# absent fixture queue, then let the unmodified Control.php perform the usual
# queue-to-active copy. The only running consumer owns the checked stock PHP script.
check_late_stock_mkdir() {
    local cached=$1 job=$2 id=$3 relative=$4 marker="/mnt/.unraid-cli-mkdir/$3" active=/var/tmp/file.manager.active
    local marker_stat marker_sha
    assert_retired_paths "$relative" "$id"
    marker_stat=$(stat -c '%d:%i:%u:%g:%a:%h' "$marker")
    marker_sha=$(sha256sum "$marker")
    [[ ! -e $queue && ! -L $queue && ! -e $active && ! -e /var/tmp/file.manager.pid ]]
    stop_fixture_worker
    (set -o noclobber; cat "$cached" >"$queue")
    [[ $(stock_dequeue start) == 1 ]]
    [[ ! -s $queue && -f $active && ! -L $active && $(sha256sum "$active" | cut -d' ' -f1) == "$job" ]]
    fixture_signal worker CONT
    for _ in {1..240}; do
        if [[ ! -e $active && ! -e /var/tmp/file.manager.pid ]]; then break; fi
        sleep .05
    done
    [[ ! -e $active && ! -e /var/tmp/file.manager.pid && ! -s $queue ]]
    fixture_signal worker CHECK
    [[ $(stat -c '%d:%i:%u:%g:%a:%h' "$marker") == "$marker_stat" && $(sha256sum "$marker") == "$marker_sha" ]]
    assert_retired_paths "$relative" "$id"
}

check_managed_undo() {
    local outcome=$1 relative="batch/withdraw $1" prefix="$fixture/withdraw-$1"
    local id survivor gen form prior_plan plan key queue_sha observed after_gen unchanged changed legacy
    managed_enqueue "$relative"
    id=${anchor%/work}
    id=${id##*/}
    [[ $id =~ ^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$ ]]
    cp -- "$queue" "$prefix.managed-row"
    jq -Se . "$fixture/enq.json" >"$prefix.enqueued.json"
    # The unrelated search is a genuine stock job belonging to this fixture.
    # Only its queue membership and bytes are inspected while testing withdrawal.
    php -d short_open_tag=1 -r '
        $_SERVER["DOCUMENT_ROOT"]="/usr/local/emhttp";
        $_POST=["mode"=>"file","action"=>"15","source"=>$argv[1],"target"=>"withdraw-fixture*.txt","title"=>"Search","task"=>"Search"];
        require "/usr/local/emhttp/plugins/dynamix/include/Control.php";
    ' "/mnt/user/$b/batch"
    [[ $(wc -l <"$queue") == 2 ]]
    tail -n 1 "$queue" >"$prefix.survivor-row"
    survivor=$(php -r '
        $b=file_get_contents($argv[1]); $r=json_decode($b,true,32,JSON_THROW_ON_ERROR);
        if (!str_ends_with($b,"\n") || $r["action"]!==15 || $r["source"]!==$argv[2]) exit(1);
        echo hash("sha256",substr($b,0,-1));
    ' "$prefix.survivor-row" "/mnt/user/$b/batch")
    gen=$(as_token withdrawer call "$queue_read" | jq -er --arg j "$eid" --arg s "$survivor" \
        'select(.items==[{operation:"mkdir",id:$j},{operation:"search",id:$s}])|.generation')
    form=$(jq -cn --arg p "$relative" --arg s "$a" --arg j "$eid" --arg g "$gen" \
        '{operation:"mkdir",share:$s,path:$p,job:$j,generation:$g,confirm:true}')
    queue_sha=$(sha256sum "$queue")
    denied 403 as_token withdraw_no_create plan "$undo" --input "$form"
    denied 403 as_token withdraw_other plan "$undo" --input "$form"
    legacy=$(jq -c '{job,generation,confirm}' <<<"$form")
    denied 502 as_token withdraw_host plan "$undo" --input "$legacy"
    changed=$(jq -c '.path="batch/wrong destination"' <<<"$form")
    denied 502 as_token withdrawer plan "$undo" --input "$changed"
    prior_plan=$(as_token withdrawer plan "$undo" --input "$form" | jq -er --arg s "share:$a" 'select(.targets==["host",$s])|.id')
    denied 403 as_token withdraw_no_create call "$undo" --apply --plan "$prior_plan" --input "$form"
    [[ $(sha256sum "$queue") == "$queue_sha" && -d $anchor && ! -e $anchor/new-directory && ! -e /mnt/cache/$a/$relative ]]

    if [[ $outcome == abandoned ]]; then
        # Control.php removes row one before the Agent, leaving exactly the
        # original second line. A plan tied to that old queue is now stale.
        [[ $(stock_dequeue undo 1) == 2 ]]
        cmp -- "$queue" "$prefix.survivor-row"
        unchanged=$(sha256sum "$queue")
        denied 409 as_token withdrawer call "$undo" --apply --plan "$prior_plan" --input "$form"
        [[ $(sha256sum "$queue") == "$unchanged" && -d $anchor && ! -e $anchor/new-directory ]]
        observed=$(as_token withdrawer call "$queue_read" | jq -er --arg s "$survivor" --arg g "$gen" \
            'select(.items==[{operation:"search",id:$s}] and .generation!=$g)|.generation')
        form=$(jq -c --arg g "$observed" '.generation=$g' <<<"$form")
        plan=$(as_token withdrawer plan "$undo" --input "$form" | jq -er .id)
    else
        [[ $outcome == canceled ]]
        plan=$prior_plan
    fi
    key=$(cat /proc/sys/kernel/random/uuid)
    as_token withdrawer call "$undo" --apply --plan "$plan" --request-id "$key" --input "$form" >"$prefix.receipt"
    after_gen=$(as_token withdrawer call "$queue_read" | jq -er --arg s "$survivor" \
        'select(.items==[{operation:"search",id:$s}])|.generation')
    jq -e --arg state "$outcome" --arg j "$eid" --arg g "$after_gen" --arg k "$key" --arg s "share:$a" \
        '.status=="succeeded" and .request_id==$k and .targets==["host",$s] and (.results|length)==2 and
         all(.results[];.status=="succeeded" and .evidence.ref==$j and (.evidence.values|.state==$state and .job==$j and .generation==$g))' \
        "$prefix.receipt" >/dev/null
    if [[ $outcome == abandoned ]]; then
        [[ $after_gen == "$observed" && $(sha256sum "$queue") == "$unchanged" ]]
    else
        [[ $after_gen != "$gen" ]]
    fi
    # A middle-row removal can pad the surviving JSON line on its left; the
    # survivor's complete record and terminating LF must otherwise be identical.
    php -r 'exit(ltrim(file_get_contents($argv[1])," ")===file_get_contents($argv[2]) ? 0 : 1);' "$queue" "$prefix.survivor-row"
    assert_retired_paths "$relative" "$id"
    queue_sha=$(sha256sum "$queue")
    check_mkdir_receipt withdrawer "$undo" "$plan" "$key" "$form" "$prefix.receipt"
    check_mkdir_receipt enqueuer "$enqueue" "$ep" "$ek" "$enqueue_form" "$prefix.enqueued.json"
    [[ $(sha256sum "$queue") == "$queue_sha" && ! -e /var/tmp/file.manager.active && ! -e /var/tmp/file.manager.pid ]]
    # Remove only the known synthetic search after all survivor assertions.
    [[ $(stock_dequeue undo 1) == 1 && ! -e $queue && ! -L $queue ]]
    if [[ $outcome == canceled ]]; then check_late_stock_mkdir "$prefix.managed-row" "$eid" "$id" "$relative"; fi
    check_mkdir_receipt withdrawer "$undo" "$plan" "$key" "$form" "$prefix.receipt"
    jq -c --arg e "$ek" --arg survivor "$survivor" \
        '{scenario:"managed_mkdir_withdrawal",enqueue_request:$e,request:.request_id,job:.results[0].evidence.ref,state:.results[0].evidence.values.state,preserved_job:$survivor}' "$prefix.receipt"
}

check_managed_undo canceled
check_managed_undo abandoned
echo 'PASS scoped mkdir withdrawal canceled the native row or retired the externally withdrawn job; both receipts, sibling search and share data were preserved, and the late stock command could not recreate its target'
