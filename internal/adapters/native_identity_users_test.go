package adapters

import (
	"context"
	"encoding/base64"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

func TestManagedUserFormsAndReadback(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "account-form-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	const secret = "generated-fixture&=✓"
	n := &NativeIdentity{root: t.TempDir(), socket: filepath.Join(dir, "emhttp"), verifyPassword: func(_ context.Context, user, p string) bool { return user == "alice" && p == secret }}
	var calls atomic.Int32
	var ignore atomic.Bool
	write := func(p, data string) {
		p = n.path(p)
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	state := func(present bool, desc string) {
		users := "[root]\nname=\"root\"\n"
		passwd := "root:x:0:0::/root:/bin/bash\ndaemon:x:1:1::/:/bin/false\n"
		if present {
			users += "[alice]\nname=\"alice\"\ndesc=\"" + desc + "\"\n"
			passwd += "alice:x:1001:100:" + desc + ":/:/bin/false\n"
		}
		write("/var/local/emhttp/users.ini", users)
		write("/etc/passwd", passwd)
		write("/boot/config/passwd", passwd)
		write("/etc/shadow", "")
	}
	state(false, "")
	write("/var/local/emhttp/var.ini", "csrf_token=\"test-form\"")
	l, err := net.Listen("unix", n.socket)
	if err != nil {
		t.Fatal(err)
	}
	s := http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != "POST" || r.URL.Path != "/update" || r.URL.RawQuery != "" || r.ParseForm() != nil || r.PostForm.Get("csrf_token") != "test-form" || r.PostForm.Get("userName") != "alice" {
			t.Error("unexpected native form")
			w.WriteHeader(400)
			return
		}
		if ignore.Load() {
			return
		}
		switch r.Form.Get("cmdUserEdit") {
		case "Add", "Change":
			b := base64.StdEncoding.EncodeToString([]byte(secret))
			if r.Form.Get("userPassword") != b || r.Form.Get("userPasswordConf") != b {
				t.Error("invalid credential transfer")
				return
			}
			if r.Form.Get("cmdUserEdit") == "Add" {
				state(true, r.Form.Get("userDesc"))
			}
		case "Apply":
			state(true, r.Form.Get("userDesc"))
		case "Delete":
			if r.Form.Get("confirmDelete") != "on" {
				t.Error("missing confirmation")
			}
			state(false, "")
		default:
			t.Error("unexpected native operation")
		}
	})}
	go s.Serve(l)
	defer s.Close()
	users, err := n.Users(t.Context(), "")
	if err != nil || !slices.Equal(users.Items, []string{"root"}) {
		t.Fatal("service account in managed users")
	}
	if _, err = n.UserVersion(t.Context(), userCreate, "user:daemon"); err == nil {
		t.Fatal("service account accepted")
	}
	if _, err = n.UserVersion(t.Context(), userDelete, "user:root"); err == nil {
		t.Fatal("root delete accepted")
	}
	if _, err = n.ChangeUser(t.Context(), userCreate, "alice", "", secret); err == nil || calls.Load() != 0 {
		t.Fatal("missing grant dispatched")
	}
	for _, c := range []struct{ action, desc, secret string }{{userCreate, "first", secret}, {userUpdate, "edited", ""}, {userPassword, "", secret}, {userDelete, "", ""}} {
		ctx := WithGrant(t.Context(), c.action, []string{"user:alice"})
		ref, err := n.ChangeUser(ctx, c.action, "alice", c.desc, c.secret)
		if err != nil || ref.Ref == "" || strings.Contains(ref.Ref, secret) {
			t.Fatal("native verification failed", c.action, err)
		}
	}
	if calls.Load() != 4 {
		t.Fatal("unexpected native dispatch count")
	}
	ignore.Store(true)
	_, err = n.ChangeUser(WithGrant(t.Context(), userCreate, []string{"user:alice"}), userCreate, "alice", "first", secret)
	if err == nil || errors.Is(err, ErrNotApplied) {
		t.Fatal("ambiguous native acknowledgement misclassified")
	}
}
