package adapters

import (
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

func TestNativeShareAccessBindsAllUserIndices(t *testing.T) {
	root, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	n := &NativeIdentity{root: root}
	write := func(p, data string) {
		p = n.path(p)
		if e := os.MkdirAll(filepath.Dir(p), 0700); e != nil {
			t.Fatal(e)
		}
		if e := os.WriteFile(p, []byte(data), 0600); e != nil {
			t.Fatal(e)
		}
	}
	users := "[root]\nname=root\nidx=0\n[alice]\nname=alice\nidx=1\n[bob]\nname=bob\nidx=2\n"
	write("/var/local/emhttp/users.ini", users)
	write("/var/local/emhttp/var.ini", "shareSMBEnabled=yes")
	sec := "[a]\nsecurity=private\nexport=e\nreadList=bob\nwriteList=\n[b]\nsecurity=secure\nexport=e\nwriteList=bob\n"
	write("/var/local/emhttp/sec.ini", sec)
	write("/boot/config/shares/a.cfg", "shareSecurity=private\n")
	forms, e := n.accessForms("alice", []string{"a", "b"}, "write")
	if e != nil || len(forms) != 2 {
		t.Fatal(e)
	}
	if forms[0].Get("userAccess.2") != "read-only" || forms[1].Get("userAccess.2") != "read-write" || forms[0].Get("userAccess.1") != "read-write" {
		t.Fatal("unrelated user's grant would change")
	}
	if _, e = n.accessForms("alice", []string{"a", "b"}, "none"); e == nil {
		t.Fatal("accepted impossible permission on secure share")
	}
	if _, e = n.accessForms("root", []string{"a"}, "read"); e == nil {
		t.Fatal("root share access allowed")
	}
	before, e := n.AccessVersion(t.Context(), "share:a")
	if e != nil {
		t.Fatal(e)
	}
	write("/var/local/emhttp/users.ini", users+"[newuser]\nname=newuser\nidx=3")
	after, e := n.AccessVersion(t.Context(), "share:a")
	if e != nil || after == before {
		t.Fatal("native index change did not invalidate preflight")
	}
	_, e = n.publishAccess(t.Context(), "alice", []string{"a", "missing"}, "write")
	if !errors.Is(e, ErrNotApplied) {
		t.Fatal("missing target was not caught before publish")
	}
}

func TestNativeShareAccessPublishesAndAppliesBothShares(t *testing.T) {
	requireNativeFilesystem(t)
	root, e := os.MkdirTemp("/tmp", "identity-acl-")
	if e != nil {
		t.Fatal(e)
	}
	defer os.RemoveAll(root)
	n := &NativeIdentity{root: root, socket: filepath.Join(root, "sock")}
	write := func(p, data string) {
		p = n.path(p)
		if e := os.MkdirAll(filepath.Dir(p), 0700); e != nil {
			t.Fatal(e)
		}
		if e := os.WriteFile(p, []byte(data), 0600); e != nil {
			t.Fatal(e)
		}
	}
	users := "[root]\nname=root\nidx=0\n[alice]\nname=alice\nidx=1\n[bob]\nname=bob\nidx=2\n"
	write("/var/local/emhttp/users.ini", users)
	write("/var/local/emhttp/var.ini", "shareSMBEnabled=yes\ncsrf_token=test")
	write("/etc/passwd", "alice:x:1000:100::/:/bin/false\n")
	write("/etc/shadow", "")
	state := func(a, b string) string {
		return "[a]\nsecurity=private\nexport=e\nreadList=bob\nwriteList=" + a + "\n[b]\nsecurity=private\nexport=e\nreadList=bob\nwriteList=" + b + "\n"
	}
	write("/var/local/emhttp/sec.ini", state("", ""))
	for _, id := range []string{"a", "b", "other"} {
		write("/boot/config/shares/"+id+".cfg", "shareSecurity=private\nshareReadList=bob\n")
	}
	other := n.path("/boot/config/shares/other.cfg")
	if e := os.Chmod(other, 0640); e != nil {
		t.Fatal(e)
	}
	otherBefore, e := os.Stat(other)
	if e != nil {
		t.Fatal(e)
	}
	if e := os.Chmod(n.path(shareDir), 0750); e != nil {
		t.Fatal(e)
	}
	var calls atomic.Int32
	l, e := net.Listen("unix", n.socket)
	if e != nil {
		t.Fatal(e)
	}
	s := http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ParseForm() != nil || r.Form.Get("userAccess.1") != "read-write" || r.Form.Get("userAccess.2") != "read-only" || r.Form.Get("changeShareAccess") != "Apply" {
			t.Error("invalid ACL request")
			return
		}
		switch r.Form.Get("shareName") {
		case "a":
			write("/var/local/emhttp/sec.ini", state("alice", ""))
		case "b":
			write("/var/local/emhttp/sec.ini", state("alice", "alice"))
		default:
			t.Error("unrelated target")
		}
		calls.Add(1)
	})}
	go s.Serve(l)
	defer s.Close()
	grant := WithGrant(t.Context(), "identity.share_access.update", []string{"user:alice", "share:a"})
	if _, e = n.ShareAccess(grant, "alice", []string{"a", "b"}, "write"); e == nil || calls.Load() != 0 {
		t.Fatal("missing second share grant dispatched")
	}
	grant = WithGrant(t.Context(), "identity.share_access.update", []string{"user:alice", "share:a", "share:b"})
	ref, e := n.ShareAccess(grant, "alice", []string{"a", "b"}, "write")
	if e != nil || ref.Ref == "" || calls.Load() != 2 {
		t.Fatal("missing live and persistent native readback", e)
	}
	otherAfter, e := os.Stat(other)
	if e != nil || !os.SameFile(otherBefore, otherAfter) || otherAfter.Mode().Perm() != 0640 {
		t.Fatal("unrelated share inode or mode changed")
	}
	dir, e := os.Stat(n.path(shareDir))
	if e != nil || dir.Mode().Perm() != 0750 {
		t.Fatal("shared config directory permissions changed")
	}
}
