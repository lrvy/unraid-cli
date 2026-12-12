package adapters

import (
	"compress/gzip"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"

	"github.com/lrvy/unraid-cli/internal/catalog"
)

func (n NativeSystem) logDir(kind string) (string, error) {
	switch kind {
	case "runtime":
		return n.path("/var/log"), nil
	case "flash":
		return n.path("/boot/logs"), nil
	case "remote":
		b, e := n.getConfig("/boot/config/rsyslog.cfg")
		if e != nil {
			return "", e
		}
		cfg := parseINI(string(b))[""]
		dir := cfg["server_folder"]
		if cfg["local_server"] != "1" || dir == "" {
			return "", fs.ErrNotExist
		}
		if !catalog.SystemSettingsValid("system.syslog.settings.update", map[string]string{"server_folder": dir}) {
			return "", errTarget
		}
		st, e := os.Lstat(n.path(dir))
		if e != nil {
			return "", e
		}
		if !st.IsDir() {
			return "", errTarget
		}
		return n.path(dir), nil
	}
	return "", errTarget
}

var systemLogName = regexp.MustCompile("^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$")

func visibleLog(kind, name string) bool {
	if kind == "remote" {
		return systemLogName.MatchString(name) && strings.HasPrefix(name, "syslog-") && strings.HasSuffix(name, ".log")
	}
	if !systemLogName.MatchString(name) {
		return false
	}
	if strings.HasSuffix(name, ".gz") {
		name = strings.TrimSuffix(name, ".gz")
	}
	return strings.HasPrefix(name, "syslog") || slices.Contains([]string{"phplog", "dmesg", "debug", "messages", "secure", "cron", "maillog"}, name) || strings.HasSuffix(name, ".log")
}
func (n NativeSystem) Logs(ctx context.Context) (List[SystemLog], error) {
	out := List[SystemLog]{Items: []SystemLog{}}
	for _, kind := range []string{"runtime", "flash", "remote"} {
		dir, e := n.logDir(kind)
		if errors.Is(e, fs.ErrNotExist) {
			continue
		}
		if e != nil {
			return out, e
		}
		ds, e := os.ReadDir(dir)
		if errors.Is(e, fs.ErrNotExist) {
			continue
		}
		if e != nil {
			return out, e
		}
		for _, d := range ds {
			if ctx.Err() != nil {
				return out, ctx.Err()
			}
			if !d.Type().IsRegular() || !visibleLog(kind, d.Name()) {
				continue
			}
			st, e := d.Info()
			if e != nil {
				return out, e
			}
			out.Items = append(out.Items, SystemLog{kind + "/" + d.Name(), st.Size()})
		}
	}
	return out, nil
}
func (n NativeSystem) Log(ctx context.Context, id string) (SystemLogText, error) {
	kind, name, _ := strings.Cut(id, "/")
	dir, e := n.logDir(kind)
	if e != nil || !visibleLog(kind, name) {
		return SystemLogText{}, errTarget
	}
	path := filepath.Join(dir, name)
	st, e := os.Lstat(path)
	if e != nil || !st.Mode().IsRegular() {
		return SystemLogText{}, errTarget
	}
	f, e := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if e != nil {
		return SystemLogText{}, e
	}
	defer f.Close()
	real, e := f.Stat()
	if e != nil || !os.SameFile(real, st) {
		return SystemLogText{}, errTarget
	}
	const limit = 128 << 10
	if strings.HasSuffix(name, ".gz") {
		gz, e := gzip.NewReader(f)
		if e != nil {
			return SystemLogText{}, e
		}
		defer gz.Close()
		// Bound total decompression work as well as the returned tail.
		const maxExpanded = 32 << 20
		data, e := io.ReadAll(io.LimitReader(gz, maxExpanded+1))
		if e != nil || len(data) > maxExpanded {
			return SystemLogText{}, errTarget
		}
		start := max(0, len(data)-limit)
		return SystemLogText{id, string(data[start:]), start > 0}, ctx.Err()
	}
	off := max(int64(0), real.Size()-limit)
	b, e := io.ReadAll(io.NewSectionReader(f, off, limit))
	if e != nil {
		return SystemLogText{}, e
	}
	return SystemLogText{id, string(b), off > 0}, ctx.Err()
}
