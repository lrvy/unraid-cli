package adapters

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestNativeNetworkADJoinLeave(t *testing.T) {
	root, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	n := NativeNetwork{root: root}
	putServiceFixture(t, n, ident, "SECURITY=ads\nDOMAIN=lab.test\nDOMAIN_SHORT=LAB\n")
	putServiceFixture(t, n, "/var/local/emhttp/var.ini", "shareSMBEnabled=ads\nNAME=example\njoinStatus=Not joined\n")
	putServiceFixture(t, n, "/etc/samba/smb-names.conf", "security = ADS\nnetbios name = example\nrealm = LAB.TEST\nworkgroup = LAB\n")
	putServiceFixture(t, n, machineTrustDB, "local-database")
	nativeWrites := 0
	exists := false
	const password = "fixture-value-only"
	n.adTool = func(ctx context.Context, pw string, args ...string) (string, error) {
		if slices.Contains(args, password) {
			t.Fatal("credential put in arguments")
		}
		if args[0] != "ads" {
			t.Fatalf("unknown operation %q", args)
		}
		if args[1] == "info" {
			return "LDAP server name: dc.lab.test\nRealm: LAB.TEST", nil
		}
		for _, v := range []string{"-S", "dc.lab.test"} {
			if !slices.Contains(args, v) {
				t.Fatal("controller changed")
			}
		}
		if args[1] == "testjoin" {
			if exists {
				return "Join is OK", nil
			}
			return "", errTarget
		}
		if pw != password || !slices.Contains(args, "operator@LAB.TEST") || slices.Contains(args, "LAB/operator") {
			t.Fatal("incorrect protected channel")
		}
		switch args[1] {
		case "search":
			if args[2] != "(&(objectClass=computer)(sAMAccountName=EXAMPLE$))" {
				t.Fatal("unscoped LDAP read")
			}
			if exists {
				return "Got 1 replies\n\nsAMAccountName: EXAMPLE$", nil
			}
			return "Got 0 replies", nil
		case "join", "leave":
			nativeWrites++
			exists = args[1] == "join"
			putServiceFixture(t, n, machineTrustDB, args[1]+"-database")
			return "accepted", nil
		}
		return "", errTarget
	}
	n.run = func(ctx context.Context, cmd string, args ...string) (string, error) {
		if cmd == emcmd {
			if !slices.Equal(args, []string{"cmdStatus=Apply"}) {
				t.Fatal("invalid public status refresh")
			}
			status := "Not joined"
			if exists {
				status = "Joined"
			}
			putServiceFixture(t, n, "/var/local/emhttp/var.ini", "shareSMBEnabled=ads\nNAME=example\njoinStatus="+status+"\n")
			return "", nil
		}
		if cmd != tdbBackup || len(args) != 4 || args[0] != "-r" || args[1] != "-s" {
			t.Fatal("invalid backup call", args)
		}
		b, e := os.ReadFile(args[3])
		if e != nil {
			return "", e
		}
		return "", os.WriteFile(args[3]+args[2], b, 0600)
	}
	for _, action := range []string{adJoin, adLeave} {
		ctx := WithGrant(t.Context(), action, []string{"host"})
		if _, e := n.ChangeAD(t.Context(), action, "LAB.TEST", "operator", password); e == nil {
			t.Fatal("missing grant accepted")
		}
		if _, e := n.ChangeAD(ctx, action, "elsewhere.test", "operator", password); !errors.Is(e, ErrNotApplied) {
			t.Fatal("unbound realm accepted")
		}
		if _, e := n.ADVersion(ctx, "LAB.TEST"); e != nil {
			t.Fatal(e)
		}
		ref, e := n.ChangeAD(ctx, action, "LAB.TEST", "operator", password)
		if e != nil || !strings.HasPrefix(ref.Ref, "ad:LAB.TEST:EXAMPLE:") || strings.Contains(ref.Ref, password) {
			t.Fatal("missing sanitized evidence", e)
		}
		wantUI := "not_joined"
		if action == adJoin {
			wantUI = "joined"
		}
		if ref.Values["webui_state"] != wantUI {
			t.Fatal("stale public membership flag", ref.Values)
		}
		active, e := os.ReadFile(n.path(machineTrustDB))
		if e != nil {
			t.Fatal(e)
		}
		saved, e := os.ReadFile(n.path(bootTrustDB))
		if e != nil || string(active) != string(saved) {
			t.Fatal("machine trust not persisted")
		}
	}
	if nativeWrites != 2 {
		t.Fatal("incorrect native write count")
	}
}
