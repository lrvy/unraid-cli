package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/lrvy/unraid-cli/internal/disk"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

var errTarget = errors.New("missing or invalid native target")
var component = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_. -]{0,127}$`)

func safe(s string) bool { return component.MatchString(s) }
func command(ctx context.Context, path string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Env = []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C", "HOME=/root"}
	cmd.WaitDelay = time.Second
	out := &capped{limit: 8 << 20}
	cmd.Stdout = out
	e := cmd.Run()
	if out.truncated {
		return "", errors.New("native output exceeds limit")
	}
	return strings.TrimSpace(out.buf.String()), e
}
func file(path string) (string, error) {
	b, e := os.ReadFile(path)
	return strings.TrimSpace(string(b)), e
}
func hash(s string) string { return disk.Hash([]byte(s)) }
func bootVersion() (string, error) {
	return file("/proc/sys/kernel/random/boot_id")
}

type nativeHost struct{}

func (nativeHost) Version(ctx context.Context, key string) (string, error) {
	if key != "host" {
		return "", errTarget
	}
	return bootVersion()
}
func listNames(dir, suffix, selector string) (List[string], error) {
	out := List[string]{[]string{}}
	entries, e := os.ReadDir(dir)
	if e != nil {
		return out, e
	}
	for _, f := range entries {
		s, ok := strings.CutSuffix(f.Name(), suffix)
		if ok && safe(s) && f.Type().IsRegular() && (selector == "" || selector == s) {
			out.Items = append(out.Items, s)
		}
	}
	if selector != "" && len(out.Items) == 0 {
		return out, errTarget
	}
	return out, nil
}
func parseINI(data string) map[string]map[string]string {
	section := ""
	result := map[string]map[string]string{"": {}}
	for _, line := range strings.Split(data, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = strings.Trim(line, "[]\"")
			result[section] = map[string]string{}
			continue
		}
		if k, v, ok := strings.Cut(line, "="); ok {
			result[section][strings.TrimSpace(k)] = strings.Trim(strings.TrimSpace(v), `"`)
		}
	}
	return result
}
func selected(m map[string]string, keys ...string) Fields {
	v := map[string]string{}
	for _, k := range keys {
		if x, ok := m[k]; ok {
			v[k] = x
		}
	}
	return Fields{v}
}

// Preserve unrelated config lines and reject ambiguous duplicates. Values are
// restricted because these native config files can also be sourced by scripts.
func patch(data []byte, changes map[string]string) ([]byte, error) {
	valid := regexp.MustCompile(`^[A-Za-z0-9_ .,/-]*$`)
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	for _, k := range slices.Sorted(maps.Keys(changes)) {
		v := changes[k]
		if !valid.MatchString(v) {
			return nil, errTarget
		}
		idx := -1
		for i, line := range lines {
			key, _, ok := strings.Cut(line, "=")
			if ok && strings.TrimSpace(key) == k {
				if idx != -1 {
					return nil, errTarget
				}
				idx = i
			}
		}
		line := fmt.Sprintf(`%s="%s"`, k, v)
		if idx < 0 {
			lines = append(lines, line)
		} else {
			lines[idx] = line
		}
	}
	return []byte(strings.Join(lines, "\n") + "\n"), nil
}
func regular(path string) ([]byte, error) {
	real, e := filepath.EvalSymlinks(path)
	if e != nil || real != path {
		return nil, errTarget
	}
	st, e := os.Lstat(path)
	if e != nil || !st.Mode().IsRegular() {
		return nil, errTarget
	}
	return os.ReadFile(path)
}
func saveConfig(path string, changes map[string]string) (Reference, error) {
	data, e := regular(path)
	if e != nil {
		return Reference{}, e
	}
	out, e := patch(data, changes)
	if e != nil {
		return Reference{}, e
	}
	if e = disk.Write(path, out); e != nil {
		return Reference{}, e
	}
	actual, e := regular(path)
	if e != nil || !bytes.Equal(actual, out) {
		return Reference{}, errTarget
	}
	return Reference{Ref: disk.Hash(actual)}, nil
}
func namesIn(data, id string) (List[string], error) {
	out := List[string]{[]string{}}
	for s := range strings.FieldsSeq(data) {
		if id == "" || s == id {
			out.Items = append(out.Items, s)
		}
	}
	if id != "" && len(out.Items) != 1 {
		return out, errTarget
	}
	return out, nil
}
func ipJSON(ctx context.Context, kind string) (List[json.RawMessage], error) {
	s, e := command(ctx, "/sbin/ip", "-j", kind)
	var out List[json.RawMessage]
	if e == nil {
		e = json.Unmarshal([]byte(s), &out.Items)
	}
	return out, e
}
func NewNative(plugins map[string]ApprovedPlugin) Adapters {
	return Adapters{
		Backend:  "native",
		Docker:   NewDocker("/var/run/docker.sock"),
		Exec:     HostExecer{},
		Storage:  NativeStorage{},
		Shares:   NativeShares{},
		VMs:      NativeVMs{},
		Network:  NativeNetwork{},
		Identity: &NativeIdentity{},
		Software: NativeSoftware{Approved: plugins},
		Hardware: NativeHardware{},
		System:   NativeSystem{Notifier: NativeNotifier{}},
	}
}

// Native tools are fixed by the adapter. Tests replace the runner, not the
// argv policy or the command on PATH.
type nativeTool func(context.Context, string, ...string) (string, error)

func (r nativeTool) run(ctx context.Context, path string, args ...string) (string, error) {
	if r == nil {
		return command(ctx, path, args...)
	}
	return r(ctx, path, args...)
}
