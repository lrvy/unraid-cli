package adapters

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/lrvy/unraid-cli/internal/disk"
)

const (
	sambaNet       = "/usr/bin/net"
	tdbBackup      = "/usr/bin/tdbbackup"
	machineTrustDB = "/var/lib/samba/private/secrets.tdb"
	bootTrustDB    = "/boot/config/secrets.tdb"
	adJoin         = "network.smb.ad.join"
	adLeave        = "network.smb.ad.leave"
)

var adMachine = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,14}$`)
var adAccount = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,39}$`)

// Only the configured realm and local machine account are eligible. Do not
// move a server or send an AD credential to a caller-selected domain.
type adRealm struct{ domain, short, machine, webStatus string }

func (n NativeNetwork) adRealm() (adRealm, error) {
	var r adRealm
	raw, e := regular(n.path(ident))
	if e != nil {
		return r, e
	}
	saved := parseINI(string(raw))[""]
	samba, e := file(n.path("/etc/samba/smb-names.conf"))
	if e != nil {
		return r, e
	}
	active := parseINI(samba)[""]
	runtime, e := file(n.path("/var/local/emhttp/var.ini"))
	if e != nil {
		return r, e
	}
	ui := parseINI(runtime)[""]
	if !strings.EqualFold(saved["SECURITY"], "ads") || !strings.EqualFold(active["security"], "ads") || ui["shareSMBEnabled"] != "ads" {
		return r, errTarget
	}
	r.domain = strings.ToUpper(saved["DOMAIN"])
	r.short = strings.ToUpper(saved["DOMAIN_SHORT"])
	if r.short == "" {
		r.short, _, _ = strings.Cut(r.domain, ".")
	}
	r.machine = strings.ToUpper(active["netbios name"])
	r.webStatus = ui["joinStatus"]
	if r.domain == "" || len(r.domain) > 80 || !strings.Contains(r.domain, ".") || !adMachine.MatchString(r.short) || !adMachine.MatchString(r.machine) || !strings.EqualFold(active["realm"], r.domain) || !strings.EqualFold(active["workgroup"], r.short) || !strings.EqualFold(ui["NAME"], r.machine) {
		return r, errTarget
	}
	for _, label := range strings.Split(r.domain, ".") {
		if !configHostname.MatchString(label) {
			return r, errTarget
		}
	}
	return r, nil
}
func (n NativeNetwork) adCommand(ctx context.Context, secret string, args ...string) (string, error) {
	if n.adTool != nil {
		return n.adTool(ctx, secret, args...)
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, sambaNet, args...)
	cmd.Env = []string{"LC_ALL=C", "HOME=/root", "PATH=/usr/local/sbin:/usr/sbin:/usr/bin:/sbin:/bin"}
	if secret != "" {
		cmd.Env = append(cmd.Env, "PASSWD_FD=0")
		cmd.Stdin = strings.NewReader(secret + "\n")
	}
	cmd.WaitDelay = time.Second
	out := &capped{limit: 64 << 10}
	cmd.Stdout = out
	if e := cmd.Run(); e != nil || out.truncated {
		return "", errors.New("Samba operation did not complete")
	}
	return strings.TrimSpace(out.buf.String()), nil
}
func (n NativeNetwork) ADVersion(ctx context.Context, dom string) (string, error) {
	r, e := n.adRealm()
	if e != nil || !strings.EqualFold(dom, r.domain) {
		return "", errTarget
	}
	state := r.domain + "\n" + r.machine + "\n" + r.webStatus
	for _, path := range []string{bootTrustDB, machineTrustDB} {
		if _, e := os.Lstat(n.path(path)); errors.Is(e, os.ErrNotExist) {
			state += "\nabsent"
			continue
		}
		b, e := regular(n.path(path))
		if e != nil {
			return "", e
		}
		state += "\n" + disk.Hash(b)
	}
	return hash(state), nil
}
func (n NativeNetwork) adSearch(ctx context.Context, r adRealm, dc, account, secret string) (bool, error) {
	// machine is a verified local NetBIOS component. The search exposes only
	// that machine's account name; other LDAP objects never enter the result.
	filter := "(&(objectClass=computer)(sAMAccountName=" + r.machine + "$))"
	out, e := n.adCommand(ctx, secret, "ads", "search", filter, "sAMAccountName", "-S", dc, "-U", account, "--use-kerberos=required", "--client-protection=encrypt")
	if e != nil {
		return false, e
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) == 1 && lines[0] == "Got 0 replies" {
		return false, nil
	}
	if lines[0] != "Got 1 replies" {
		return false, errTarget
	}
	for _, line := range lines[1:] {
		key, v, ok := strings.Cut(strings.TrimSpace(line), ":")
		if ok && strings.EqualFold(key, "sAMAccountName") && strings.EqualFold(strings.TrimSpace(v), r.machine+"$") {
			return true, nil
		}
	}
	return false, errTarget
}
func (n NativeNetwork) persistAD(ctx context.Context) error {
	// Snapshot the live Samba database under its own read locks. Never copy an
	// actively modified database or send its contents through command output.
	suffix := ".unraid-cli-" + disk.ID()
	p := n.path(machineTrustDB)
	if _, e := n.run.run(ctx, tdbBackup, "-r", "-s", suffix, p); e != nil {
		return e
	}
	defer os.Remove(p + suffix)
	snapshot, e := regular(p + suffix)
	if e != nil || len(snapshot) == 0 {
		return errTarget
	}
	dst := n.path(bootTrustDB)
	if st, e := os.Lstat(dst); e == nil && !st.Mode().IsRegular() {
		return errTarget
	} else if e != nil && !errors.Is(e, os.ErrNotExist) {
		return e
	}
	if e = disk.Write(dst, snapshot); e != nil {
		return e
	}
	actual, e := regular(dst)
	if e != nil || !bytes.Equal(snapshot, actual) {
		return errTarget
	}
	return nil
}
func (n NativeNetwork) ChangeAD(ctx context.Context, action, domain, account, secret string) (Reference, error) {
	if e := authorize(ctx, action, "host"); e != nil {
		return Reference{}, e
	}
	if (action != adJoin && action != adLeave) || !adAccount.MatchString(account) || !validPassword(secret) {
		return Reference{}, ErrNotApplied
	}
	r, e := n.adRealm()
	if e != nil || !strings.EqualFold(domain, r.domain) {
		return Reference{}, ErrNotApplied
	}
	// Discover the controller from the local Samba realm; do not accept an
	// arbitrary credential destination in the request. Pin the same controller
	// for preflight, mutation, LDAP readback and machine-trust verification.
	info, e := n.adCommand(ctx, "", "ads", "info")
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	var dc, realm string
	for line := range strings.SplitSeq(info, "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		switch strings.TrimSpace(k) {
		case "LDAP server name":
			dc = strings.TrimSpace(v)
		case "Realm":
			realm = strings.TrimSpace(v)
		}
	}
	if !strings.EqualFold(realm, r.domain) || !strings.HasSuffix(strings.ToUpper(dc), "."+r.domain) {
		return Reference{}, ErrNotApplied
	}
	for _, l := range strings.Split(dc, ".") {
		if !configHostname.MatchString(l) {
			return Reference{}, ErrNotApplied
		}
	}
	// Kerberos uses the verified DNS realm. A short-domain/user spelling
	// can send the native Samba client looking for a KDC in the short domain.
	owner := account + "@" + r.domain
	exists, e := n.adSearch(ctx, r, dc, owner, secret)
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	join := action == adJoin
	if exists == join {
		return Reference{}, ErrNotApplied
	}
	if !join {
		out, e := n.adCommand(ctx, "", "ads", "testjoin", "-S", dc)
		if e != nil || out != "Join is OK" {
			return Reference{}, ErrNotApplied
		}
	}
	op := "leave"
	if join {
		op = "join"
	}
	if _, e = n.adCommand(ctx, secret, "ads", op, "-S", dc, "-U", owner, "--use-kerberos=required", "--client-protection=encrypt"); e != nil {
		return Reference{}, e
	}
	exists, e = n.adSearch(ctx, r, dc, owner, secret)
	if e != nil || exists != join {
		return Reference{}, errors.New("AD machine account outcome unknown")
	}
	status, e := n.adCommand(ctx, "", "ads", "testjoin", "-S", dc)
	if join && (e != nil || status != "Join is OK") || !join && e == nil {
		return Reference{}, errTarget
	}
	if e = n.persistAD(ctx); e != nil {
		return Reference{}, e
	}
	// Never include the account password, native command output, or database
	// material in the receipt. The AD account query and trust check are distinct.
	ref := "removed"
	if join {
		ref = "joined"
	}
	// Net ADS updates the trust and directory independently of emhttpd. Ask
	// the native manager to refresh its public state, then record whether its
	// own Joined flag agrees. Never fabricate a successful UI refresh.
	values := map[string]string{"machine_account": ref, "webui_state": "unverified"}
	if _, e := n.run.run(ctx, emcmd, "cmdStatus=Apply"); e == nil {
		if fresh, e := n.adRealm(); e == nil && fresh.domain == r.domain && fresh.machine == r.machine && fresh.webStatus != "" {
			switch fresh.webStatus {
			case "Joined":
				values["webui_state"] = "joined"
			case "Not joined":
				values["webui_state"] = "not_joined"
			}
		}
	}
	return Reference{Ref: "ad:" + r.domain + ":" + r.machine + ":" + ref, Values: values}, nil
}
