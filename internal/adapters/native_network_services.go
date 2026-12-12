package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	smbServiceAction  = "network.smb.service.update"
	nfsServiceAction  = "network.nfs.service.update"
	ftpServiceAction  = "network.ftp.service.update"
	ftpUsersScript    = "/usr/local/emhttp/webGui/scripts/ftpusers"
	nfsSettingsScript = "/usr/local/emhttp/plugins/dynamix/scripts/nfsSettings"
)

var smbFields = []string{"shareSMBEnabled", "hideDotFiles", "enableFruit", "serverMultiChannel", "USE_NETBIOS", "USE_WSD"}
var shareUserName = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)

// Only selections used for this service enter the preflight generation. Never
// retain listener PIDs, unrelated emhttp settings, or Samba account secrets.
type serviceState struct {
	Saved     map[string]string
	Current   map[string]string
	Array     string
	Listening bool
	Accounts  []string
}

func (s serviceState) digest() string {
	b, _ := json.Marshal(s)
	return hash(string(b))
}

func (n NativeNetwork) serviceFile(path string, optional bool) (string, error) {
	data, err := os.ReadFile(n.path(path))
	if optional && errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	return string(data), err
}

func (n NativeNetwork) ServiceVersion(ctx context.Context, action string) (string, error) {
	state, err := n.serviceState(ctx, action)
	if err != nil {
		return "", err
	}
	if action == smbServiceAction && state.Array != "Stopped" {
		return "", errTarget
	}
	return state.digest(), nil
}

func (n NativeNetwork) serviceState(ctx context.Context, action string) (serviceState, error) {
	state := serviceState{Saved: map[string]string{}, Current: map[string]string{}}
	if action == ftpServiceAction {
		err := n.ftpState(ctx, &state)
		return state, err
	}
	if action != smbServiceAction && action != nfsServiceAction {
		return state, errTarget
	}
	raw, err := n.serviceFile("/var/local/emhttp/var.ini", false)
	if err != nil {
		return state, err
	}
	current := parseINI(raw)[""]
	state.Array = current["fsState"]
	keys := []string{"shareNFSEnabled", "fuse_remember"}
	if action == smbServiceAction {
		keys = smbFields
	}
	state.Current = selected(current, keys...).Values
	mode := state.Current[keys[0]]
	if mode != "yes" && mode != "no" && !(action == smbServiceAction && mode == "ads") {
		return state, errTarget
	}
	// emhttp splits settings between ident.cfg and share.cfg.
	for _, path := range []string{"/boot/config/ident.cfg", "/boot/config/share.cfg"} {
		raw, err := n.serviceFile(path, true)
		if err != nil {
			return state, err
		}
		for k, v := range selected(parseINI(raw)[""], keys...).Values {
			if prev, ok := state.Saved[k]; ok && prev != v {
				return state, errTarget
			}
			state.Saved[k] = v
		}
	}
	if action == smbServiceAction {
		state.Listening, err = n.serviceListener(ctx, "445", "smbd")
		if err == nil && state.Listening {
			raw, e := n.serviceFile("/etc/samba/smb-names.conf", false)
			if e != nil {
				return state, e
			}
			active := parseINI(raw)[""]
			for key, setting := range map[string]string{"hide dot files": "hideDotFiles", "server multi channel support": "serverMultiChannel", "disable netbios": "USE_NETBIOS"} {
				v := strings.ToLower(active[key])
				if v != "yes" && v != "no" {
					return state, errTarget
				}
				if setting == "USE_NETBIOS" {
					if v == "yes" {
						v = "no"
					} else {
						v = "yes"
					}
				}
				state.Current["smbd_"+setting] = v
			}
		}
		return state, err
	}
	err = n.nfsState(&state)
	return state, err
}

func (n NativeNetwork) serviceListener(ctx context.Context, port, owner string) (bool, error) {
	out, err := n.run.run(ctx, "/sbin/ss", "-H", "-ltnp", "sport", "=", ":"+port)
	if err != nil {
		return false, err
	}
	if strings.TrimSpace(out) == "" {
		return false, nil
	}
	for line := range strings.SplitSeq(strings.TrimSpace(out), "\n") {
		cols := strings.Fields(line)
		if len(cols) < 6 || cols[0] != "LISTEN" || !strings.HasSuffix(cols[3], ":"+port) || !strings.Contains(line, `("`+owner+`",pid=`) {
			return false, errTarget
		}
	}
	return true, nil
}

func (n NativeNetwork) nfsState(s *serviceState) error {
	base, err := n.serviceFile("/etc/default/nfs", false)
	if err != nil {
		return err
	}
	conf, err := n.serviceFile("/boot/config/default/nfs", true)
	if err != nil {
		return err
	}
	val := parseINI(base)[""]
	maps.Copy(val, parseINI(conf)[""])
	version, ok := val["RPC_NFSD_VERS"]
	if !ok || version != "" && version != "-N 4" || !validThreads(val["RPC_NFSD_COUNT"]) {
		return errTarget
	}
	s.Saved["nfs_version"] = "4"
	if version == "-N 4" {
		s.Saved["nfs_version"] = "3"
	}
	s.Saved["nfs_threads"] = val["RPC_NFSD_COUNT"]
	threads, err := n.serviceFile("/proc/fs/nfsd/threads", true)
	if err != nil {
		return err
	}
	if threads == "" {
		// Slackware also mounts the nfsd filesystem at /proc/fs/nfs.
		threads, err = n.serviceFile("/proc/fs/nfs/threads", true)
		if err != nil {
			return err
		}
	}
	threads = strings.TrimSpace(threads)
	if threads != "" {
		count, err := strconv.ParseUint(threads, 10, 32)
		if err != nil {
			return errTarget
		}
		s.Listening = count > 0
	}
	s.Current["nfs_threads"] = threads
	etab, err := n.serviceFile("/var/lib/nfs/etab", !s.Listening)
	if err != nil {
		return err
	}
	s.Current["exports_digest"] = hash(strings.TrimSpace(etab))
	if !s.Listening {
		return nil
	}
	ports, err := n.serviceFile("/proc/fs/nfsd/portlist", true)
	if err == nil && ports == "" {
		ports, err = n.serviceFile("/proc/fs/nfs/portlist", false)
	}
	if err != nil {
		return err
	}
	found := false
	for line := range strings.SplitSeq(ports, "\n") {
		c := strings.Fields(line)
		if len(c) == 2 && c[1] == "2049" && (c[0] == "tcp" || c[0] == "tcp6") {
			found = true
		}
	}
	if !found {
		return errTarget
	}
	versions, err := n.serviceFile("/proc/fs/nfsd/versions", true)
	if err == nil && versions == "" {
		versions, err = n.serviceFile("/proc/fs/nfs/versions", false)
	}
	if err != nil {
		return err
	}
	flags := strings.Fields(versions)
	switch {
	case slices.Contains(flags, "+4"):
		s.Current["nfs_version"] = "4"
	case slices.Contains(flags, "-4") && slices.Contains(flags, "+3"):
		s.Current["nfs_version"] = "3"
	default:
		return errTarget
	}
	return nil
}

func (n NativeNetwork) ftpState(ctx context.Context, s *serviceState) error {
	ftp, err := n.serviceFile("/etc/vsftpd.conf", false)
	if err != nil {
		return err
	}
	config := parseINI(ftp)[""]
	for k, v := range map[string]string{"anonymous_enable": "NO", "local_enable": "YES", "userlist_enable": "YES", "userlist_deny": "NO", "userlist_file": "/boot/config/vsftpd.user_list"} {
		if config[k] != v {
			return errTarget
		}
	}
	conf, err := n.serviceFile("/etc/inetd.conf", false)
	if err != nil {
		return err
	}
	for line := range strings.SplitSeq(conf, "\n") {
		enabled := "yes"
		if strings.HasPrefix(line, "#") {
			line = strings.TrimPrefix(line, "#")
			enabled = "no"
		}
		cols := strings.Fields(line)
		if len(cols) >= 7 && cols[0] == "ftp" && cols[len(cols)-1] == "vsftpd" {
			if _, ok := s.Current["enabled"]; ok {
				return errTarget
			}
			s.Current["enabled"] = enabled
		}
	}
	if s.Current["enabled"] == "" {
		return errTarget
	}
	userlist, err := n.serviceFile("/boot/config/vsftpd.user_list", true)
	if err != nil {
		return err
	}
	s.Saved["users"] = strings.Join(strings.Fields(userlist), " ")
	accounts, err := n.serviceFile("/var/local/emhttp/users.ini", false)
	if err != nil {
		return err
	}
	for _, row := range parseINI(accounts) {
		if name := row["name"]; name != "root" && shareUserName.MatchString(name) {
			s.Accounts = append(s.Accounts, name)
		}
	}
	slices.Sort(s.Accounts)
	s.Listening, err = n.serviceListener(ctx, "21", "inetd")
	return err
}

func validThreads(v string) bool {
	return slices.Contains([]string{"8", "16", "32", "64", "128"}, v)
}

func validateServiceInput(action string, f map[string]string, s serviceState) error {
	if action == nfsServiceAction && f["fuse_remember"] != "" {
		enabled := f["shareNFSEnabled"]
		if enabled == "" {
			enabled = s.Current["shareNFSEnabled"]
		}
		if enabled != "yes" {
			return errTarget
		}
	}
	if len(f) == 0 {
		return errTarget
	}
	for k, v := range f {
		switch action {
		case smbServiceAction:
			if s.Array != "Stopped" || !slices.Contains(smbFields, k) || !(v == "yes" || v == "no" || k == "shareSMBEnabled" && v == "ads") {
				return errTarget
			}
		case nfsServiceAction:
			switch k {
			case "shareNFSEnabled":
				if v != "yes" && v != "no" {
					return errTarget
				}
			case "fuse_remember":
				i, e := strconv.ParseInt(v, 10, 32)
				if e != nil || i < -1 || strconv.FormatInt(i, 10) != v {
					return errTarget
				}
			case "nfs_threads":
				if !validThreads(v) {
					return errTarget
				}
			case "nfs_version":
				if v != "3" && v != "4" {
					return errTarget
				}
			default:
				return errTarget
			}
		case ftpServiceAction:
			if f["enabled"] != "yes" && f["enabled"] != "no" || k != "enabled" && k != "users" {
				return errTarget
			}
		default:
			return errTarget
		}
	}
	if action == ftpServiceAction {
		list, ok := f["users"]
		if !ok {
			list = s.Saved["users"]
		}
		names := strings.Fields(list)
		if len(list) > 80 || strings.Join(names, " ") != list {
			return errTarget
		}
		seen := map[string]bool{}
		for _, name := range names {
			if seen[name] || !slices.Contains(s.Accounts, name) {
				return errTarget
			}
			seen[name] = true
		}
	}
	return nil
}

func (n NativeNetwork) UpdateService(ctx context.Context, action string, f map[string]string) (Reference, error) {
	if err := authorize(ctx, action, "host"); err != nil {
		return Reference{}, err
	}
	before, err := n.serviceState(ctx, action)
	if err != nil {
		return Reference{}, errors.Join(ErrNotApplied, err)
	}
	if err := validateServiceInput(action, f, before); err != nil {
		return Reference{}, errors.Join(ErrNotApplied, err)
	}
	want := maps.Clone(f)
	if serviceMatches(action, want, before) {
		return before.receipt(), nil
	}
	switch action {
	case ftpServiceAction:
		if _, ok := want["users"]; !ok {
			want["users"] = before.Saved["users"]
		}
		flag := "0"
		if want["enabled"] == "yes" {
			flag = "1"
		}
		_, err = n.run.run(ctx, ftpUsersScript, flag, want["users"])
	case smbServiceAction, nfsServiceAction:
		form := url.Values{}
		for k, v := range f {
			if k != "nfs_threads" && k != "nfs_version" {
				form.Set(k, v)
			}
		}
		if len(form) > 0 {
			form.Set("changeShare", "Apply")
			_, err = n.run.run(ctx, emcmd, form.Encode())
		}
		if err == nil && (f["nfs_threads"] != "" || f["nfs_version"] != "") {
			for _, key := range []string{"nfs_version", "nfs_threads"} {
				if want[key] == "" {
					want[key] = before.Saved[key]
				}
			}
			version := ""
			if want["nfs_version"] == "3" {
				version = "-N 4"
			}
			_, err = n.run.run(ctx, nfsSettingsScript, "apply", version, want["nfs_threads"])
		}
	}
	if err != nil {
		return Reference{}, err
	}
	// emhttp and inetd can return before listeners and kernel state are ready.
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		after, e := n.serviceState(ctx, action)
		if e == nil && serviceMatches(action, want, after) {
			return after.receipt(), nil
		}
		select {
		case <-ctx.Done():
			return Reference{}, ctx.Err()
		case <-tick.C:
		}
	}
}

func (s serviceState) receipt() Reference {
	return Reference{Ref: "service-config:" + s.digest() + ":listening=" + strconv.FormatBool(s.Listening)}
}

func serviceMatches(action string, want map[string]string, s serviceState) bool {
	enableKey := "shareNFSEnabled"
	if action == smbServiceAction {
		enableKey = "shareSMBEnabled"
	}
	if action == ftpServiceAction {
		enableKey = "enabled"
	}
	for k, v := range want {
		if action == ftpServiceAction && k == "enabled" {
			if s.Current[k] != v {
				return false
			}
			continue
		}
		if saved, ok := s.Saved[k]; !ok || saved != v {
			return false
		}
		if action == ftpServiceAction && k == "users" {
			continue
		}
		if (k == "nfs_threads" || k == "nfs_version") && !s.Listening {
			continue
		}
		if s.Current[k] != v {
			return false
		}
		if serviceValue, ok := s.Current["smbd_"+k]; ok && serviceValue != v {
			return false
		}
	}
	if action == nfsServiceAction && s.Current[enableKey] == "no" && s.Current["exports_digest"] != hash("") {
		return false
	}
	return s.Listening == (s.Current[enableKey] != "no")
}
