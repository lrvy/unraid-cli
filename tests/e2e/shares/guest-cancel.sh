#!/bin/bash
# Source after starting the native WebGUI file manager and private TLS agent.
# Requires the calling fixture's cli function, fixture, endpoint, and boot ID.
# The Perl guardian uses Linux x86-64 pidfds to address only the pinned find.
guest_cancel_probe() (
    set -euo pipefail
    umask 077
    [[ $(uname -m) == x86_64 && $endpoint == https://127.0.0.1:19446 ]] || return 1
    [[ $(cat /proc/sys/kernel/random/boot_id) == "$boot" ]] || return 1
    [[ $(lsblk -ndo SERIAL /dev/nvme0n1 | xargs) == DEVBOOT1 ]] || return 1
    [[ $(lsblk -ndo SERIAL /dev/sda | xargs) == DEVDATA1 ]] || return 1
    grep -qx 'version="7.4.1"' /etc/unraid-version || return 1
    [[ $(stat -c %a:%u "$fixture") == 700:0 ]] || return 1
    local path
    for path in /var/tmp/file.manager.{pid,active,error,status}; do [[ ! -e $path && ! -L $path ]] || return 1; done
    [[ ! -L /var/tmp/file.manager.jobs && ! -s /var/tmp/file.manager.jobs ]] || return 1
    cli call shares.jobs.active.get | jq -e '.values.active=="no"' >/dev/null || return 1
    cli call shares.jobs.queue.get | jq -e '.items==[]' >/dev/null || return 1

    local dir guardian='' guardian_done=0
    dir=$(mktemp -d /var/tmp/.unraid-cli-cancel.XXXXXXXX) || return 1
    local marker="cancel-${dir##*.}"
    local source_dir="$dir/tree"
    mkdir -m 700 "$source_dir" || return 1

    cleanup_cancel_fixture() {
        local result=$? i
        trap - EXIT INT TERM HUP
        if [[ -n $guardian && $guardian_done == 0 ]]; then
            touch "$dir/abort"
            wait "$guardian" || true
        fi
        # Only the native consumer removes its active record, PID and streams.
        # On interruption the guardian releases its exact find and it finishes
        # naturally. Avoid removing its source while the job still refers to it.
        if [[ -f "$dir/active-inode" ]]; then
            for ((i=0; i<150; i++)); do
                [[ $(stat -c '%d:%i' /var/tmp/file.manager.active 2>/dev/null || true) != $(cat "$dir/active-inode") ]] && break
                sleep .1
            done
            if (( i == 150 )); then
                echo "Native worker still owns the fixture; preserved $dir" >&2
                exit 1
            fi
        fi
        rm -rf -- "$dir"
        exit "$result"
    }
    trap cleanup_cancel_fixture EXIT
    trap 'exit 1' INT TERM HUP

    # Each directory forces a real directory traversal even on tmpfs. No
    # production path, user data, or long-lived maintenance job is required.
    perl -e 'for (1..16384) { mkdir("$ARGV[0]/d$_",0700) or die $! }' "$source_dir"
    # Run the distribution's two queued-search handlers. Both hard-code
    # /var/tmp, so give them an empty private spool. Keep their exact active
    # inode and publish it without replacing any record in the real spool.
    local real_queue=/var/tmp/file.manager.jobs queue_before=absent
    if [[ -e $real_queue ]]; then
        queue_before=$(stat -c '%d:%i:%s:%y:%z' "$real_queue") || return 1
    fi
    mkdir -m 700 "$dir/spool" || return 1
    unshare --mount --propagation private -- /bin/bash -eu -o pipefail -s -- "$dir/spool" "$source_dir" "$marker" <<'NATIVE_QUEUE' || return 1
mount --bind "$1" /var/tmp
control() {
    php -d short_open_tag=1 -r '
        $docroot="/usr/local/emhttp";
        $_SERVER["DOCUMENT_ROOT"]=$docroot;
        $_POST=["mode"=>$argv[1]];
        if ($argv[1]==="file") {
            $_POST += ["action"=>15, "title"=>"Search", "task"=>"search",
                       "source"=>rawurlencode($argv[2]), "target"=>rawurlencode($argv[3])];
        }
        require $docroot."/plugins/dynamix/include/Control.php";
    ' -- "$@"
}
[[ ! -e /var/tmp/file.manager.jobs && ! -e /var/tmp/file.manager.active ]]
control file "$2" "$3" >/dev/null
[[ $(wc -l </var/tmp/file.manager.jobs) -eq 1 ]]
jq -e --arg root "$2" --arg glob "$3" '.action==15 and .source==$root and .target==$glob and .task=="search"' /var/tmp/file.manager.jobs >/dev/null
IFS= read -r queued </var/tmp/file.manager.jobs
[[ $(control start) == 1 && ! -e /var/tmp/file.manager.jobs ]]
printf %s "$queued" | cmp - /var/tmp/file.manager.active
NATIVE_QUEUE
    if [[ $queue_before == absent ]]; then
        [[ ! -e $real_queue && ! -L $real_queue ]] || return 1
    else
        [[ $(stat -c '%d:%i:%s:%y:%z' "$real_queue") == "$queue_before" ]] || return 1
    fi
    mv -T -- "$dir/spool/file.manager.active" "$dir/record" || return 1
    stat -c '%d:%i' "$dir/record" >"$dir/active-inode"
    # Keep a second copy for identity verification with the CLI's job digest.
    cp "$dir/record" "$dir/expected"
    perl - "$dir" "$marker" <<'PERL' &
use strict;
use warnings;
use Time::HiRes qw(time sleep);
use POSIX qw(SIGSTOP SIGCONT SIGTERM);
use Fcntl qw(:DEFAULT);

my ($base,$pattern)=@ARGV;
my $active='/var/tmp/file.manager.active';
my $pidfile='/var/tmp/file.manager.pid';
my $src="$base/tree";
my $record="$base/record";
my @own=stat($record);
my $fd=-1;
my $held=0;
my $abort=0;
local $SIG{INT}=local $SIG{TERM}=local $SIG{HUP}=sub { $abort=1 };
# x86-64 Linux syscall numbers. A pidfd never refers to a reused PID.
use constant { PIDFD_OPEN=>434, PIDFD_SIGNAL=>424, RENAMEAT2=>316, AT_FDCWD=>-100, NOREPLACE=>1 };
sub send_pinned {
    my $signal=0+$_[0];
    return syscall(PIDFD_SIGNAL,$fd,$signal,0,0);
}
END { send_pinned(SIGCONT) if $held && $fd >= 0 }
sub read_file {
    my ($path)=@_;
    open(my $fh,'<',$path) or return '';
    local $/;
    return <$fh> // '';
}
sub same_record {
    my @now=lstat($active);
    return @now && $own[0]==$now[0] && $own[1]==$now[1] && -f _ &&
        read_file($active) eq read_file("$base/expected");
}
sub proc_start {
    my ($pid)=@_;
    my $stat=read_file("/proc/$pid/stat");
    return '' unless $stat =~ /\A\d+ \(find\) (.*)\z/s;
    my @rest=split ' ', $1;
    return $rest[19] // '';
}
sub wait_until {
    my ($seconds,$check)=@_;
    my $deadline=time+$seconds;
    while(time<$deadline && !$abort && !-e "$base/abort"){
        return 1 if $check->();
        sleep .001;
    }
    return 0;
}
# Probe the required kernel API before publishing any shared state.
# syscall distinguishes numeric scalars from strings. Materialize Perl's
# magical PID before passing it to the Linux ABI.
my $self_pid=0+$$;
my $probe=syscall(PIDFD_OPEN,$self_pid,0);
die "pidfds unavailable\n" if $probe<0;
POSIX::close($probe);
die "native worker busy\n" if -e $active || -l $active || -e $pidfile || -l $pidfile || -s '/var/tmp/file.manager.jobs';
syscall(RENAMEAT2, AT_FDCWD,$record, AT_FDCWD,$active,NOREPLACE)==0 or die "cannot publish fixture: $!\n";
my ($pid,$start);
wait_until(10,sub {
    return 0 unless same_record();
    my $value=read_file($pidfile);
    return 0 unless $value =~ /\A([1-9][0-9]*)\s*\z/;
    my $candidate=0+$1;
    return 0 if $candidate<2;
    my $pinned=syscall(PIDFD_OPEN,$candidate,0);
    return 0 if $pinned<0;
    my @argv=split /\0/,read_file("/proc/$candidate/cmdline");
    my $exe=readlink("/proc/$candidate/exe") // '';
    my $tick=proc_start($candidate);
    my @out=stat("/proc/$candidate/fd/1");
    my @status=lstat('/var/tmp/file.manager.status');
    if (@argv==4 && $argv[0] =~ m{\A(?:/usr/bin/|/bin/)?find\z} && $argv[1] eq $src &&
        $argv[2] eq '-iname' && $argv[3] eq $pattern && $exe =~ m{\A/(?:usr/)?bin/find\z} &&
        $tick =~ /\A\d+\z/ && @out && @status && $status[0]==$out[0] && $status[1]==$out[1] && same_record()) {
        $fd=$pinned;
        if (send_pinned(SIGSTOP)==0) {
            $held=1;
            ($pid,$start)=($candidate,$tick);
            return 1;
        }
        $fd=-1;
    }
    POSIX::close($pinned);
    return 0;
}) or die "failed to pin this fixture's native find\n";
wait_until(2,sub {
    return same_record() && proc_start($pid) eq $start && read_file("/proc/$pid/status") =~ /^State:\s+T/m;
}) or die "find stop was not observed\n";
open(my $ready,'>',"$base/held.tmp") or die $!;
print $ready "$pid $start\n"; close($ready) or die $!;
rename "$base/held.tmp","$base/held" or die $!;
wait_until(25,sub {
    return 0 unless same_record() && proc_start($pid) eq $start;
    my $status=read_file("/proc/$pid/status");
    # SIGTERM is bit 14. Inspect only its low word on 32-bit Perl builds.
    for my $mask ($status =~ /^(?:SigPnd|ShdPnd):\s*([0-9a-f]+)/mgi) {
        return 1 if hex(substr($mask,-8)) & (1 << (SIGTERM-1));
    }
    return 0;
}) or die "native cancellation signal was not observed\n";
send_pinned(SIGCONT)==0 or die "cannot resume pinned find: $!\n";
$held=0;
wait_until(4,sub { return send_pinned(0)<0 && $!{ESRCH} }) or die "pinned find did not exit\n";
PERL
    guardian=$!
    local i captured_pid ticks
    for ((i=0; i<600; i++)); do
        [[ -s "$dir/held" ]] && break
        sleep .02
    done
    [[ -s "$dir/held" ]] || return 1
    read -r captured_pid ticks <"$dir/held" || return 1
    local job input rid
    # The adapter hashes [raw active record, decimal PID, process start ticks].
    job=$(jq -cn --rawfile row "$dir/expected" --arg p "$captured_pid" --arg t "$ticks" '[$row,$p,$t]' | tr -d '\n' | sha256sum | cut -d' ' -f1)
    cli call shares.jobs.active.get | jq -e --arg j "$job" '.values=={active:"yes",operation:"search",job:$j,cancellable:"true"}' >/dev/null || return 1
    input=$(jq -cn --arg j "$job" '{job:$j}')
    cli plan shares.jobs.cancel --input "$input" >"$dir/plan" || return 1
    cli call shares.jobs.cancel --apply --plan "$(jq -er .id "$dir/plan")" --input "$input" >"$dir/run" || return 1
    wait "$guardian" || return 1
    guardian_done=1
    jq -e --arg j "$job" '.status=="succeeded" and .results[0].evidence.ref==$j and .results[0].evidence.values=={operation:"search",state:"stopped"}' "$dir/run" >/dev/null
    cli call shares.jobs.active.get | jq -e '.values.active=="no"' >/dev/null || return 1
    rid=$(jq -er .request_id "$dir/run")
    cli run lookup "$rid" | jq -S . >"$dir/lookup"
    jq -S . "$dir/run" | cmp - "$dir/lookup"
    cli call shares.jobs.cancel --apply --request-id "$rid" --input "$input" | jq -S . | cmp - "$dir/lookup"
    echo 'PASS shares.jobs.cancel observed the native search PID, pending termination, exit, stream release and original receipt'
)
guest_cancel_probe
