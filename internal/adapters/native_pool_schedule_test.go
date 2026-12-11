package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestPoolScheduleNative(t *testing.T) {
	zero := 0
	for _, tc := range []struct {
		fs, op        string
		request       PoolSchedule
		cron, command string
	}{
		{"btrfs", "balance", PoolSchedule{Mode: "hourly", Interval: 3, Usage: &zero}, "0 */3 * * *", "btrfs_balance start /mnt/cache -dusage=0"},
		{"btrfs", "scrub", PoolSchedule{Mode: "weekly", Minute: 5, Hour: 22, Day: 6}, "5 22 * * 6", "btrfs_scrub start /mnt/cache -r"},
		{"zfs", "scrub", PoolSchedule{Mode: "monthly", Minute: 25, Hour: 2, DayOfMonth: 11}, "25 2 11 * *", "zfs_scrub start cache"},
	} {
		t.Run(tc.fs+"_"+tc.op, func(t *testing.T) {
			f := newPoolFixture(t, tc.fs)
			action := "storage.pool." + tc.fs + "." + tc.op + ".schedule.update"
			ctx := WithGrant(t.Context(), action, []string{"pool:cache"})
			root, e := filepath.EvalSymlinks(f.root)
			if e != nil {
				t.Fatal(e)
			}
			f.n.diskAdminRoot = root
			cfg := filepath.Join(root, "boot/config/plugins/dynamix/dynamix.cfg")
			for _, dir := range []string{filepath.Dir(cfg), filepath.Join(root, "etc/cron.d")} {
				if e = os.MkdirAll(dir, 0700); e != nil {
					t.Fatal(e)
				}
			}
			fixtureFile(t, cfg, "[other]\npolicy=\"do-not-modify\"\n")
			job := tc.op + "_cache"
			frag := filepath.Join(filepath.Dir(cfg), job+".cron")
			installed := filepath.Join(root, "etc/cron.d/root")
			header := "# Generated " + tc.fs + " " + tc.op + " cache schedule:"
			cmd := "/usr/local/emhttp/plugins/dynamix/scripts/" + tc.command
			var calls int
			wrong := false
			f.n.tool = func(ctx context.Context, prog string, a ...string) (string, error) {
				if prog != "/usr/bin/php" {
					return f.tool(ctx, prog, a...)
				}
				calls++
				if len(a) != 7 || !slices.Equal(a[:5], []string{"-d", "short_open_tag=1", "-r", schedulerPHP, "--"}) || a[6] != "/usr/local/emhttp/webGui/include/update."+tc.fs+".php" {
					t.Fatal("PHP invocation", a)
				}
				var post map[string]string
				if e := json.Unmarshal([]byte(a[5]), &post); e != nil {
					t.Fatal(e)
				}
				if post["mode"] == "0" {
					if e := os.Remove(frag); e != nil && !errors.Is(e, os.ErrNotExist) {
						t.Fatal(e)
					}
					fixtureFile(t, installed, "# unrelated task\n0 4 * * * /bin/true\n")
					return "", nil
				}
				if post["#job"] != job+";"+cmd {
					t.Fatal(post["#job"])
				}
				body := header + "\n" + tc.cron + " " + cmd + " &> /dev/null\n\n"
				fixtureFile(t, frag, body)
				if !wrong {
					fixtureFile(t, installed, body+"# unrelated task\n0 4 * * * /bin/true\n")
				}
				return "", nil
			}
			if _, e := f.n.PoolScheduleVersion(t.Context(), action, "cache", tc.request); e == nil {
				t.Fatal("accepted missing scope")
			}
			v, e := f.n.PoolScheduleVersion(ctx, action, "cache", tc.request)
			if e != nil {
				t.Fatal(e)
			}
			fixtureFile(t, cfg, "[other]\npolicy=\"drift\"\n")
			if _, e = f.n.SetPoolSchedule(ctx, action, "cache", v, tc.request); !errors.Is(e, ErrNotApplied) || calls != 0 {
				t.Fatalf("stale schedule applied %v %d", e, calls)
			}
			v, e = f.n.PoolScheduleVersion(ctx, action, "cache", tc.request)
			if e != nil {
				t.Fatal(e)
			}
			wrong = true
			if _, e = f.n.SetPoolSchedule(ctx, action, "cache", v, tc.request); e == nil {
				t.Fatal("accepted uninstalled fragment")
			}
			v, e = f.n.PoolScheduleVersion(ctx, action, "cache", tc.request)
			if e != nil {
				t.Fatal(e)
			}
			wrong = false
			ref, e := f.n.SetPoolSchedule(ctx, action, "cache", v, tc.request)
			if e != nil || ref.Ref == "" || ref.Values["pool"] != "cache" {
				t.Fatal(ref, e)
			}
			data, e := os.ReadFile(cfg)
			if e != nil || !strings.Contains(string(data), "policy=\"drift\"") {
				t.Fatal("changed sibling settings", string(data), e)
			}
			disabled := PoolSchedule{Mode: "disabled"}
			v, e = f.n.PoolScheduleVersion(ctx, action, "cache", disabled)
			if e != nil {
				t.Fatal(e)
			}
			ref, e = f.n.SetPoolSchedule(ctx, action, "cache", v, disabled)
			if e != nil || ref.Values["mode"] != "0" {
				t.Fatal(ref, e)
			}
		})
	}
}
func TestPoolScheduleFields(t *testing.T) {
	const action = "storage.pool.zfs.scrub.schedule.update"
	for _, req := range []PoolSchedule{{Mode: "x"}, {Mode: "hourly", Interval: 5}, {Mode: "daily", Minute: 1}, {Mode: "weekly", Day: 7}, {Mode: "monthly", DayOfMonth: 32}, {Mode: "disabled", Hour: 2}} {
		if _, e := poolScheduleFor(action, "cache", req); e == nil {
			t.Fatalf("accepted %#v", req)
		}
	}
	if _, e := poolScheduleFor(action, "cache;who", PoolSchedule{Mode: "disabled"}); e == nil {
		t.Fatal("accepted invalid target")
	}
}
