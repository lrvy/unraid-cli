package main

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"unicode"

	"github.com/lrvy/unraid-cli/internal/disk"
)

const serviceConfigPath = "/boot/config/plugins/unraid-cli/unraid-cli.cfg"
const serviceControlPath = "/etc/rc.d/rc.unraid-cli"
const uiLockPath = "/var/run/unraid-cli-webui.lock"

var serviceKeys = []string{"SERVICE", "STATE_DIR", "LISTEN", "TLS_CERT", "TLS_KEY", "UNRAID_GRAPHQL_API_KEY_FILE"}
var configKey = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

type serviceCfg struct {
	Service  string `json:"service"`
	StateDir string `json:"state_dir"`
	Listen   string `json:"listen"`
	Cert     string `json:"tls_cert"`
	Key      string `json:"tls_key"`
	GraphKey string `json:"graphql_key_file"`
}

func (c serviceCfg) values() []string {
	return []string{c.Service, c.StateDir, c.Listen, c.Cert, c.Key, c.GraphKey}
}

func parseSetting(line string) (key, value string, err error) {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, "#") {
		return "", "", nil
	}
	key, value, ok := strings.Cut(line, "=")
	key = strings.TrimSpace(key)
	value = strings.TrimSpace(value)
	if !ok || !configKey.MatchString(key) {
		return "", "", errors.New("invalid service configuration assignment")
	}
	if strings.HasPrefix(value, "'") || strings.HasPrefix(value, "\"") {
		quote := value[0]
		end := strings.IndexByte(value[1:], quote)
		if end < 0 {
			return "", "", errors.New("unterminated service configuration value")
		}
		tail := strings.TrimSpace(value[end+2:])
		if tail != "" && !strings.HasPrefix(tail, "#") {
			return "", "", errors.New("invalid service configuration value")
		}
		value = value[1 : end+1]
	} else if idx := strings.Index(value, " #"); idx >= 0 {
		value = strings.TrimSpace(value[:idx])
	}
	if strings.IndexFunc(value, unicode.IsControl) >= 0 {
		return "", "", errors.New("invalid control character in service settings")
	}
	return key, value, nil
}
func readServiceConfig(path string) (serviceCfg, []byte, error) {
	var c serviceCfg
	b, e := os.ReadFile(path)
	if e != nil {
		return c, nil, e
	}
	def := map[string]string{"SERVICE": "enable", "STATE_DIR": "/mnt/user/appdata/unraid-cli/state", "LISTEN": "127.0.0.1:19443"}
	found := map[string]bool{}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		k, v, e := parseSetting(sc.Text())
		if e != nil {
			return c, nil, e
		}
		if k == "" {
			continue
		}
		if found[k] {
			return c, nil, errors.New("duplicate service configuration key")
		}
		found[k] = true
		def[k] = v
	}
	if e = sc.Err(); e != nil {
		return c, nil, e
	}
	c = serviceCfg{def["SERVICE"], def["STATE_DIR"], def["LISTEN"], def["TLS_CERT"], def["TLS_KEY"], def["UNRAID_GRAPHQL_API_KEY_FILE"]}
	if e = c.validate(false); e != nil {
		return c, nil, e
	}
	return c, b, nil
}

func safeCfgPath(p string) bool {
	return filepath.IsAbs(p) && filepath.Clean(p) == p && strings.IndexFunc(p, unicode.IsControl) < 0 && !strings.ContainsAny(p, "'\"$`\\") && len(p) <= 4096
}
func (c serviceCfg) validate(files bool) error {
	if c.Service != "enable" && c.Service != "disable" {
		return errors.New("invalid service setting")
	}
	if !safeCfgPath(c.StateDir) || (c.Cert == "") != (c.Key == "") {
		return errors.New("invalid state or TLS configuration")
	}
	host, port, e := net.SplitHostPort(c.Listen)
	n, e2 := strconv.Atoi(port)
	if e != nil || e2 != nil || n <= 0 || n > 65535 || strconv.Itoa(n) != port {
		return errors.New("listen must have a valid host and port")
	}
	ip := net.ParseIP(host)
	if host != "" && ip == nil && (!endpointHostname.MatchString(host) || len(host) > 253) {
		return errors.New("invalid listen hostname")
	}
	if c.Cert == "" && (ip == nil || !ip.IsLoopback()) {
		return errors.New("configure TLS for a non-loopback listener")
	}
	for _, p := range []string{c.Cert, c.Key, c.GraphKey} {
		if p != "" && !safeCfgPath(p) {
			return errors.New("use an absolute file path")
		}
	}
	if files && c.Cert != "" {
		if _, e = tls.LoadX509KeyPair(c.Cert, c.Key); e != nil {
			return errors.New("cannot load the TLS certificate and key pair")
		}
	}
	if files && c.GraphKey != "" {
		st, e := os.Stat(c.GraphKey)
		if e != nil || !st.Mode().IsRegular() || st.Size() == 0 || st.Size() > 4096 || st.Mode().Perm()&0077 != 0 {
			return errors.New("the official API key file must be private and nonempty")
		}
	}
	return nil
}

var endpointHostname = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9.-]*[A-Za-z0-9])?$`)

func renderServiceConfig(original []byte, c serviceCfg) ([]byte, error) {
	if e := c.validate(true); e != nil {
		return nil, e
	}
	values := map[string]string{}
	for i, k := range serviceKeys {
		values[k] = c.values()[i]
	}
	var out strings.Builder
	for _, line := range strings.Split(strings.TrimSuffix(string(original), "\n"), "\n") {
		key, _, e := parseSetting(line)
		if e != nil {
			return nil, e
		}
		if v, ok := values[key]; ok {
			line = fmt.Sprintf(`%s="%s"`, key, v)
			delete(values, key)
		}
		fmt.Fprintln(&out, line)
	}
	for _, k := range serviceKeys {
		if v, ok := values[k]; ok {
			fmt.Fprintf(&out, "%s=\"%s\"\n", k, v)
		}
	}
	return []byte(out.String()), nil
}

type adminRuntime struct {
	cfg, lock string
	rc        func(string) error
}

func nativeAdmin() adminRuntime {
	return adminRuntime{serviceConfigPath, uiLockPath, func(action string) error { return exec.Command(serviceControlPath, action).Run() }}
}

func (a adminRuntime) locked(fn func() error) error {
	f, e := os.OpenFile(a.lock, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if e != nil {
		return e
	}
	defer f.Close()
	if e = syscall.Flock(int(f.Fd()), syscall.LOCK_EX); e != nil {
		return e
	}
	return fn()
}
func (a adminRuntime) replaceEndpoint(old, updated serviceCfg, original []byte) error {
	out, e := renderServiceConfig(original, updated)
	if e != nil {
		return e
	}
	if old == updated {
		return nil
	}
	wasRunning := a.rc("status") == nil
	if e = disk.Write(a.cfg, out); e != nil {
		return e
	}
	if e = a.rc("restart"); e == nil {
		if updated.Service == "disable" || !wasRunning || a.rc("status") == nil {
			return nil
		}
	}
	if e = disk.Write(a.cfg, original); e != nil {
		return errors.New("failed to restore the previous service configuration")
	}
	mode := "stop"
	if wasRunning {
		mode = "restart"
	}
	if e = a.rc(mode); e != nil {
		return errors.New("restored previous settings but could not restore service state")
	}
	return errors.New("service failed to apply settings. Previous settings restored")
}
