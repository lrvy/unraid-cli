package adapters

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/lrvy/unraid-cli/internal/disk"
)

const sshRecovery = "/boot/config/plugins/unraid-cli/recovery/restore-ssh.sh"
const sshAction = "network.ssh.update"

type sshConfig struct {
	enabled bool
	port    int
}

func (s sshConfig) form() string {
	mode := "no"
	if s.enabled {
		mode = "yes"
	}
	return url.Values{"USE_SSH": {mode}, "PORTSSH": {strconv.Itoa(s.port)}, "changePorts": {"Apply"}, "server_name": {"localhost"}, "server_addr": {"127.0.0.1"}}.Encode()
}

// The defaults are shared by rc.sshd and the WebUI's update_access.
func sshFields(data string) (sshConfig, error) {
	m := parseINI(data)[""]
	state, port := m["USE_SSH"], m["PORTSSH"]
	if state == "" {
		state = "no"
	}
	if port == "" {
		port = "22"
	}
	num, err := strconv.Atoi(port)
	if err != nil || strconv.Itoa(num) != port || num < 1 || num > 65535 || (state != "yes" && state != "no") {
		return sshConfig{}, errTarget
	}
	return sshConfig{state == "yes", num}, nil
}

type sshState struct {
	saved, active sshConfig
	boot          string
	endpoints     []string
	owners        map[string][]string
}

var socketOwner = regexp.MustCompile(`\("([^"]+)",pid=[0-9]+,`)

func (n NativeNetwork) sshState(ctx context.Context) (sshState, error) {
	var s sshState
	raw, err := regular(n.path(ident))
	if err != nil {
		return s, err
	}
	s.saved, err = sshFields(string(raw))
	if err != nil {
		return s, err
	}
	raw, err = regular(n.path("/var/local/emhttp/var.ini"))
	if err != nil {
		return s, err
	}
	// The cached WebUI must explicitly confirm SSH settings on this boot.
	active := parseINI(string(raw))[""]
	if _, hasPort := active["PORTSSH"]; active["USE_SSH"] == "" || !hasPort {
		return s, errTarget
	}
	s.active, err = sshFields(string(raw))
	if err != nil {
		return s, err
	}
	s.boot, err = file(n.path("/proc/sys/kernel/random/boot_id"))
	if err != nil || s.boot == "" {
		return s, errTarget
	}
	s.owners = make(map[string][]string)
	out, err := n.run.run(ctx, "/sbin/ss", "-H", "-ltnp")
	if err != nil {
		return s, err
	}
	for line := range strings.SplitSeq(strings.TrimSpace(out), "\n") {
		if line == "" {
			continue
		}
		f := strings.Fields(line)
		if len(f) < 5 || f[0] != "LISTEN" {
			return s, errTarget
		}
		addr, port, err := net.SplitHostPort(f[3])
		if err != nil {
			return s, errTarget
		}
		num, err := strconv.Atoi(port)
		if err != nil || num < 1 || num > 65535 {
			return s, errTarget
		}
		owners := socketOwner.FindAllStringSubmatch(line, -1)
		ssh := false
		if len(owners) == 0 {
			s.owners[port] = append(s.owners[port], "unknown")
		}
		for _, m := range owners {
			s.owners[port] = append(s.owners[port], m[1])
			if m[1] == "sshd" {
				ssh = true
			}
		}
		if !ssh {
			continue
		}
		for _, m := range owners {
			if m[1] != "sshd" {
				return s, errTarget
			}
		}
		if addr == "*" {
			addr = "127.0.0.1"
		}
		ip, err := netip.ParseAddr(addr)
		if err != nil {
			return s, errTarget
		}
		if ip.IsUnspecified() {
			if ip.Is4() {
				addr = "127.0.0.1"
			} else {
				addr = "::1"
			}
		}
		s.endpoints = append(s.endpoints, net.JoinHostPort(addr, port))
	}
	slices.Sort(s.endpoints)
	s.endpoints = slices.Compact(s.endpoints)
	return s, nil
}

func (s sshState) matches(want sshConfig) bool {
	if s.saved != want || s.active != want || (len(s.endpoints) > 0) != want.enabled {
		return false
	}
	for _, owner := range s.owners[strconv.Itoa(want.port)] {
		if owner == "unknown" || (want.enabled && owner != "sshd") {
			return false
		}
	}
	for _, addr := range s.endpoints {
		_, port, e := net.SplitHostPort(addr)
		if e != nil || port != strconv.Itoa(want.port) {
			return false
		}
	}
	return true
}

func (s sshState) version() string {
	return hash(s.boot + "\n" + s.saved.form() + "\n" + strings.Join(s.endpoints, "\n"))
}

func (n NativeNetwork) SSHVersion(ctx context.Context) (string, error) {
	s, err := n.sshState(ctx)
	if err != nil {
		return "", err
	}
	if !s.matches(s.saved) {
		return "", errTarget
	}
	return s.version(), nil
}

func (n NativeNetwork) sshBanner(ctx context.Context, endpoint string) error {
	probe, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	dial := n.dialSSH
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}
	conn, err := dial(probe, "tcp", endpoint)
	if err != nil {
		return err
	}
	defer conn.Close()
	deadline, _ := probe.Deadline()
	if err := conn.SetReadDeadline(deadline); err != nil {
		return err
	}
	line, err := bufio.NewReader(io.LimitReader(conn, 256)).ReadString('\n')
	if err != nil || !strings.HasPrefix(line, "SSH-2.0-") || len(strings.TrimSpace(strings.TrimPrefix(line, "SSH-2.0-"))) == 0 {
		return errors.New("SSH identification was not verified")
	}
	return nil
}

func (n NativeNetwork) verifySSH(ctx context.Context, expected sshConfig, boot string) (sshState, error) {
	// emhttp and its listener process may finish at different times.
	probe, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for {
		s, err := n.sshState(probe)
		if err == nil && s.boot == boot && s.matches(expected) {
			for _, endpoint := range s.endpoints {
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
			return sshState{}, errors.New("SSH saved settings and listeners could not be verified")
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (n NativeNetwork) saveSSHRecovery(previous sshConfig) error {
	path := n.path(sshRecovery)
	parent := filepath.Dir(path)
	base := filepath.Dir(parent)
	resolved, err := filepath.EvalSymlinks(base)
	if err != nil || base != resolved {
		return errTarget
	}
	if err := os.Mkdir(parent, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	resolved, err = filepath.EvalSymlinks(parent)
	if err != nil || resolved != parent {
		return errTarget
	}
	script := []byte("#!/bin/sh\nexec " + emcmd + " '" + previous.form() + "'\n")
	if err := disk.Write(path, script); err != nil {
		return err
	}
	b, err := regular(path)
	if err != nil || string(b) != string(script) {
		return errTarget
	}
	return nil
}

// The management agent keeps its separate HTTPS listener. The saved command
// also works at the local console if all remote access is lost or the process
// exits between the native change and verification.
func (n NativeNetwork) UpdateSSH(ctx context.Context, enabled bool, port int) (Reference, error) {
	if err := authorize(ctx, sshAction, "host"); err != nil {
		return Reference{}, err
	}
	if port < 1 || port > 65535 {
		return Reference{}, ErrNotApplied
	}
	previous, err := n.sshState(ctx)
	if err != nil || !previous.matches(previous.saved) {
		return Reference{}, ErrNotApplied
	}
	want := sshConfig{enabled, port}
	if enabled && len(previous.owners[strconv.Itoa(port)]) != 0 && (!previous.saved.enabled || previous.saved.port != port) {
		return Reference{}, ErrNotApplied
	}
	if previous.saved == want {
		state, err := n.verifySSH(ctx, want, previous.boot)
		if err != nil {
			return Reference{}, ErrNotApplied
		}
		return Reference{Ref: state.version()}, nil
	}
	if err := n.saveSSHRecovery(previous.saved); err != nil {
		return Reference{}, ErrNotApplied
	}
	_, dispatchErr := n.run.run(ctx, emcmd, want.form())
	if dispatchErr == nil {
		s, err := n.verifySSH(ctx, want, previous.boot)
		if err == nil {
			return Reference{Ref: s.version()}, nil
		}
	}
	// Disconnect and request timeouts must not cancel local recovery. Avoid
	// overwriting a newer boot or an independent administrator's change.
	recoverCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	boot, e := file(n.path("/proc/sys/kernel/random/boot_id"))
	raw, err := regular(n.path(ident))
	current, parsed := sshFields(string(raw))
	if e != nil || boot != previous.boot || err != nil || parsed != nil || (current != want && current != previous.saved) {
		return Reference{}, errors.New("SSH restoration needs local review")
	}
	_, err = n.run.run(recoverCtx, emcmd, previous.saved.form())
	if err == nil {
		_, err = n.verifySSH(recoverCtx, previous.saved, previous.boot)
	}
	if err != nil {
		return Reference{}, errors.New("SSH restoration could not be verified")
	}
	return Reference{}, errors.New("SSH change failed; previous settings and listeners restored")
}
