package adapters

import (
	"context"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func putServiceFixture(t *testing.T, n NativeNetwork, path, text string) {
	t.Helper()
	p := n.path(path)
	if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestNativeNetworkSMBService(t *testing.T) {
	n := NativeNetwork{root: t.TempDir()}
	put := func(p, s string) { putServiceFixture(t, n, p, s) }
	put("/var/local/emhttp/var.ini", "shareSMBEnabled=no\nfsState=Started\n")
	changes := 0
	listener := ""
	n.run = func(_ context.Context, path string, args ...string) (string, error) {
		switch path {
		case "/sbin/ss":
			if !slices.Equal(args, []string{"-H", "-ltnp", "sport", "=", ":445"}) {
				t.Fatalf("unexpected ss args %q", args)
			}
			return listener, nil
		case emcmd:
			if len(args) != 1 {
				t.Fatal(args)
			}
			v, err := url.ParseQuery(args[0])
			if err != nil || len(v) != 3 || v.Get("shareSMBEnabled") != "yes" || v.Get("hideDotFiles") != "yes" || v.Get("changeShare") != "Apply" {
				t.Fatalf("unexpected form %s", args)
			}
			changes++
			put("/var/local/emhttp/var.ini", "shareSMBEnabled=yes\nhideDotFiles=yes\nfsState=Stopped\n")
			put("/boot/config/ident.cfg", "hideDotFiles=yes\n")
			put("/boot/config/share.cfg", "shareSMBEnabled=yes\n")
			put("/etc/samba/smb-names.conf", "hide dot files = yes\nserver multi channel support = no\ndisable netbios = Yes\n")
			listener = "LISTEN 0 32 0.0.0.0:445 0.0.0.0:* users:((\"smbd\",pid=123,fd=9))"
			return "", nil
		default:
			t.Fatalf("unexpected command %s", path)
			return "", nil
		}
	}
	fields := map[string]string{"shareSMBEnabled": "yes", "hideDotFiles": "yes"}
	ctx := WithGrant(t.Context(), smbServiceAction, []string{"host"})
	if _, err := n.ServiceVersion(ctx, smbServiceAction); err == nil {
		t.Fatal("preflight accepted running array")
	}
	if _, err := n.UpdateService(ctx, smbServiceAction, fields); !errors.Is(err, ErrNotApplied) {
		t.Fatal(err)
	}
	put("/var/local/emhttp/var.ini", "shareSMBEnabled=no\nfsState=Stopped\n")
	before, err := n.ServiceVersion(ctx, smbServiceAction)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := n.UpdateService(t.Context(), smbServiceAction, fields); err == nil || changes != 0 {
		t.Fatal("wrote without grant")
	}
	if _, err := n.UpdateService(ctx, smbServiceAction, map[string]string{"unknown": "yes"}); !errors.Is(err, ErrNotApplied) || changes != 0 {
		t.Fatal("wrote unsupported field")
	}
	got, err := n.UpdateService(ctx, smbServiceAction, fields)
	if err != nil || changes != 1 || !strings.HasSuffix(got.Ref, ":listening=true") {
		t.Fatalf("%+v %v %d", got, err, changes)
	}
	if _, err := n.UpdateService(ctx, smbServiceAction, fields); err != nil || changes != 1 {
		t.Fatal("restarted unchanged service", err)
	}
	if after, err := n.ServiceVersion(ctx, smbServiceAction); err != nil || after == before {
		t.Fatal("version", err)
	}
}

func TestNativeNetworkNFSService(t *testing.T) {
	n := NativeNetwork{root: t.TempDir()}
	put := func(p, s string) { putServiceFixture(t, n, p, s) }
	put("/var/local/emhttp/var.ini", "shareNFSEnabled=yes\nfsState=Started\n")
	put("/boot/config/share.cfg", "shareNFSEnabled=yes\n")
	put("/etc/default/nfs", "RPC_NFSD_VERS=\"\"\nRPC_NFSD_COUNT=\"8\"\n")
	put("/proc/fs/nfs/threads", "8\n")
	put("/proc/fs/nfs/versions", "+3 +4 +4.1\n")
	put("/proc/fs/nfs/portlist", "udp 2049\ntcp 2049\n")
	put("/var/lib/nfs/etab", "/mnt/user/example *(ro)\n")
	calls := 0
	updateKernel := false
	n.run = func(_ context.Context, path string, args ...string) (string, error) {
		if path != nfsSettingsScript || !slices.Equal(args, []string{"apply", "-N 4", "8"}) {
			t.Fatalf("unexpected %s %q", path, args)
		}
		calls++
		put("/boot/config/default/nfs", "RPC_NFSD_VERS=\"-N 4\"\nRPC_NFSD_COUNT=\"8\"\n")
		if updateKernel {
			put("/proc/fs/nfs/versions", "+3 -4 -4.1\n")
		}
		return "", nil
	}
	ctx := WithGrant(t.Context(), nfsServiceAction, []string{"host"})
	if _, err := n.UpdateService(ctx, nfsServiceAction, map[string]string{"nfs_threads": "9"}); !errors.Is(err, ErrNotApplied) || calls != 0 {
		t.Fatal("invalid thread count dispatched")
	}
	if _, err := n.UpdateService(ctx, nfsServiceAction, map[string]string{"fuse_remember": "0", "shareNFSEnabled": "no"}); !errors.Is(err, ErrNotApplied) || calls != 0 {
		t.Fatal("disabled FUSE setting dispatched", err)
	}
	fields := map[string]string{"nfs_version": "3"}
	short, cancel := context.WithTimeout(ctx, 15*time.Millisecond)
	defer cancel()
	if _, err := n.UpdateService(short, nfsServiceAction, fields); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("mismatched kernel accepted", err)
	}
	updateKernel = true
	got, err := n.UpdateService(ctx, nfsServiceAction, fields)
	if err != nil || calls != 2 || !strings.HasSuffix(got.Ref, ":listening=true") {
		t.Fatalf("%+v %d %v", got, calls, err)
	}
}

func TestNativeNetworkFTPService(t *testing.T) {
	n := NativeNetwork{root: t.TempDir()}
	put := func(p, s string) { putServiceFixture(t, n, p, s) }
	put("/etc/vsftpd.conf", "anonymous_enable=NO\nlocal_enable=YES\nuserlist_enable=YES\nuserlist_deny=NO\nuserlist_file=/boot/config/vsftpd.user_list\n")
	line := "ftp stream tcp nowait root /usr/sbin/tcpd vsftpd\n"
	put("/etc/inetd.conf", "#"+line)
	put("/boot/config/vsftpd.user_list", "alice\n")
	put("/var/local/emhttp/users.ini", "[root]\nname=root\n[alice]\nname=alice\n[bob]\nname=bob\n")
	calls := 0
	owner := ""
	requested := "alice"
	n.run = func(_ context.Context, path string, args ...string) (string, error) {
		if path == "/sbin/ss" {
			if owner == "" {
				return "", nil
			}
			return "LISTEN 0 32 *:21 *:* users:((\"" + owner + "\",pid=432,fd=3))", nil
		}
		if path != ftpUsersScript || !slices.Equal(args, []string{"1", requested}) {
			t.Fatalf("unexpected command %s %q", path, args)
		}
		calls++
		put("/etc/inetd.conf", line)
		put("/boot/config/vsftpd.user_list", strings.ReplaceAll(requested, " ", "\n")+"\n")
		owner = "inetd"
		return "", nil
	}
	ctx := WithGrant(t.Context(), ftpServiceAction, []string{"host"})
	for _, users := range []string{"root", "unknown", "alice alice", "alice;bob"} {
		if _, err := n.UpdateService(ctx, ftpServiceAction, map[string]string{"enabled": "yes", "users": users}); !errors.Is(err, ErrNotApplied) {
			t.Fatal("invalid user", users, err)
		}
	}
	owner = "other"
	if _, err := n.UpdateService(ctx, ftpServiceAction, map[string]string{"enabled": "yes"}); !errors.Is(err, ErrNotApplied) || calls != 0 {
		t.Fatal("listener collision", err)
	}
	owner = ""
	got, err := n.UpdateService(ctx, ftpServiceAction, map[string]string{"enabled": "yes"})
	if err != nil || calls != 1 || !strings.HasSuffix(got.Ref, ":listening=true") {
		t.Fatal("preserve users", got, err)
	}
	requested = "bob alice"
	if _, err := n.UpdateService(ctx, ftpServiceAction, map[string]string{"enabled": "yes", "users": "bob alice"}); err != nil || calls != 2 {
		t.Fatal("replace users", err)
	}
}

func TestNativeNetworkNFSDisableVerifiesExportRemoval(t *testing.T) {
	n := NativeNetwork{root: t.TempDir()}
	put := func(p, s string) { putServiceFixture(t, n, p, s) }
	put("/etc/default/nfs", "RPC_NFSD_COUNT=8\nRPC_NFSD_VERS=\n")
	put("/var/local/emhttp/var.ini", "fsState=Started\nshareNFSEnabled=yes\n")
	put("/var/lib/nfs/etab", "/mnt/user/fixture *(ro)\n")
	clearExports := false
	n.run = func(_ context.Context, tool string, args ...string) (string, error) {
		if tool != emcmd || !slices.Equal(args, []string{"changeShare=Apply&shareNFSEnabled=no"}) {
			t.Fatal("unexpected service form")
		}
		put("/var/local/emhttp/var.ini", "fsState=Started\nshareNFSEnabled=no\n")
		put("/boot/config/share.cfg", "shareNFSEnabled=no\n")
		if clearExports {
			put("/var/lib/nfs/etab", "")
		}
		return "", nil
	}
	ctx := WithGrant(t.Context(), nfsServiceAction, []string{"host"})
	short, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	fields := map[string]string{"shareNFSEnabled": "no"}
	if _, err := n.UpdateService(short, nfsServiceAction, fields); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("accepted stale exports", err)
	}
	clearExports = true
	ref, err := n.UpdateService(ctx, nfsServiceAction, fields)
	if err != nil || !strings.HasSuffix(ref.Ref, "listening=false") {
		t.Fatal(ref, err)
	}
}
