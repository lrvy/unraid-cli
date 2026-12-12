package adapters

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/lrvy/unraid-cli/internal/disk"
)

const osRefreshAction = "software.os_update.refresh"

// ErrOSRefreshFailed means the native checker produced a fresh error report,
// which has replaced the previous report and has been independently read back.
var ErrOSRefreshFailed = errors.New("publisher release check failed")

// The stock helper includes the request URL in a logger command on transport
// errors. Allow just its fixed category lookup to spawn a process. This keeps
// its query parameters out of syslog, child command lines and agent output.
// json=true returns before the native notification and ignored-release hooks.
const osRefreshPHP = `
function exec($command, &$output=null, &$result=null) {
    $result=0;
    if (str_starts_with($command,'logger -t ')) return '';
    $manager='/usr/local/emhttp/plugins/dynamix.plugin.manager/scripts/plugin';
    $plugin='/usr/local/emhttp/plugins/unRAIDServer/unRAIDServer.plg';
    if ($command!==$manager.' '.escapeshellarg('category').' '.escapeshellarg($plugin)) exit(1);
    $p=proc_open([$manager,'category',$plugin],[0=>['file','/dev/null','r'],1=>['pipe','w'],2=>['file','/dev/null','w']],$pipes);
    if (!is_resource($p)) exit(1);
    $branch=trim(stream_get_contents($pipes[1],64)); fclose($pipes[1]);
    $result=proc_close($p); $output=[$branch]; return $branch;
}
$_GET=['json'=>true]; $_POST=[]; $_SERVER['REQUEST_METHOD']='GET';
$docroot='/usr/local/emhttp';
ob_start(static fn($buffer)=>'');
$destination=$argv[1];
register_shutdown_function(static function() use ($destination) {
    $raw=@file_get_contents('/tmp/unraidcheck/result.json',false,null,0,8388609);
    if ($raw===false || strlen($raw)>8388608) return;
    $r=json_decode($raw,true);
    if (!is_array($r) || !is_array($r['params']??null)) return;
    // Preserve the publisher's WebGUI fields in its native cache. Debug or
    // licensing parameters, upstream error text and other fields stay private.
    $public=array_intersect_key($r,array_flip(['version','name','date','date0','sha256','isNewer','isEligible','changelog','changelogPretty']));
    if (array_key_exists('error',$r)) $public=['error'=>'Release check failed'];
    $public['params']=array_intersect_key($r['params'],array_flip(['current_version','branch']));
    file_put_contents($destination,json_encode($public,JSON_THROW_ON_ERROR|JSON_UNESCAPED_SLASHES));
});
require $docroot.'/plugins/dynamix.plugin.manager/include/UnraidCheck.php';
(new UnraidOsCheck())->checkForUpdate();`

const osRefreshRun = `set -eu
umask 077
/sbin/mount -t tmpfs -o mode=0700,nodev,nosuid,noexec tmpfs /tmp/unraidcheck
exec /usr/bin/php -d short_open_tag=1 -d display_errors=0 -d log_errors=0 -d disable_functions=exec -r "$1" -- "$2"`

func (n NativeSoftware) OSRefreshVersion(_ context.Context) (string, error) {
	boot, installed, err := n.osBoot()
	if err != nil {
		return "", err
	}
	current, branch, err := n.guiReleaseIdentity(installed)
	if err != nil {
		return "", err
	}
	dir := n.path("/tmp")
	st, err := os.Lstat(dir)
	if err != nil || !st.IsDir() || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) ||
		st.Mode().Perm()&0022 != 0 && st.Mode()&os.ModeSticky == 0 {
		return "", errTarget
	}
	cache := n.path(guiReleaseCache)
	marker := "absent"
	if _, err = os.Lstat(filepath.Dir(cache)); !errors.Is(err, fs.ErrNotExist) {
		if err != nil || protectedPluginCache(cache) != nil {
			return "", errTarget
		}
		if st, err := os.Lstat(cache); err == nil {
			owner := st.Sys().(*syscall.Stat_t)
			marker = fmt.Sprintf("%d/%d/%d/%d/%d", owner.Dev, owner.Ino, st.Size(), st.ModTime().UnixNano(), st.Mode())
		} else if !errors.Is(err, fs.ErrNotExist) {
			return "", errTarget
		}
	}
	// Plan generations never include private query parameters from the cache.
	return hash(strings.Join([]string{boot, installed, current, branch, marker}, "\x00")), nil
}

func (n NativeSoftware) RefreshOS(ctx context.Context, expected string) (Reference, error) {
	if err := authorize(ctx, osRefreshAction, "host"); err != nil {
		return Reference{}, err
	}
	version, err := n.OSRefreshVersion(ctx)
	if err != nil || expected == "" || expected != version {
		return Reference{}, ErrNotApplied
	}
	cache := n.path(guiReleaseCache)
	dir := filepath.Dir(cache)
	if err := os.Mkdir(dir, 0755); err != nil && !errors.Is(err, fs.ErrExist) {
		return Reference{}, ErrNotApplied
	}
	if err := protectedPluginCache(cache); err != nil {
		return Reference{}, ErrNotApplied
	}
	lock, err := os.Open(dir)
	if err != nil {
		return Reference{}, ErrNotApplied
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return Reference{}, ErrNotApplied
	}
	version, err = n.OSRefreshVersion(ctx)
	if err != nil || expected != version {
		return Reference{}, ErrNotApplied
	}
	stage, err := os.MkdirTemp(n.path("/tmp"), ".unraid-cli-os-refresh-")
	if err != nil {
		return Reference{}, ErrNotApplied
	}
	defer os.RemoveAll(stage)
	candidate := filepath.Join(stage, "result.json")
	if err := n.runSoftwareChange(ctx, "/usr/bin/unshare", "--mount", "--propagation", "private", "--", "/bin/sh", "-c", osRefreshRun, "unraid-os-refresh", osRefreshPHP, candidate); err != nil {
		return Reference{}, ErrNotApplied
	}
	data, err := readReleaseFile(candidate)
	if err != nil {
		return Reference{}, ErrNotApplied
	}
	_, installed, err := n.osBoot()
	if err != nil {
		return Reference{}, ErrNotApplied
	}
	values := map[string]string{"installed": installed}
	status := n.projectReleaseReport(ctx, data, values)
	if status != "failed" && status != "update_available" && status != "up_to_date" {
		return Reference{}, ErrNotApplied
	}
	// Changes to identity or to the previous GUI report invalidate the plan.
	version, err = n.OSRefreshVersion(ctx)
	if err != nil || expected != version {
		return Reference{}, ErrNotApplied
	}
	mode, uid, gid := fs.FileMode(0644), os.Geteuid(), os.Getegid()
	if st, err := os.Lstat(cache); err == nil {
		owner := st.Sys().(*syscall.Stat_t)
		mode, uid, gid = st.Mode().Perm(), int(owner.Uid), int(owner.Gid)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return Reference{}, ErrNotApplied
	}
	if err := disk.WriteOwned(cache, data, mode, uid, gid); err != nil {
		return Reference{}, errTarget
	}
	readback, err := readReleaseFile(cache)
	if err != nil || !bytes.Equal(readback, data) {
		return Reference{}, errTarget
	}
	values["report_status"] = status
	prefix := "os-release:" + values["report_current_version"] + ":"
	if status == "failed" {
		return Reference{Ref: prefix + "failed", Values: values}, ErrOSRefreshFailed
	}
	return Reference{Ref: prefix + values["report_version"], Values: values}, nil
}
