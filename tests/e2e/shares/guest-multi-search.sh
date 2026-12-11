# Source from guest-stopped.sh after guest-dispatch.sh has started the native
# Nchan worker. The caller owns the loopback CLI, EXIT trap and guest guards.
[[ ${BASH_SOURCE[0]} != "$0" ]] || { echo 'source this test from the isolated guest fixture' >&2; exit 2; }
: "${boot:?}" "${fixture:?}" "${queue:?}" "${status_file:?}"
declare -F cli >/dev/null
declare -p owned_jobs >/dev/null

multi_search_receipt() {
    local action=$1 form=$2 destination=$3 request=$4
    cli call "$action" --apply --request-id "$request" --input "$form" >"$destination"
    jq -e --arg r "$request" '.request_id==$r and .status=="succeeded" and (.results|length)==1 and .results[0].status=="succeeded"' "$destination" >/dev/null
}
multi_search_lookup() {
    local destination=$1 request=$2 action=$3
    cli run lookup "$request" | jq -Se . >"$destination.lookup"
    jq -Se . "$destination" | cmp - "$destination.lookup"
    printf 'RECEIPT '
    jq -c --arg action "$action" --arg checksum "$(sha256sum "$destination.lookup" | cut -d' ' -f1)"         '{action:$action,request_id,status,lookup_sha256:$checksum,results:[.results[]|{status,ref:.evidence.ref,state:.evidence.values.state,generation:.evidence.values.generation}]}' "$destination"
}

multi_search_php_jobs() {
    php -d short_open_tag=1 -r '
      $_SERVER["DOCUMENT_ROOT"]="/usr/local/emhttp";
      $_POST=["mode"=>"jobs"];
      include "/usr/local/emhttp/plugins/dynamix/include/Control.php";
    '
}

multi_search_publish() (
    set -euo pipefail
    local index=$1 form=$2 original=$3 leaf=$4 anchor_expected=$5 request=$6
    local prefix=$7 owner_pid=$BASHPID fd= own_inode= observed= candidate= options=
    [[ ! -e $status_file && ! -L $status_file && ! -e /var/tmp/file.manager.error && ! -L /var/tmp/file.manager.error ]]
    # Nchan unlinks status on completion. Keep the exact output inode open
    # across that unlink and give every publication a different fresh inode.
    ( set -C; : > "$status_file" )
    own_inode=$(stat -c '%d:%i' "$status_file")
    trap 'if [[ -n ${fd:-} ]]; then exec {fd}<&-; fi
          if [[ -f $status_file && ! -L $status_file && $(stat -c "%d:%i" "$status_file") == "$own_inode" ]]; then rm -- "$status_file"; fi' EXIT
    exec {fd}< "$status_file"
    [[ $(stat -Lc '%d:%i' "/proc/$owner_pid/fd/$fd") == "$own_inode" ]]
    multi_search_receipt shares.jobs.start "$form" "$prefix.run" "$request"
    jq -e --arg j "$original" '.results[0].evidence | .ref==$j and .values.job==$j and .values.state=="published"' "$prefix.run" >/dev/null
    for _ in {1..400}; do
        if [[ ! -e /var/tmp/file.manager.active && ! -e /var/tmp/file.manager.pid && ! -e $status_file ]]; then
            # Reopen the pinned descriptor at offset zero on every sample.
            awk -F/ -v target="$leaf" '
                NF==7 && $1=="" && $2=="var" && $3=="tmp" && $4==".unraid-cli-search" &&
                $5 ~ /^[a-f0-9-]+$/ && $6=="root" && $7==target { print }
            ' "/proc/$owner_pid/fd/$fd" >"$prefix.matches"
            if [[ $(wc -l <"$prefix.matches") == 1 ]]; then
                IFS= read -r observed <"$prefix.matches"
                candidate=${observed%/*}
                [[ $candidate =~ ^/var/tmp/\.unraid-cli-search/[a-f0-9-]{36}/root$ ]] || exit 1
                break
            fi
        fi
        sleep .05
    done
    [[ -n $candidate && ( -z $anchor_expected || $candidate == "$anchor_expected" ) ]]
    [[ $(stat -c '%d:%i' "$candidate") == "$(stat -c '%d:%i' /boot/config)" ]]
    options=$(findmnt -n -M "$candidate" -o VFS-OPTIONS)
    [[ ,$options, == *,ro,* && ,$options, == *,nosymfollow,* ]]
    printf '%s\n' "$candidate" >"$prefix.anchor"
    multi_search_lookup "$prefix.run" "$request" shares.jobs.start
    printf 'PASS multi-search job %s source_job=%s request_id=%s worker_match=%s\n' "$index" "$original" "$request" "$observed"
)

multi_search_run() {
    local dir first second second_pattern second_leaf second_anchor first_anchor req_enqueue req_first req_second gen form
    local qpath=$queue leaf before_gen
    dir=$(mktemp -d "$fixture/multi-search.XXXXXXXX")
    [[ $(cat /proc/sys/kernel/random/boot_id) == "$boot" && -f /boot/config/share.cfg && ! -L /boot/config/share.cfg ]]
    [[ ! -e /var/tmp/file.manager.active && ! -e /var/tmp/file.manager.pid && ! -L $qpath ]]
    cli call shares.jobs.queue.get | jq -e '.items==[]' >/dev/null
    # Search two distinct, known names where possible. Minimal installations
    # can still verify two different patterns against the guaranteed file.
    second_pattern='s[h]are.cfg'; second_leaf=share.cfg
    for leaf in go ident.cfg network.cfg; do
        if [[ -f /boot/config/$leaf && ! -L /boot/config/$leaf ]]; then second_pattern=$leaf; second_leaf=$leaf; break; fi
    done
    req_enqueue=$(cat /proc/sys/kernel/random/uuid)
    req_first=$(cat /proc/sys/kernel/random/uuid)
    req_second=$(cat /proc/sys/kernel/random/uuid)
    [[ $req_first != "$req_second" && $req_enqueue != "$req_first" && $req_enqueue != "$req_second" ]]

    first=$(php -d short_open_tag=1 ./guest-queue.php "$boot" --known-search)
    [[ $first =~ ^[a-f0-9]{64}$ ]]
    owned_jobs+=("$first"); job=$first; inode=$(stat -c '%d:%i' "$qpath")
    gen=$(cli call shares.jobs.queue.get | jq -er --arg a "$first" 'select([.items[].id]==[$a])|.generation')
    form=$(jq -nc --arg g "$gen" --arg p "$second_pattern" '{generation:$g,source:"flash_config",operation:"search",pattern:$p}')
    multi_search_receipt shares.jobs.enqueue "$form" "$dir/enqueue" "$req_enqueue"
    second=$(jq -er '.results[0].evidence|select(.values.state=="queued" and .ref==.values.job)|.ref' "$dir/enqueue")
    [[ $second =~ ^[a-f0-9]{64}$ && $second != "$first" ]]
    owned_jobs+=("$second"); job=$second; inode=$(stat -c '%d:%i' "$qpath")
    multi_search_lookup "$dir/enqueue" "$req_enqueue" shares.jobs.enqueue
    gen=$(cli call shares.jobs.queue.get | jq -er --arg a "$first" --arg b "$second" 'select([.items[].id]==[$a,$b])|.generation')
    multi_search_php_jobs >"$dir/php-before"
    second_anchor=$(jq -er --arg p "$second_pattern" 'select([.[].id]==[1,2] and .[0].source=="/boot/config" and .[0].target=="share.cfg" and .[1].target==$p)|.[1].source' "$dir/php-before")
    [[ $second_anchor =~ ^/var/tmp/\.unraid-cli-search/[a-f0-9-]{36}/root$ ]]
    form=$(jq -nc --arg g "$gen" --arg j "$second" --arg p "$second_pattern" '{generation:$g,job:$j,source:"flash_config",operation:"search",pattern:$p}')
    if cli call shares.jobs.start --apply --input "$form" >"$dir/nonhead.out" 2>"$dir/nonhead.err"; then
        echo 'a non-head search was published' >&2; return 1
    fi
    grep -Eq '^agent returned HTTP (409|502)$' "$dir/nonhead.err"
    [[ ! -e /var/tmp/file.manager.active && ! -e /var/tmp/file.manager.pid ]]
    cli call shares.jobs.queue.get | jq -e --arg a "$first" --arg b "$second" --arg g "$gen" \
        '.generation==$g and [.items[].id]==[$a,$b]' >/dev/null
    form=$(jq -nc --arg g "$gen" --arg j "$first" '{generation:$g,job:$j,source:"flash_config",operation:"search",pattern:"share.cfg"}')
    multi_search_publish 1 "$form" "$first" share.cfg '' "$req_first" "$dir/first"
    before_gen=$gen
    first_anchor=$(cat "$dir/first.anchor")
    [[ $first_anchor != "$second_anchor" ]]
    # Validate the surviving native row both as PHP sees it and using its
    # original opaque ID. The second call must use the new queue generation.
    inode=$(stat -c '%d:%i' "$qpath")
    gen=$(cli call shares.jobs.queue.get | jq -er --arg a "$second" 'select(.items==[{id:$a,operation:"search"}])|.generation')
    [[ $gen != "$before_gen" ]]
    multi_search_php_jobs | jq -e --arg a "$second_anchor" --arg p "$second_pattern" \
        'length==1 and .[0].id==1 and .[0].source==$a and .[0].target==$p' >/dev/null
    php -r '$lines=file($argv[1],FILE_IGNORE_NEW_LINES); exit(count($lines)==1 && hash("sha256",ltrim($lines[0]," "))===$argv[2] ? 0 : 1);' "$qpath" "$second"
    form=$(jq -nc --arg g "$gen" --arg j "$second" --arg p "$second_pattern" '{generation:$g,job:$j,source:"flash_config",operation:"search",pattern:$p}')
    multi_search_publish 2 "$form" "$second" "$second_leaf" "$second_anchor" "$req_second" "$dir/second"
    cli call shares.jobs.queue.get | jq -e '.items==[]' >/dev/null
    cli call shares.jobs.active.get | jq -e '.values.active=="no"' >/dev/null
    for _ in {1..300}; do [[ ! -e $first_anchor && ! -e $second_anchor ]] && break; sleep .1; done
    [[ ! -e $first_anchor && ! -e $second_anchor ]]
    echo 'PASS non-head start was denied; first publication preserved the second native digest at PHP row 1; both search mounts were released'
}
multi_search_run
