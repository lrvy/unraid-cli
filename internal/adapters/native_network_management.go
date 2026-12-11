package adapters

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"maps"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const managementAction = "network.management_access.update"
const managementConfirm = "network.management_access.confirm"

var mgmtDefaults = map[string]string{"USE_SSL": "no", "PORT": "80", "PORTSSL": "443", "USE_TELNET": "no", "PORTTELNET": "23", "USE_SSH": "no", "PORTSSH": "22"}
var mgmtKeys = []string{"USE_SSL", "PORT", "PORTSSL", "USE_TELNET", "PORTTELNET", "USE_SSH", "PORTSSH"}
var managementID = regexp.MustCompile(`^[0-9a-f]{64}$`)

type ManagementStage struct {
	ID        string    `json:"id"`
	URL       string    `json:"url"`
	ExpiresAt time.Time `json:"expires_at"`
}

type mgmtState struct {
	saved, active, nginx map[string]string
	owners               map[string][]string
	ssh                  sshState
	telnetPort           string
	telnetEnabled        bool
}

func validManagementField(k, v string) bool {
	switch k {
	case "USE_SSH", "USE_TELNET":
		return v == "yes" || v == "no"
	case "USE_SSL":
		return v == "yes" || v == "no" || v == "auto"
	case "PORT", "PORTSSL", "PORTTELNET", "PORTSSH":
		p, err := strconv.Atoi(v)
		return err == nil && p >= 1 && p <= 65535 && strconv.Itoa(p) == v
	}
	return false
}

func managementFields(in map[string]string, require bool) (map[string]string, error) {
	out := make(map[string]string)
	for _, key := range mgmtKeys {
		v, ok := in[key]
		if require && !ok {
			return nil, errTarget
		}
		if v == "" {
			v = mgmtDefaults[key]
		}
		if !validManagementField(key, v) {
			return nil, errTarget
		}
		out[key] = v
	}
	return out, nil
}

func managementForm(m map[string]string) string {
	v := url.Values{"changePorts": {"Apply"}, "server_name": {"localhost"}, "server_addr": {"127.0.0.1"}}
	for k, val := range m {
		v.Set(k, val)
	}
	return v.Encode()
}

func (n NativeNetwork) mgmtState(ctx context.Context) (mgmtState, error) {
	var s mgmtState
	var err error
	s.ssh, err = n.sshState(ctx)
	if err != nil {
		return s, err
	}
	for i, path := range []string{ident, "/var/local/emhttp/var.ini", "/var/local/emhttp/nginx.ini"} {
		raw, err := regular(n.path(path))
		if err != nil {
			return s, err
		}
		values := parseINI(string(raw))[""]
		switch i {
		case 0:
			s.saved, err = managementFields(values, false)
		case 1:
			s.active, err = managementFields(values, true)
		case 2:
			s.nginx = selected(values, "NGINX_USESSL", "NGINX_PORT", "NGINX_PORTSSL", "NGINX_LANFQDN", "NGINX_LANFQDN6", "NGINX_LANNAME", "NGINX_DEFAULTURL").Values
		}
		if err != nil {
			return s, err
		}
	}
	services, err := file(n.path("/etc/services"))
	if err != nil {
		return s, err
	}
	for line := range strings.SplitSeq(services, "\n") {
		f := strings.Fields(strings.SplitN(line, "#", 2)[0])
		if len(f) > 1 && f[0] == "telnet" && strings.HasSuffix(f[1], "/tcp") {
			if s.telnetPort != "" {
				return s, errTarget
			}
			s.telnetPort = strings.TrimSuffix(f[1], "/tcp")
		}
	}
	inetd, err := file(n.path("/etc/inetd.conf"))
	if err != nil {
		return s, err
	}
	for line := range strings.SplitSeq(inetd, "\n") {
		f := strings.Fields(strings.SplitN(line, "#", 2)[0])
		if len(f) > 0 && f[0] == "telnet" {
			if len(f) < 6 || s.telnetEnabled || f[1] != "stream" || !strings.HasPrefix(f[2], "tcp") || !(f[5] == "/usr/sbin/in.telnetd" || (f[5] == "/usr/sbin/tcpd" && len(f) >= 7 && f[6] == "in.telnetd")) {
				return s, errTarget
			}
			s.telnetEnabled = true
		}
	}
	s.owners = s.ssh.owners
	return s, nil
}

func (s mgmtState) owns(port, owner string) bool {
	if len(s.owners[port]) == 0 {
		return false
	}
	for _, o := range s.owners[port] {
		if o != owner {
			return false
		}
	}
	return true
}

func (s mgmtState) matches(want map[string]string) bool {
	if !maps.Equal(s.saved, want) || !maps.Equal(s.active, want) || s.nginx["NGINX_USESSL"] != want["USE_SSL"] || s.nginx["NGINX_PORT"] != want["PORT"] || s.nginx["NGINX_PORTSSL"] != want["PORTSSL"] {
		return false
	}
	port, _ := strconv.Atoi(want["PORTSSH"])
	if !s.ssh.matches(sshConfig{want["USE_SSH"] == "yes", port}) {
		return false
	}
	if !s.owns(want["PORT"], "nginx") || (want["USE_SSL"] != "no" && !s.owns(want["PORTSSL"], "nginx")) {
		return false
	}
	telnet := s.owns(want["PORTTELNET"], "inetd")
	return s.telnetPort == want["PORTTELNET"] && s.telnetEnabled == (want["USE_TELNET"] == "yes") && telnet == s.telnetEnabled
}

func (n NativeNetwork) ManagementVersion(ctx context.Context) (string, error) {
	s, err := n.mgmtState(ctx)
	if err != nil {
		return "", err
	}
	if !s.matches(s.saved) {
		return "", errTarget
	}
	parts := []string{s.ssh.version(), managementForm(s.saved), s.nginx["NGINX_DEFAULTURL"]}
	for _, k := range []string{"PORT", "PORTSSL", "PORTTELNET", "PORTSSH"} {
		parts = append(parts, strconv.FormatBool(s.owns(s.saved[k], map[string]string{"PORT": "nginx", "PORTSSL": "nginx", "PORTTELNET": "inetd", "PORTSSH": "sshd"}[k])))
	}
	// Bind the local certificate generation without including any key in evidence.
	certPath := n.path("/boot/config/ssl/certs/certificate_bundle.pem")
	var data []byte
	if _, e := os.Lstat(certPath); e == nil {
		data, e = regular(certPath)
		if e != nil {
			return "", e
		}
	} else if !errors.Is(e, os.ErrNotExist) {
		return "", e
	}
	var publicCert string
	for len(data) > 0 {
		block, rest := pem.Decode(data)
		if block == nil {
			break
		}
		if block.Type == "CERTIFICATE" {
			publicCert = hash(string(block.Bytes))
			break
		}
		data = rest
	}
	return hash(strings.Join(parts, "\n") + "\n" + publicCert), nil
}

func publicManagementOrigin(raw, ssl string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Host == "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" || (u.Path != "" && u.Path != "/") || u.RawPath != "" || strings.ContainsAny(u.Host, "%\\\"'") {
		return nil, errTarget
	}
	if (ssl == "no" && u.Scheme != "http") || (ssl != "no" && u.Scheme != "https") {
		return nil, errTarget
	}
	host := u.Hostname()
	if _, err := netip.ParseAddr(host); err != nil {
		if len(host) > 253 {
			return nil, errTarget
		}
		for label := range strings.SplitSeq(host, ".") {
			if !configHostname.MatchString(label) {
				return nil, errTarget
			}
		}
	}
	if p := u.Port(); p != "" && !validManagementField("PORT", p) {
		return nil, errTarget
	}
	if strings.HasSuffix(u.Host, ":") {
		return nil, errTarget
	}
	u.Host = strings.ToLower(u.Host)
	u.Path = ""
	return u, nil
}

func (n NativeNetwork) managementUpdate(s mgmtState, updates map[string]string, origin string) (map[string]string, *url.URL, error) {
	if len(updates) == 0 || !s.matches(s.saved) {
		return nil, nil, errTarget
	}
	want := maps.Clone(s.saved)
	for key, v := range updates {
		if !validManagementField(key, v) {
			return nil, nil, errTarget
		}
		want[key] = v
	}
	u, err := publicManagementOrigin(origin, want["USE_SSL"])
	if err != nil {
		return nil, nil, err
	}
	seen := make(map[string]bool)
	for _, k := range []string{"PORT", "PORTSSL", "PORTSSH", "PORTTELNET"} {
		p := want[k]
		if seen[p] || (p != s.saved[k] && len(s.owners[p]) != 0) {
			return nil, nil, errTarget
		}
		seen[p] = true
	}
	if want["USE_TELNET"] == "yes" && s.saved["USE_TELNET"] != "yes" && len(s.owners[want["PORTTELNET"]]) != 0 {
		return nil, nil, errTarget
	}
	if want["USE_SSH"] == "yes" && s.saved["USE_SSH"] != "yes" && len(s.owners[want["PORTSSH"]]) != 0 {
		return nil, nil, errTarget
	}
	if want["USE_SSL"] == "auto" {
		b, err := regular(n.path("/boot/config/ssl/certs/certificate_bundle.pem"))
		if err != nil {
			return nil, nil, err
		}
		pair, err := tls.X509KeyPair(b, b)
		if err != nil || len(pair.Certificate) == 0 {
			return nil, nil, errTarget
		}
		c, err := x509.ParseCertificate(pair.Certificate[0])
		now := time.Now()
		if err != nil || now.Before(c.NotBefore) || !now.Before(c.NotAfter) || c.VerifyHostname(u.Hostname()) != nil {
			return nil, nil, errTarget
		}
	}
	return want, u, nil
}

func staleManagementListener(s mgmtState, want, previous map[string]string) bool {
	for key, owner := range map[string]string{"PORT": "nginx", "PORTSSL": "nginx", "PORTSSH": "sshd", "PORTTELNET": "inetd"} {
		if previous[key] != "" && previous[key] != want[key] && s.owns(previous[key], owner) {
			return true
		}
	}
	return false
}

func (n NativeNetwork) verifyManagement(ctx context.Context, want, previous map[string]string, boot string) (mgmtState, error) {
	probe, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	for {
		s, err := n.mgmtState(probe)
		if err == nil && s.ssh.boot == boot && s.matches(want) && !staleManagementListener(s, want, previous) {
			for _, endpoint := range s.ssh.endpoints {
				if err = n.sshBanner(probe, endpoint); err != nil {
					break
				}
			}
			if err == nil {
				return s, nil
			}
		}
		select {
		case <-probe.Done():
			return mgmtState{}, errors.New("management setting or listener not verified")
		case <-time.After(100 * time.Millisecond):
		}
	}
}
