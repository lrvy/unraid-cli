package adapters

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
)

const systemSecretRef = "6bf431a4-f269-437f-80c8-75b1c15d42a8"

func TestNativeSystemProtectedSettings(t *testing.T) {
	n := systemFixture(t)
	const pw = "synthetic-only-value"
	n.encodePassword = func(_ context.Context, s string) (string, error) {
		if s != pw {
			t.Fatal("wrong input provided to encoder")
		}
		return "protectedValue", nil
	}
	action := "system.smtp.update"
	ctx := WithGrant(t.Context(), action, []string{"host"})
	v := map[string]string{"credential_ref": systemSecretRef, "AuthMethod": "login", "AuthUser": "example"}
	n.tool = func(_ context.Context, path string, args ...string) (string, error) {
		if path != notificationTool || !slices.Equal(args, []string{"smtp-init"}) {
			t.Fatal("wrong smtp initializer")
		}
		systemFixtureFile(t, n.path("/etc/ssmtp/ssmtp.conf"), "AuthPass="+pw+"\nAuthUser=example\n")
		return "", nil
	}
	if _, e := n.ManageSecret(t.Context(), action, v, pw); e == nil {
		t.Fatal("ungranted SMTP config write accepted")
	}
	ref, e := n.ManageSecret(ctx, action, v, pw)
	if e != nil || strings.Contains(ref.Ref, pw) {
		t.Fatal("SMTP observation failed")
	}
	b, _ := n.getConfig(dynamixCFG)
	if strings.Contains(string(b), pw) || strings.Contains(string(b), systemSecretRef) || parseINI(string(b))["ssmtp"]["AuthPass"] != "protectedValue" {
		t.Fatal("write-only SMTP material mishandled")
	}
	action = "system.notifications.agents.update"
	ctx = WithGrant(t.Context(), action, []string{"host"})
	v = map[string]string{"agent": "Sample", "enabled": "no", "credential_ref": systemSecretRef}
	systemFixtureFile(t, n.path("/usr/local/emhttp/plugins/dynamix/agents/Sample.xml"), "<Agent><Name>Sample</Name><Variables><Variable Default=\"\">ENDPOINT</Variable><Variable Default=\"$SUBJECT\">TITLE</Variable></Variables><Script><![CDATA[#!/bin/bash\n{0}\n]]></Script></Agent>")
	if _, e := n.SystemVersion(ctx, action, "host", v); e != nil {
		t.Fatal("unable to plan first-time agent config")
	}
	if _, e := n.ManageSecret(ctx, action, v, "{\"undeclared\":\"value\"}"); !errors.Is(e, ErrNotApplied) {
		t.Fatal("undeclared template variable accepted")
	}
	ref, e = n.ManageSecret(ctx, action, v, "{\"ENDPOINT\":\"literal$HOME\"}")
	if e != nil || strings.Contains(ref.Ref, "literal") {
		t.Fatalf("agent configuration failed: %v", e)
	}
	b, e = os.ReadFile(n.path("/boot/config/plugins/dynamix/notifications/agents-disabled/Sample.sh"))
	if e != nil || !strings.Contains(string(b), "ENDPOINT=\"literal\\$HOME\"") || !strings.Contains(string(b), "TITLE=\"$SUBJECT\"") {
		t.Fatal("agent variables did not match template semantics")
	}
}
func TestNativeSystemPTPReadback(t *testing.T) {
	n := systemFixture(t)
	action := "system.time.settings.update"
	ctx := WithGrant(t.Context(), action, []string{"host"})
	v := map[string]string{"PTP_SYNC": "yes", "PTP_MODE": "multicast", "PTP_TRANSPORT": "UDPv4", "PTP_CLOCK": "software", "PTP_PORT": "eth0", "NTP_POLL": "5"}
	if _, e := n.Manage(ctx, action, "host", v); !errors.Is(e, ErrNotApplied) {
		t.Fatal("missing PTP interface accepted")
	}
	if e := os.MkdirAll(n.path("/sys/class/net/eth0"), 0755); e != nil {
		t.Fatal(e)
	}
	live := false
	n.tool = func(_ context.Context, cmd string, args ...string) (string, error) {
		switch cmd {
		case emcmd:
			systemFixtureFile(t, n.path(systemVar), "USE_NTP=yes\nmdState=STOPPED\nfsState=Stopped\n")
		case "/etc/rc.d/rc.ntpd":
			if !slices.Equal(args, []string{"status"}) {
				t.Fatal("wrong ntpd operation")
			}
			return "NTP server daemon is currently running.", nil
		case ptpdService:
			if slices.Equal(args, []string{"restart"}) {
				live = true
			} else if live && slices.Equal(args, []string{"status"}) {
				return "PTP server daemon is currently running.", nil
			} else {
				t.Fatal("unexpected PTP command")
			}
		default:
			t.Fatal("unexpected native command")
		}
		return "", nil
	}
	if _, e := n.Manage(ctx, action, "host", v); e != nil {
		t.Fatal(e)
	}
	b, e := n.getConfig(dynamixCFG)
	cfg := parseINI(string(b))
	if e != nil || cfg["PTP"]["SYNC"] != "yes" || cfg["NTP"]["POLL"] != "5" || !live {
		t.Fatal("PTP state not observed")
	}
}
