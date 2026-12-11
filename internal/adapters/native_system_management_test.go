package adapters

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func systemFixtureFile(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	fixtureFile(t, path, data)
}
func systemFixture(t *testing.T) NativeSystem {
	n := NativeSystem{root: t.TempDir(), tool: mockTool(t)}
	systemFixtureFile(t, n.path("/etc/unraid-version"), "version=7.4.1")
	systemFixtureFile(t, n.path(systemVar), "fsState=Stopped\nmdState=STOPPED\nUSE_NTP=no\ntimeZone=UTC\n")
	systemFixtureFile(t, n.path("/proc/sys/kernel/random/boot_id"), "6bf431a4-f269-437f-80c8-75b1c15d42a8\n")
	systemFixtureFile(t, n.path(dynamixCFG), "[display]\nunit=\"C\"\n[console]\nkeyboard_layout=\"us\"\nscreen_blank=\"15\"\npersist_bash_history=\"0\"\n[notify]\nposition=\"center\"\n")
	return n
}
func TestNativeSystemSettings(t *testing.T) {
	cases := []struct {
		id, key, val, tool string
		args               []string
	}{
		{"system.console.settings.update", "screen_blank", "30", "/usr/bin/setterm", []string{"--term", "linux", "--blank=30", "--powersave", "off"}},
		{"system.php.settings.update", "display_errors", "1", "/etc/rc.d/rc.php-fpm", []string{"reload"}},
		{"system.notifications.settings.update", "position", "top-left", notificationTool, []string{"cron-init"}},
		{"system.syslog.settings.update", "log_size", "10M", "/usr/local/emhttp/webGui/scripts/rsyslog_config", nil},
		{"system.display.settings.update", "unit", "F", "", nil},
		{"system.language.update", "locale", "de_DE", "", nil},
		{"system.smtp.update", "port", "587", notificationTool, []string{"smtp-init"}},
	}
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			n := systemFixture(t)
			v := map[string]string{tc.key: tc.val}
			spec := systemConfig[tc.id]
			if tc.id == "system.language.update" {
				systemFixtureFile(t, n.path("/usr/local/emhttp/languages/de_DE/translations.txt"), "fixture")
			}
			calls := 0
			n.tool = func(ctx context.Context, cmd string, args ...string) (string, error) {
				if cmd != tc.tool || !slices.Equal(args, tc.args) {
					t.Fatalf("unexpected native settings command %q %q", cmd, args)
				}
				calls++
				if cmd == "/usr/bin/setterm" {
					systemFixtureFile(t, n.path("/sys/module/kernel/parameters/consoleblank"), "1800\n")
				}
				if tc.id == "system.smtp.update" {
					systemFixtureFile(t, n.path("/etc/ssmtp/ssmtp.conf"), "Mailhub=:587\n")
				}
				return "", nil
			}
			before, e := n.SystemVersion(t.Context(), tc.id, "host", v)
			if e != nil {
				t.Fatal(e)
			}
			if _, e := n.Manage(t.Context(), tc.id, "host", v); e == nil || calls != 0 {
				t.Fatal("missing native grant accepted")
			}
			ctx := WithGrant(t.Context(), tc.id, []string{"host"})
			if _, e := n.Manage(ctx, tc.id, "host", map[string]string{"bad": "x"}); !errors.Is(e, ErrNotApplied) {
				t.Fatal("invalid setting accepted")
			}
			ref, e := n.Manage(ctx, tc.id, "host", v)
			if e != nil || ref.Ref == "" {
				t.Fatalf("missing evidence: %v", e)
			}
			after, e := n.SystemVersion(t.Context(), tc.id, "host", v)
			if e != nil || before == after {
				t.Fatal("preflight generation did not track actual config")
			}
			b, e := n.getConfig(spec.path)
			if e != nil || parseINI(string(b))[spec.section][tc.key] != tc.val {
				t.Fatal("saved value not observed")
			}
			if spec.path == dynamixCFG && !strings.Contains(string(b), "keyboard_layout=\"us\"") {
				t.Fatal("unrelated key changed")
			}
			if (tc.tool != "") != (calls == 1) {
				t.Fatal("unexpected native apply count")
			}
		})
	}
}
func TestNativeSystemNotificationAndLogFiles(t *testing.T) {
	n := systemFixture(t)
	id := "Example event-42.notify"
	base := n.path("/tmp/notifications")
	for _, state := range []string{"archive", "unread"} {
		systemFixtureFile(t, filepath.Join(base, state, id), "event=\"Test\"\ndescription=\"a=b\"\n")
	}
	key := "notification:" + id
	list, e := n.NotificationRecords(t.Context(), id, "unread")
	if e != nil || len(list.Records) != 1 || list.Records[0].Values["description"] != "a=b" {
		t.Fatal("lost notification details")
	}
	if _, e := n.Manage(WithGrant(t.Context(), "system.notifications.hide", []string{key}), "system.notifications.hide", key, nil); e != nil {
		t.Fatal(e)
	}
	result, e := n.NotificationRecords(t.Context(), id, "unread")
	if e != nil || result.Records[0].Values["show"] != "0" {
		t.Fatal("visibility change was not observed")
	}
	action := "system.notifications.archive"
	ctx := WithGrant(t.Context(), action, []string{key})
	n.tool = func(ctx context.Context, path string, args ...string) (string, error) {
		if path != notificationTool || !slices.Equal(args, []string{"archive", id}) {
			t.Fatal("wrong notify argv")
		}
		return "", nil
	}
	if _, e := n.Manage(ctx, action, key, nil); e == nil {
		t.Fatal("acknowledgement without readback")
	}
	n.tool = func(context.Context, string, ...string) (string, error) {
		return "", os.Remove(filepath.Join(base, "unread", id))
	}
	if _, e := n.Manage(ctx, action, key, nil); e != nil {
		t.Fatal(e)
	}
	action = "system.notifications.delete"
	ctx = WithGrant(t.Context(), action, []string{key})
	if _, e := n.Manage(ctx, action, key, nil); e != nil {
		t.Fatal(e)
	}
	if _, e := n.notificationVersion(key); e == nil {
		t.Fatal("deleted notification remains")
	}
	log := n.path("/var/log/syslog")
	systemFixtureFile(t, log, strings.Repeat("A", 128<<10)+"last line\n")
	if e := os.Symlink(log, n.path("/var/log/link.log")); e != nil {
		t.Fatal(e)
	}
	logs, e := n.Logs(t.Context())
	if e != nil || len(logs.Items) != 1 {
		t.Fatal("symlink leaked into log listing")
	}
	data, e := n.Log(t.Context(), "runtime/syslog")
	if e != nil || !data.Truncated || !strings.HasSuffix(data.Text, "last line\n") {
		t.Fatal("incorrect log tail")
	}
	for _, id := range []string{"runtime/link.log", "runtime/../../etc/passwd", "flash/missing.log"} {
		if _, e := n.Log(t.Context(), id); e == nil {
			t.Fatal("unexpected log opened")
		}
	}
	zipname := "tower-syslog-20260101-1200.zip"
	systemFixtureFile(t, n.path("/usr/local/emhttp/"+zipname), "zip")
	action = "system.logs.delete"
	ctx = WithGrant(t.Context(), action, []string{"host"})
	if _, e := n.Manage(ctx, action, "host", map[string]string{"file": "syslog"}); !errors.Is(e, ErrNotApplied) {
		t.Fatal("live log deletion accepted")
	}
	if _, e := n.Manage(ctx, action, "host", map[string]string{"file": zipname}); e != nil {
		t.Fatal(e)
	}
	if _, e := os.Stat(log); e != nil {
		t.Fatal("active syslog affected")
	}
}
func TestNativeSystemClockPowerAndIdentification(t *testing.T) {
	n := systemFixture(t)
	clock := time.Unix(3600, 0).UTC()
	n.now = func() time.Time { return clock }
	n.tool = mockTool(t, toolReply{[]string{"/bin/date", "-s", clock.Format(time.RFC3339Nano)}, "", nil})
	ctx := WithGrant(t.Context(), "system.time.set", []string{"host"})
	if _, e := n.SetTime(ctx, clock); e != nil {
		t.Fatal(e)
	}
	file := n.path(systemVar)
	systemFixtureFile(t, file, "USE_NTP=yes\nmdState=STARTED\nfsState=Started\n")
	if _, e := n.SetTime(ctx, clock); !errors.Is(e, ErrNotApplied) {
		t.Fatal("manual clock set with NTP enabled")
	}
	for _, action := range []string{"system.reboot", "system.shutdown", "system.identification.update"} {
		if _, e := n.SystemVersion(t.Context(), action, "host", nil); !errors.Is(e, ErrNotApplied) {
			t.Fatal("active array accepted")
		}
	}
	systemFixtureFile(t, file, "USE_NTP=no\nmdState=STOPPED\nfsState=Stopped\nNAME=Tower\nSYS_MODEL=Test\n")
	for _, id := range []string{"system.reboot", "system.shutdown"} {
		op := strings.TrimPrefix(id, "system.")
		tool := "/sbin/reboot"
		if op == "shutdown" {
			tool = "/sbin/poweroff"
		}
		n.tool = mockTool(t, toolReply{[]string{tool, "-n"}, "", nil})
		ref, e := n.Manage(WithGrant(t.Context(), id, []string{"host"}), id, "host", map[string]string{"confirm": op})
		if !errors.Is(e, ErrPowerObservation) || !strings.HasPrefix(ref.Ref, "boot:") {
			t.Fatal("power dispatch lacks pending boot evidence")
		}
	}
	for _, tc := range []struct{ id, k, val, marker string }{{"system.identification.update", "COMMENT", "a & b", "changeNames"}, {"system.time.settings.update", "timeZone", "Asia/Shanghai", "setDateTime"}} {
		id := tc.id
		v := map[string]string{tc.k: tc.val}
		if tc.k == "COMMENT" {
			v[tc.k] = "a and b"
		}
		reset := false
		n.tool = func(ctx context.Context, cmd string, args ...string) (string, error) {
			if tc.k == "timeZone" && cmd == "/usr/bin/php" && slices.Equal(args, []string{"-d", "short_open_tag=1", resetTimezone}) {
				reset = true
				return "", nil
			}
			if cmd != emcmd || len(args) != 1 {
				t.Fatal("expected emcmd update")
			}
			params, e := url.ParseQuery(args[0])
			if e != nil || params.Get(tc.k) != v[tc.k] || params.Get(tc.marker) == "" {
				t.Fatal("incorrect form")
			}
			if tc.k == "COMMENT" {
				if params.Get("NAME") != "Tower" || params.Get("SYS_MODEL") != "Test" ||
					params.Get("server_name") != "localhost" || params.Get("server_addr") != "127.0.0.1" || !params.Has("server_https") {
					t.Fatal("incomplete identification form")
				}
				systemFixtureFile(t, n.path(ident), "NAME=Tower\nSYS_MODEL=Test\nCOMMENT="+v[tc.k]+"\n")
			}
			if tc.k == "timeZone" {
				if !reset || n.timezoneApplied(v[tc.k]) {
					t.Fatal("timezone change lacks reset or observed a stale zone")
				}
				if e := os.MkdirAll(n.path("/etc"), 0700); e != nil {
					t.Fatal(e)
				}
				if e := os.Symlink("/usr/share/zoneinfo/"+v[tc.k], n.path("/etc/localtime")); e != nil {
					t.Fatal(e)
				}
			}
			systemFixtureFile(t, file, "USE_NTP=no\nmdState=STOPPED\nfsState=Stopped\n"+tc.k+"="+v[tc.k]+"\n")
			return "", nil
		}
		if _, e := n.Manage(WithGrant(t.Context(), id, []string{"host"}), id, "host", v); e != nil {
			t.Fatal(e)
		}
	}
}
func TestNativeSystemAgentAndDiagnostics(t *testing.T) {
	n := systemFixture(t)
	base := n.path("/boot/config/plugins/dynamix/notifications")
	systemFixtureFile(t, filepath.Join(base, "agents-disabled", "Sample.sh"), "saved configuration")
	if e := os.MkdirAll(filepath.Join(base, "agents"), 0700); e != nil {
		t.Fatal(e)
	}
	n.tool = func(ctx context.Context, cmd string, args ...string) (string, error) {
		if cmd != "/usr/local/emhttp/webGui/scripts/agent" || !slices.Equal(args, []string{"enable", "Sample.sh"}) {
			t.Fatal("wrong agent command")
		}
		return "", os.Rename(filepath.Join(base, "agents-disabled", "Sample.sh"), filepath.Join(base, "agents", "Sample.sh"))
	}
	action := "system.notifications.agents.update"
	if _, e := n.Manage(WithGrant(t.Context(), action, []string{"host"}), action, "host", map[string]string{"agent": "Sample", "enabled": "yes"}); e != nil {
		t.Fatal(e)
	}
	if e := os.MkdirAll(n.path("/tmp"), 0700); e != nil {
		t.Fatal(e)
	}
	var private string
	n.tool = func(ctx context.Context, cmd string, args ...string) (string, error) {
		if cmd != "/usr/bin/unshare" || len(args) < 2 || !slices.Contains(args, "--mount") || slices.Contains(args, "--net") || !slices.Contains(args, "--pid") {
			t.Fatal("unexpected diagnostics options")
		}
		private = filepath.Join(args[len(args)-2], "output", args[len(args)-1])
		var b bytes.Buffer
		z := zip.NewWriter(&b)
		f, e := z.Create("tower/unraid-7.4.1.txt")
		if e != nil {
			t.Fatal(e)
		}
		_, _ = f.Write([]byte("7.4.1"))
		if e = z.Close(); e != nil {
			t.Fatal(e)
		}

		return "", os.WriteFile(private, b.Bytes(), 0600)
	}
	d, e := n.Diagnostics(t.Context())
	if e != nil || d.Filename != "diagnostics.zip" || !bytes.HasPrefix(d.Bytes, []byte("PK")) {
		t.Fatal("missing native diagnostic bundle")
	}
	for _, p := range []string{private, n.path("/boot/logs/" + filepath.Base(private))} {
		if _, e := os.Stat(p); !errors.Is(e, fs.ErrNotExist) {
			t.Fatal("temporary diagnostics survived")
		}
	}
}

func TestNativeSystemInfoOSRelease(t *testing.T) {
	n := systemFixture(t)
	systemFixtureFile(t, n.path("/proc/sys/kernel/hostname"), "guest")
	systemFixtureFile(t, n.path("/proc/uptime"), "120.1 96.2")
	systemFixtureFile(t, n.path("/etc/unraid-version"), "version=7.4.1")
	info, e := n.Info(t.Context())
	if e != nil || info.Hostname != "guest" || info.Uptime != 120 || info.UnraidVersion != "7.4.1" {
		t.Fatalf("unexpected native info %+v, %v", info, e)
	}
	if e := os.Remove(n.path("/etc/unraid-version")); e != nil {
		t.Fatal(e)
	}
	info, e = n.Info(t.Context())
	if e != nil || info.Hostname != "guest" || info.Uptime != 120 || info.UnraidVersion != "" {
		t.Fatal("optional release data broke hostname and uptime reads")
	}
}
func TestNativeSystemPowerMarkerAndScheduledEvidence(t *testing.T) {
	n := systemFixture(t)
	id := "system.reboot"
	ctx := WithGrant(t.Context(), id, []string{"host"})
	n.tool = mockTool(t, toolReply{[]string{"/sbin/reboot", "-n"}, "", nil})
	ref, e := n.Manage(ctx, id, "host", map[string]string{"confirm": "reboot", "safe_mode": "yes"})
	present, check := n.bootMarker()
	if !errors.Is(e, ErrPowerObservation) || !strings.HasSuffix(ref.Ref, ";safe=yes") || !present || check != nil {
		t.Fatal("safe mode intent not observed before dispatch")
	}
	id = "system.notifications.settings.update"
	ctx = WithGrant(t.Context(), id, []string{"host"})
	v := map[string]string{"status": "20 0 * * 1"}
	var materialize bool
	n.tool = func(_ context.Context, p string, args ...string) (string, error) {
		if p != notificationTool || !slices.Equal(args, []string{"cron-init"}) {
			t.Fatal("wrong schedule command")
		}
		if materialize {
			systemFixtureFile(t, n.path("/boot/config/plugins/dynamix/status-check.cron"), "# Native schedule\n20 0 * * 1 /native/statuscheck\n")
		}
		return "", nil
	}
	if _, e := n.Manage(ctx, id, "host", v); e == nil {
		t.Fatal("saved schedule without generated cron was confirmed")
	}
	materialize = true
	if _, e := n.Manage(ctx, id, "host", v); e != nil {
		t.Fatal(e)
	}
}
func TestNativeSystemLogArchivesAndRemoteFolder(t *testing.T) {
	n := systemFixture(t)
	var b bytes.Buffer
	zipped := gzip.NewWriter(&b)
	if _, e := zipped.Write([]byte("archived line\n")); e != nil {
		t.Fatal(e)
	}
	if e := zipped.Close(); e != nil {
		t.Fatal(e)
	}
	systemFixtureFile(t, n.path("/var/log/syslog.1.gz"), b.String())
	systemFixtureFile(t, n.path("/boot/config/rsyslog.cfg"), "local_server=1\nserver_folder=/mnt/user/logs\n")
	systemFixtureFile(t, n.path("/mnt/user/logs/syslog-router.log"), "remote fixture")
	systemFixtureFile(t, n.path("/mnt/user/logs/other.log"), "unrelated")
	for id, want := range map[string]string{"runtime/syslog.1.gz": "archived line\n", "remote/syslog-router.log": "remote fixture"} {
		got, e := n.Log(t.Context(), id)
		if e != nil || got.Text != want {
			t.Fatal("incorrect decoded log")
		}
	}
	if _, e := n.Log(t.Context(), "remote/other.log"); e == nil {
		t.Fatal("unrelated share content returned")
	}
	rows, e := n.Logs(t.Context())
	if e != nil || len(rows.Items) != 2 {
		t.Fatal("wrong scoped log inventory")
	}
}

func TestNativeSystemConsoleHistoryReadsActualFiles(t *testing.T) {
	n := systemFixture(t)
	v := map[string]string{"persist_bash_history": "1"}
	ctx := WithGrant(t.Context(), "system.console.settings.update", []string{"host"})
	n.tool = func(context.Context, string, ...string) (string, error) { return "", nil }
	if _, e := n.Manage(ctx, "system.console.settings.update", "host", v); e == nil {
		t.Fatal("helper acknowledgement without history was accepted")
	}
	systemFixtureFile(t, n.path("/boot/config/history/bash_history"), "fixture")
	if e := os.MkdirAll(n.path("/root"), 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.Symlink("/boot/config/history/bash_history", n.path("/root/.bash_history")); e != nil {
		t.Fatal(e)
	}
	if _, e := n.Manage(ctx, "system.console.settings.update", "host", v); e != nil {
		t.Fatal(e)
	}
}

func TestNativeSystemManualModePostsRequiredLocalDateTime(t *testing.T) {
	n := systemFixture(t)
	id := "system.time.settings.update"
	ctx := WithGrant(t.Context(), id, []string{"host"})
	file := n.path(systemVar)
	systemFixtureFile(t, file, "timeZone=America/Los_Angeles\nUSE_NTP=yes\n")
	n.now = func() time.Time { return time.Date(2026, 7, 10, 2, 3, 4, 0, time.UTC) }
	n.tool = func(ctx context.Context, cmd string, args ...string) (string, error) {
		if cmd == "/etc/rc.d/rc.ntpd" && slices.Equal(args, []string{"status"}) {
			return "NTP server daemon is not running.", errors.New("stopped")
		}
		if cmd != emcmd || len(args) != 1 {
			t.Fatal("unexpected native command")
		}
		form, err := url.ParseQuery(args[0])
		if err != nil || form.Get("setDateTime") != "apply" || form.Get("USE_NTP") != "no" ||
			form.Get("timeZone") != "America/Los_Angeles" || form.Get("newDateTime") != "2026-07-09 19:03:04" {
			t.Fatal("missing or incorrect local date and time for manual mode")
		}
		systemFixtureFile(t, file, "timeZone=America/Los_Angeles\nUSE_NTP=no\n")
		return "", nil
	}
	if ref, err := n.Manage(ctx, id, "host", map[string]string{"USE_NTP": "no"}); err != nil || ref.Ref == "" {
		t.Fatalf("manual mode not verified: %v", err)
	}
	systemFixtureFile(t, file, "timeZone=invalid/missing\nUSE_NTP=yes\n")
	n.tool = mockTool(t)
	if _, err := n.Manage(ctx, id, "host", map[string]string{"USE_NTP": "no"}); !errors.Is(err, ErrNotApplied) {
		t.Fatalf("unusable zone accepted: %v", err)
	}
}

func TestNativeSystemIdentificationRequiresSavedAndLiveName(t *testing.T) {
	n := systemFixture(t)
	req := map[string]string{"NAME": "Tower2"}
	systemFixtureFile(t, n.path(ident), "NAME=Tower\n")
	systemFixtureFile(t, n.path("/proc/sys/kernel/hostname"), "Tower2\n")
	if n.identificationApplied(req) {
		t.Fatal("unpersisted rename reported as applied")
	}
	systemFixtureFile(t, n.path(ident), "NAME=Tower2\n")
	systemFixtureFile(t, n.path("/proc/sys/kernel/hostname"), "Tower\n")
	if n.identificationApplied(req) {
		t.Fatal("stale kernel hostname reported as applied")
	}
	systemFixtureFile(t, n.path("/proc/sys/kernel/hostname"), "Tower2\n")
	if !n.identificationApplied(req) {
		t.Fatal("expected the saved and kernel hostname to match")
	}
}
