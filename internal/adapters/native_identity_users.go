package adapters

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"
)

const (
	userCreate   = "identity.users.create"
	userUpdate   = "identity.users.update"
	userDelete   = "identity.users.delete"
	userPassword = "identity.users.password.set"
)

var accountName = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,38}\$?$|^[a-z_][a-z0-9_-]{39}$`)
var accountDescription = regexp.MustCompile(`^[^&:"\p{Cc}]{0,64}$`)

type NativeIdentity struct {
	// Tests use a private filesystem tree and a socket serving native forms.
	root, socket   string
	verifyPassword func(context.Context, string, string) bool
}

func (n *NativeIdentity) path(p string) string {
	return filepath.Join(cmp.Or(n.root, "/"), p)
}

type accountState struct {
	managed                                                 bool
	description                                             string
	passwd, savedPasswd, smb, savedSMB, shadow, savedShadow string
}

// Read only the selected account's record. Missing optional boot files occur on
// fresh installs. A duplicate record is ambiguous and cannot authorize a write.
func (n *NativeIdentity) record(path, user string, optional bool) (string, error) {
	data, err := os.ReadFile(n.path(path))
	if optional && errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", errTarget
	}
	record := ""
	for line := range strings.SplitSeq(string(data), "\n") {
		if strings.HasPrefix(line, user+":") {
			if record != "" {
				return "", errTarget
			}
			record = line
		}
	}
	return record, nil
}

func (n *NativeIdentity) managedUsers() (map[string]string, error) {
	b, err := os.ReadFile(n.path("/var/local/emhttp/users.ini"))
	if err != nil {
		return nil, errTarget
	}
	managed := map[string]string{}
	for id, row := range parseINI(string(b)) {
		if id == "" {
			continue
		}
		if !accountName.MatchString(id) || row["name"] != id {
			return nil, errTarget
		}
		managed[id] = row["desc"]
	}
	if _, ok := managed["root"]; !ok {
		return nil, errTarget
	}
	return managed, nil
}

func (n *NativeIdentity) Users(_ context.Context, user string) (List[string], error) {
	users, err := n.managedUsers()
	if err != nil {
		return List[string]{}, err
	}
	return pick(slices.Sorted(maps.Keys(users)), user)
}

func (n *NativeIdentity) account(user string) (accountState, error) {
	var a accountState
	if !accountName.MatchString(user) {
		return a, errTarget
	}
	users, err := n.managedUsers()
	if err != nil {
		return a, err
	}
	a.description, a.managed = users[user]
	for _, r := range []struct {
		path     string
		optional bool
		value    *string
	}{
		{"/etc/passwd", false, &a.passwd}, {"/boot/config/passwd", true, &a.savedPasswd},
		{"/var/lib/samba/private/smbpasswd", true, &a.smb}, {"/boot/config/smbpasswd", true, &a.savedSMB},
		{"/etc/shadow", false, &a.shadow}, {"/boot/config/shadow", true, &a.savedShadow},
	} {
		*r.value, err = n.record(r.path, user, r.optional)
		if err != nil {
			return a, err
		}
	}
	return a, nil
}

func (a accountState) live(user string) bool {
	fields := strings.Split(a.passwd, ":")
	if !a.managed || len(fields) != 7 {
		return false
	}
	uid, err := strconv.Atoi(fields[2])
	return err == nil && ((uid >= 1000 && user != "root") || (uid == 0 && user == "root"))
}
func (a accountState) absent() bool {
	return !a.managed && a.passwd == "" && a.savedPasswd == "" && a.smb == "" && a.savedSMB == "" && a.shadow == "" && a.savedShadow == ""
}

var accountVersionKey = func() []byte { k := make([]byte, 32); rand.Read(k); return k }()

func (n *NativeIdentity) UserVersion(ctx context.Context, action, key string) (string, error) {
	user, ok := strings.CutPrefix(key, "user:")
	if !ok {
		return "", errTarget
	}
	a, err := n.account(user)
	if err != nil {
		return "", err
	}
	switch action {
	case userCreate:
		if !a.absent() || user == "root" {
			return "", errTarget
		}
	case userDelete:
		if user == "root" || !a.live(user) {
			return "", errTarget
		}
	case userUpdate, userPassword:
		if !a.live(user) {
			return "", errTarget
		}
	default:
		return "", errTarget
	}
	// Plans can be inspected by their owner. Never expose a digest that can be
	// used to check password guesses offline. New process invalidates old plans.
	mac := hmac.New(sha256.New, accountVersionKey)
	io.WriteString(mac, strings.Join([]string{user, a.description, a.passwd, a.savedPasswd, a.smb, a.savedSMB, a.shadow, a.savedShadow}, "\x00"))
	if action == userUpdate || action == userDelete {
		v, e := n.avatarVersion(user)
		if e != nil {
			return "", e
		}
		io.WriteString(mac, "\x00"+v)
	}
	return hex.EncodeToString(mac.Sum(nil)), nil
}

func (n *NativeIdentity) postUser(ctx context.Context, form url.Values) error {
	vars, err := os.ReadFile(n.path("/var/local/emhttp/var.ini"))
	if err != nil {
		return ErrNotApplied
	}
	token := parseINI(string(vars))[""]["csrf_token"]
	if token == "" {
		return ErrNotApplied
	}
	form.Set("csrf_token", token)
	socket := cmp.Or(n.socket, n.path("/var/run/emhttpd.socket"))
	t := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}
	defer t.CloseIdleConnections()
	// This is the local POST used by webGui/scripts/emcmd. Passwords must
	// never appear in URLs, command line arguments, errors or returned bytes.
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://localhost/update", strings.NewReader(form.Encode()))
	if err != nil {
		return ErrNotApplied
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := (&http.Client{Transport: t, Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Do(req)
	if err != nil {
		return errors.New("native request outcome unknown")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return errors.New("native request outcome unknown")
	}
	return nil
}

func validPassword(secret string) bool {
	return secret != "" && utf8.ValidString(secret) && !strings.ContainsAny(secret, "\x00\n\r") && len(utf16.Encode([]rune(secret))) <= 128
}

// Verify the supplied password against persistent and running credential
// records. All secret material goes to the local verifier over stdin.
func (n *NativeIdentity) passwordWorks(ctx context.Context, user, secret string, a accountState) bool {
	if n.verifyPassword != nil {
		return n.verifyPassword(ctx, user, secret)
	}
	var field string
	verifierInput := secret
	var script string
	if user == "root" {
		r, s := strings.Split(a.shadow, ":"), strings.Split(a.savedShadow, ":")
		if len(r) < 2 || len(s) < 2 || r[1] == "" || r[1] != s[1] {
			return false
		}
		field = r[1]
		script = `[$p,$h]=explode("\0",stream_get_contents(STDIN),2);exit(strlen($h)>2 && hash_equals($h,crypt($p,$h))?0:1);`
	} else {
		r, s := strings.Split(a.smb, ":"), strings.Split(a.savedSMB, ":")
		if len(r) < 5 || len(s) < 5 || len(r[3]) != 32 || r[3] != s[3] || strings.Contains(r[4], "D") {
			return false
		}
		field = r[3]
		utf16le := make([]byte, 0, len(secret)*2)
		for _, unit := range utf16.Encode([]rune(secret)) {
			utf16le = binary.LittleEndian.AppendUint16(utf16le, unit)
		}
		verifierInput = base64.StdEncoding.EncodeToString(utf16le)
		script = `[$p,$h]=explode("\0",stream_get_contents(STDIN),2);exit(hash_equals(strtolower($h),hash("md4",base64_decode($p,true)))?0:1);`
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	verify := exec.CommandContext(ctx, "/usr/bin/php", "-n", "-r", script)
	verify.Stdin = strings.NewReader(verifierInput + "\x00" + field)
	if verify.Run() != nil {
		return false
	}
	if user == "root" {
		return true
	}
	// PASSWD_FD is supported by Samba's credential parser. Suppress native
	// output. A guest fallback cannot prove a password without the check above.
	smb := exec.CommandContext(ctx, "/usr/bin/smbclient", "//127.0.0.1/IPC$", "-U", user, "-c", "quit")
	smb.Env = []string{"LC_ALL=C", "PASSWD_FD=0", "PATH=/usr/bin:/bin"}
	smb.Stdin = strings.NewReader(secret + "\n")
	return smb.Run() == nil
}

func (n *NativeIdentity) ChangeUser(ctx context.Context, action, user, description, secret string) (Reference, error) {
	if err := authorize(ctx, action, "user:"+user); err != nil {
		return Reference{}, err
	}
	if _, err := n.UserVersion(ctx, action, "user:"+user); err != nil {
		return Reference{}, ErrNotApplied
	}
	form := url.Values{"userName": {user}}
	switch action {
	case userCreate, userUpdate:
		if !accountDescription.MatchString(description) {
			return Reference{}, ErrNotApplied
		}
		form.Set("userDesc", description)
	case userDelete:
		form.Set("confirmDelete", "on")
	case userPassword:
	default:
		return Reference{}, ErrNotApplied
	}
	if action == userCreate || action == userPassword {
		if !validPassword(secret) {
			return Reference{}, ErrNotApplied
		}
		encoded := base64.StdEncoding.EncodeToString([]byte(secret))
		form.Set("userPassword", encoded)
		form.Set("userPasswordConf", encoded)
	}
	form.Set("cmdUserEdit", map[string]string{userCreate: "Add", userUpdate: "Apply", userDelete: "Delete", userPassword: "Change"}[action])
	if err := n.postUser(ctx, form); err != nil {
		return Reference{}, err
	}
	a, err := n.account(user)
	if err != nil {
		return Reference{}, err
	}
	if action == userDelete {
		if !a.absent() {
			return Reference{}, errTarget
		}
		return Reference{Ref: "user:" + user + ":absent"}, nil
	}
	if !a.live(user) || a.savedPasswd == "" {
		return Reference{}, errTarget
	}
	if action == userCreate || action == userUpdate {
		saved, live := strings.Split(a.savedPasswd, ":"), strings.Split(a.passwd, ":")
		if a.description != description || len(saved) != 7 || saved[4] != description || live[4] != description {
			return Reference{}, errTarget
		}
	}
	if (action == userPassword || action == userCreate) && !n.passwordWorks(ctx, user, secret, a) {
		return Reference{}, errTarget
	}
	return Reference{Ref: "user:" + user + ":verified"}, nil
}
