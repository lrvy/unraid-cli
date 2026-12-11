package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
)

const driverIndex = "/tmp/sysdrivers.json"
const driverBuilder = "/usr/local/emhttp/plugins/dynamix/include/SysDriversInit.php"

// The stock builder opens fixed paths in /tmp as root. Before invoking it,
// reserve absent files and reject entries writable by another account.
func (n NativeHardware) driverCacheFile(path string, create bool) (os.FileInfo, error) {
	path = n.hwPath(path)
	if create {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
		if err == nil {
			if err = f.Close(); err != nil {
				return nil, err
			}
		} else if !errors.Is(err, os.ErrExist) {
			return nil, err
		}
	}
	st, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	stat, ok := st.Sys().(*syscall.Stat_t)
	if !ok || !st.Mode().IsRegular() || st.Mode().Perm()&022 != 0 || stat.Uid != uint32(os.Geteuid()) || stat.Nlink != 1 {
		return nil, errTarget
	}
	return st, nil
}
func (n NativeHardware) driverVersion() (string, error) {
	kernel, err := file(n.hwPath("/proc/sys/kernel/osrelease"))
	if err != nil || !safe(kernel) {
		return "", errTarget
	}
	var parts []string
	for _, f := range []string{"/proc/sys/kernel/random/boot_id", "/lib/modules/" + kernel + "/modules.order", "/lib/modules/" + kernel + "/modules.builtin"} {
		value, err := file(n.hwPath(f))
		if err != nil {
			return "", err
		}
		parts = append(parts, hash(value))
	}
	// Usage counters in /proc/modules move without a driver change.
	report, err := n.driverReport()
	if err != nil || !report.Available {
		return "", errTarget
	}
	rows, _ := json.Marshal(report.Items)
	parts = append(parts, hash(string(rows)))
	st, err := n.driverCacheFile(driverIndex, false)
	if err == nil {
		parts = append(parts, strconv.FormatInt(st.ModTime().UnixNano(), 10))
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	bytes, _ := json.Marshal(parts)
	return hash(string(bytes)), nil
}
func (n NativeHardware) rebuildDrivers(ctx context.Context) (map[string]any, error) {
	if _, err := n.driverVersion(); err != nil {
		return nil, errors.Join(ErrNotApplied, err)
	}
	// Use the same exclusion marker as SysDrivers.php's t1create branch.
	lock := n.hwPath("/tmp/sysdrvbuild.running")
	f, err := os.OpenFile(lock, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return nil, errors.Join(ErrNotApplied, err)
	}
	defer os.Remove(lock)
	if err = f.Close(); err != nil {
		return nil, err
	}
	for _, path := range []string{driverIndex, "/tmp/modulestoplg.json", "/tmp/sysdrivers.init"} {
		if _, err = n.driverCacheFile(path, true); err != nil {
			return nil, err
		}
	}
	before, err := n.driverCacheFile(driverIndex, false)
	if err != nil {
		return nil, err
	}
	if n.tool != nil {
		_, err = n.tool.run(ctx, driverBuilder)
	} else {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, driverBuilder)
		cmd.Dir = filepath.Dir(driverBuilder)
		cmd.Env = []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C", "HOME=/root"}
		err = cmd.Run()
	}
	if err != nil {
		return nil, err
	}
	after, err := n.driverCacheFile(driverIndex, false)
	if err != nil || after.ModTime() == before.ModTime() || after.Size() > 64<<20 {
		return nil, errors.New("driver index rebuild could not be verified")
	}
	data, err := os.ReadFile(n.hwPath(driverIndex))
	if err != nil {
		return nil, err
	}
	var modules map[string]struct {
		Name  *string `json:"modname"`
		State *string `json:"state"`
	}
	if json.Unmarshal(data, &modules) != nil || len(modules) == 0 {
		return nil, errors.New("empty or invalid driver index")
	}
	// The stock builder also passes the lsmod column heading to modinfo.
	// Its empty-key entry represents no module and has null name and state.
	if row, ok := modules[""]; ok && row.Name == nil && row.State == nil {
		delete(modules, "")
	}
	if len(modules) == 0 {
		return nil, errors.New("driver index contains no actual modules")
	}
	for k, m := range modules {
		if !safe(k) || m.Name == nil || *m.Name != k || m.State == nil || *m.State == "" {
			return nil, errors.New("invalid native driver record")
		}
	}
	return map[string]any{"module_count": len(modules), "index_digest": hash(string(data))}, nil
}
