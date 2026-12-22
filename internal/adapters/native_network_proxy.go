package adapters

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/lrvy/unraid-cli/internal/disk"
)

const outgoingProxyAction = "network.outgoing_proxy.update"
const outgoingProxyPath = "/boot/config/plugins/dynamix/outgoingproxy.cfg"
const proxyApplyScript = "/usr/local/emhttp/plugins/dynamix/scripts/set_proxy"
const proxyRollbackLimit = 20 * time.Second

var proxyName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 _.()-]{0,34}$`)
var proxyUser = regexp.MustCompile(`^[A-Za-z0-9_.@+-]{1,100}$`)
var proxyLabel = regexp.MustCompile(`^[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$`)

func proxyEndpoint(s string) (*url.URL, error) {
	u, e := url.Parse(s)
	if e != nil || len(s) > 100 || u.Scheme != "http" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery || strings.ContainsAny(s, "#%") {
		return nil, errTarget
	}
	host, port, e := net.SplitHostPort(u.Host)
	num, e2 := strconv.Atoi(port)
	if e != nil || e2 != nil || host == "" || num < 1 || num > 65535 || strconv.Itoa(num) != port || net.JoinHostPort(host, port) != u.Host {
		return nil, errTarget
	}
	if net.ParseIP(host) == nil {
		if len(host) > 253 {
			return nil, errTarget
		}
		for _, s := range strings.Split(host, ".") {
			if !proxyLabel.MatchString(s) {
				return nil, errTarget
			}
		}
	}
	if s != "http://"+u.Host {
		return nil, errTarget
	}
	return u, nil
}

func (n NativeNetwork) proxyConfig() ([]byte, error) {
	path := n.path(outgoingProxyPath)
	if _, e := os.Lstat(path); errors.Is(e, os.ErrNotExist) {
		return nil, nil
	}
	return regular(path)
}
func (n NativeNetwork) ProxyVersion(context.Context) (string, error) {
	b, err := n.proxyConfig()
	if err != nil {
		return "", err
	}
	parts := []string{hash(string(b))}
	for _, path := range []string{"/usr/local/emhttp/state/proxy.ini", "/etc/profile.d/proxy.sh"} {
		data, e := os.ReadFile(n.path(path))
		switch {
		case errors.Is(e, os.ErrNotExist):
			parts = append(parts, "absent")
		case e != nil:
			return "", e
		default:
			parts = append(parts, hash(string(data)))
		}
	}
	return hash(strings.Join(parts, ":")), nil
}

// The public WebUI writes a flat file. Keep raw unrelated lines (including
// untouched slots and encryption material), rejecting ambiguous duplicate keys.
func proxyConfigLines(b []byte) (map[string]string, []string, map[string]int, error) {
	values := map[string]string{}
	lines := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	if len(b) == 0 {
		lines = nil
	}
	rows := map[string]int{}
	for i, line := range lines {
		trim := strings.TrimSpace(line)
		if trim == "" || strings.HasPrefix(trim, "#") || strings.HasPrefix(trim, ";") {
			continue
		}
		k, v, ok := strings.Cut(trim, "=")
		k = strings.TrimSpace(k)
		if !ok || k == "" {
			return nil, nil, nil, errTarget
		}
		if _, exists := rows[k]; exists {
			return nil, nil, nil, errTarget
		}
		v = strings.TrimSpace(v)
		if len(v) > 1 && v[0] == '"' && v[len(v)-1] == '"' {
			v = v[1 : len(v)-1]
		}
		values[k] = v
		rows[k] = i
	}
	return values, lines, rows, nil
}

type proxyAuth struct{ Username, Password string }

func proxyPassword(secret string, cfg map[string]string) (map[string]string, error) {
	var auth proxyAuth
	d := json.NewDecoder(strings.NewReader(secret))
	d.DisallowUnknownFields()
	if d.Decode(&auth) != nil || d.Decode(&struct{}{}) != io.EOF || !proxyUser.MatchString(auth.Username) || auth.Password == "" || !utf8.ValidString(auth.Password) || len(auth.Password) > 100 || strings.ContainsAny(auth.Password, "\r\n\x00") {
		return nil, errTarget
	}
	key, iv := cfg["key"], cfg["iv"]
	result := map[string]string{}
	if key == "" && iv == "" {
		for i := 1; i <= 3; i++ {
			if cfg["proxy_pass_"+strconv.Itoa(i)] != "" {
				return nil, errTarget
			}
		}
		var entropy [48]byte
		rand.Read(entropy[:])
		key = base64.StdEncoding.EncodeToString(entropy[:24])
		iv = base64.StdEncoding.EncodeToString(entropy[24:36])
		result["key"] = key
		result["iv"] = iv
	}
	if len(key) != 32 || len(iv) != aes.BlockSize {
		return nil, errTarget
	}
	block, err := aes.NewCipher([]byte(key))
	if err != nil {
		return nil, errTarget
	}
	pad := aes.BlockSize - len(auth.Password)%aes.BlockSize
	buf := append([]byte(auth.Password), bytes.Repeat([]byte{byte(pad)}, pad)...)
	cipher.NewCBCEncrypter(block, []byte(iv)).CryptBlocks(buf, buf)
	result["user"] = auth.Username
	result["pass"] = base64.StdEncoding.EncodeToString(buf)
	return result, nil
}

// The native set_proxy helper renders credentials into world-readable shell
// and emhttp files. Only a proxy without userinfo may become active.
func proxySelection(cfg map[string]string) (*url.URL, error) {
	a := cfg["proxy_active"]
	if a == "" || a == "0" {
		return nil, nil
	}
	if !slices.Contains([]string{"1", "2", "3"}, a) || cfg["proxy_name_"+a] == "" || cfg["proxy_user_"+a] != "" {
		return nil, errTarget
	}
	return proxyEndpoint(cfg["proxy_url_"+a])
}

func proxyChanges(slot int, fields map[string]string, secret string, cfg map[string]string) (map[string]string, error) {
	if slot < 0 || slot > 3 || len(fields) == 0 && secret == "" {
		return nil, errTarget
	}
	changes := map[string]string{}
	suffix := "_" + strconv.Itoa(slot)
	for k, v := range fields {
		if k == "active" {
			if !slices.Contains([]string{"0", "1", "2", "3"}, v) {
				return nil, errTarget
			}
			changes["proxy_active"] = v
			continue
		}
		if slot == 0 {
			return nil, errTarget
		}
		switch k {
		case "name":
			if v != "" && !proxyName.MatchString(v) {
				return nil, errTarget
			}
			changes["proxy_name"+suffix] = v
		case "url":
			if v != "" {
				if _, e := proxyEndpoint(v); e != nil {
					return nil, e
				}
			}
			changes["proxy_url"+suffix] = v
		case "clear_credentials":
			if v != "yes" || secret != "" {
				return nil, errTarget
			}
			changes["proxy_user"+suffix] = ""
			changes["proxy_pass"+suffix] = ""
		default:
			return nil, errTarget
		}
	}
	if secret != "" {
		if slot == 0 {
			return nil, errTarget
		}
		vals, e := proxyPassword(secret, cfg)
		if e != nil {
			return nil, e
		}
		changes["proxy_user"+suffix] = vals["user"]
		changes["proxy_pass"+suffix] = vals["pass"]
		for _, k := range []string{"key", "iv"} {
			if v, ok := vals[k]; ok {
				changes[k] = v
			}
		}
	}
	if slot != 0 {
		next := maps.Clone(cfg)
		maps.Copy(next, changes)
		if (next["proxy_name"+suffix] == "") != (next["proxy_url"+suffix] == "") || next["proxy_url"+suffix] == "" && next["proxy_user"+suffix] != "" {
			return nil, errTarget
		}
		if v, ok := fields["url"]; ok && v != cfg["proxy_url"+suffix] && cfg["proxy_user"+suffix] != "" && fields["clear_credentials"] != "yes" && secret == "" {
			return nil, errTarget
		}
	}
	return changes, nil
}

func proxyOnline(ctx context.Context, u *url.URL) error {
	if u == nil {
		return nil
	}
	tr := &http.Transport{Proxy: http.ProxyURL(u), DisableKeepAlives: true}
	defer tr.CloseIdleConnections()
	client := http.Client{Transport: tr, Timeout: 4 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://www.msftncsi.com/ncsi.txt", nil)
	if err != nil {
		return errTarget
	}
	resp, err := client.Do(req)
	if err != nil {
		return errTarget
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 128))
	if err != nil || resp.StatusCode != http.StatusOK || strings.TrimSpace(string(b)) != "Microsoft NCSI" {
		return errTarget
	}
	return nil
}

func (n NativeNetwork) proxyApplied(u *url.URL) bool {
	ini, err := os.ReadFile(n.path("/usr/local/emhttp/state/proxy.ini"))
	if err != nil {
		return false
	}
	sh, err := os.ReadFile(n.path("/etc/profile.d/proxy.sh"))
	if err != nil {
		return false
	}
	m, _, _, err := proxyConfigLines(ini)
	if err != nil {
		return false
	}
	var statements []string
	for line := range strings.SplitSeq(string(sh), "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "#") {
			statements = append(statements, line)
		}
	}
	if len(statements) != 3 {
		return false
	}
	for _, k := range []string{"http_proxy", "https_proxy", "no_proxy"} {
		want, line := "", "unset "+k
		if u != nil {
			want = u.String()
			if k == "no_proxy" {
				want = "127.0.0.1,localhost"
			}
			line = "export " + k + "=" + want
		}
		v, ok := m[k]
		if !ok || v != want || !slices.Contains(statements, line) {
			return false
		}
	}
	return true
}

func (n NativeNetwork) UpdateProxy(ctx context.Context, slot int, fields map[string]string, secret string) (Reference, error) {
	if e := authorize(ctx, outgoingProxyAction, "host"); e != nil {
		return Reference{}, e
	}
	before, err := n.proxyConfig()
	if err != nil {
		return Reference{}, ErrNotApplied
	}
	cfg, lines, rows, err := proxyConfigLines(before)
	if err != nil {
		return Reference{}, ErrNotApplied
	}
	changes, err := proxyChanges(slot, fields, secret, cfg)
	if err != nil {
		return Reference{}, ErrNotApplied
	}
	_, explicitSelection := fields["active"]
	apply := explicitSelection || slot != 0 && cfg["proxy_active"] == strconv.Itoa(slot)
	maps.Copy(cfg, changes)
	var active *url.URL
	if apply {
		active, err = proxySelection(cfg)
		if err != nil || proxyOnline(ctx, active) != nil {
			return Reference{}, ErrNotApplied
		}
	}
	for _, k := range slices.Sorted(maps.Keys(changes)) {
		line := k + "=\"" + changes[k] + "\""
		if i, ok := rows[k]; ok {
			lines[i] = line
		} else {
			lines = append(lines, line)
		}
	}
	path := n.path(outgoingProxyPath)
	if secret != "" {
		// FAT mounts can ignore Unix permission requests. Verify permissions
		// before writing credential material and its WebUI-compatible key.
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return Reference{}, ErrNotApplied
		}
		tmp, e := os.CreateTemp(filepath.Dir(path), ".unraid-cli-mode-*")
		if e != nil {
			return Reference{}, ErrNotApplied
		}
		info, e := tmp.Stat()
		closeErr := tmp.Close()
		delErr := os.Remove(tmp.Name())
		if e != nil || closeErr != nil || delErr != nil || info.Mode().Perm()&0077 != 0 {
			return Reference{}, ErrNotApplied
		}
	}
	if now, e := n.proxyConfig(); e != nil || !bytes.Equal(now, before) {
		return Reference{}, ErrNotApplied
	}
	want := []byte(strings.Join(lines, "\n") + "\n")
	if err := disk.Write(path, want); err != nil {
		return Reference{}, err
	}
	// Any failure after the rejected bytes reached disk restores the observed
	// file and re-applies it, so the running host does not keep following a
	// configuration this operation never confirmed.
	applyFailed := func(cause error) error {
		if n.restoreProxy(ctx, before, want, apply) {
			return ErrNotApplied
		}
		return fmt.Errorf("outgoing proxy not applied and not restored: %w", cause)
	}
	if apply {
		if _, err := n.run.run(ctx, "/usr/bin/php", "-d", "include_path=/usr/local/emhttp", proxyApplyScript); err != nil {
			return Reference{}, applyFailed(err)
		}
	}
	after, err := n.proxyConfig()
	if err != nil || !bytes.Equal(after, want) || apply && (!n.proxyApplied(active) || proxyOnline(ctx, active) != nil) {
		if err == nil {
			err = errTarget
		}
		return Reference{}, applyFailed(err)
	}
	ref := "outgoing-proxy:" + hash(string(after)) + ":disabled"
	if !apply {
		ref = "outgoing-proxy:" + hash(string(after)) + ":stored"
	} else if active != nil {
		ref = "outgoing-proxy:" + hash(string(after)) + ":reachable"
	}
	return Reference{Ref: ref}, nil
}

// restoreProxy rewrites a failed proxy update's observed configuration and
// re-runs the native set_proxy helper against it. It runs on a fresh
// WithoutCancel deadline because the failing caller context may already be
// expired.
func (n NativeNetwork) restoreProxy(ctx context.Context, before, rejected []byte, applied bool) bool {
	rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), proxyRollbackLimit)
	defer cancel()
	now, e := n.proxyConfig()
	if e != nil {
		return false
	}
	if !bytes.Equal(now, before) {
		if disk.Write(n.path(outgoingProxyPath), before) != nil {
			return false
		}
	}
	if back, e := n.proxyConfig(); e != nil || !bytes.Equal(back, before) {
		return false
	}
	if !applied {
		return true
	}
	if _, e := n.run.run(rollback, "/usr/bin/php", "-d", "include_path=/usr/local/emhttp", proxyApplyScript); e != nil {
		return false
	}
	cfg, _, _, e := proxyConfigLines(before)
	if e != nil {
		return false
	}
	active, e := proxySelection(cfg)
	if e != nil {
		return false
	}
	return n.proxyApplied(active) && proxyOnline(rollback, active) == nil
}
