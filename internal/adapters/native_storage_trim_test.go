package adapters

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/lrvy/unraid-cli/internal/runs"
)

func TestNativeTrimDurableCompletion(t *testing.T) {
	for _, fs := range []string{"xfs", "btrfs", "zfs"} {
		t.Run(fs, func(t *testing.T) {
			f := newPowerFixture(t)
			n := NativeStorage{diskAdminRoot: f.root, arrayINI: filepath.Join(f.root, "array.ini"), disksINI: filepath.Join(f.root, "disks.ini"), procRoot: filepath.Join(f.root, "proc"), moverBoot: func() (string, error) { return powerBootID, nil }}
			f.put("array.ini", "mdState=STARTED\nfsState=Started\n")
			const serial = "demo-ssd"
			writeDisk := func(id string) {
				f.put("disks.ini", fmt.Sprintf("[fast]\ntype=Cache\nfsStatus=Mounted\nfsMountpoint=/mnt/fast\nfsType=%s\nid=%s\ndevice=sdd\nrotational=0\n", fs, id))
			}
			writeDisk(serial)
			f.put("/sys/class/block/sdd/queue/rotational", "0")
			leaf := "untrimmed"
			const guid = "a2f59099-5d7b-477a-8b61-840319eeffbf"
			n.tool = func(ctx context.Context, cmd string, args ...string) (string, error) {
				src := "/dev/sdd1"
				if fs == "zfs" {
					src = "fast"
				}
				switch {
				case cmd == "/bin/findmnt" && args[2] == "/mnt/fast":
					return fmt.Sprintf(`{"filesystems":[{"id":141,"target":"/mnt/fast","fstype":"%s","source":"%s","uuid":"%s"}]}`, fs, src, guid), nil
				case cmd == "/bin/lsblk" && args[len(args)-1] == "/dev/sdd1":
					if args[len(args)-2] == "KNAME,TYPE" {
						return "sdd1 part\nsdd disk", nil
					}
					return "sdd1\nsdd", nil
				case cmd == btrfsProgram && slices.Equal(args, []string{"filesystem", "show", "--raw", "/mnt/fast"}):
					return "Label: 'fast' uuid: " + guid + "\nTotal devices 1 FS bytes used 123\n devid 1 size 8192 used 32 path /dev/sdd1", nil
				case cmd == zpoolProgram && args[0] == "get":
					return "12345678", nil
				case cmd == zpoolProgram && args[1] == "-LP":
					return "pool: fast\nconfig:\n NAME STATE READ WRITE CKSUM\n fast ONLINE 0 0 0\n /dev/sdd1 ONLINE 0 0 0\nerrors: No known data errors", nil
				case cmd == zpoolProgram && slices.Equal(args, []string{"status", "-tLP", "fast"}):
					return "pool: fast\n config:\n /dev/sdd1 ONLINE 0 0 0 (" + leaf + ")", nil
				default:
					t.Fatal(cmd, args)
					return "", nil
				}
			}
			ctx := powerGrant(t, trimAction, "pool:fast")
			var launched int
			var jobdir string
			n.poolLaunch = func(dir, program string, args ...string) error {
				if fs == "zfs" {
					if program != zpoolProgram || !slices.Equal(args, []string{"trim", "-w", "fast"}) {
						t.Fatal(program, args)
					}
				} else if program != fsTrimProgram || !slices.Equal(args, []string{"-v", "/mnt/fast"}) {
					t.Fatal(program, args)
				}
				launched++
				jobdir = dir
				fixtureFile(t, filepath.Join(dir, "pid"), "78")
				f.put("/proc/78/cmdline", strings.Join(append([]string{program}, args...), "\x00")+"\x00")
				return nil
			}
			v, err := n.TrimVersion(ctx, "fast")
			if err != nil {
				t.Fatal(err)
			}
			run := runs.ID("fixture", "trim")
			root := t.TempDir()
			if _, err = n.StartTrim(powerGrant(t, trimAction, "pool:other"), "fast", root, run, v); !errors.Is(err, ErrNotApplied) {
				t.Fatal("wrong pool dispatched")
			}
			writeDisk("different")
			if _, err = n.StartTrim(ctx, "fast", root, run, v); !errors.Is(err, ErrNotApplied) || launched != 0 {
				t.Fatal("stale identity dispatched")
			}
			writeDisk(serial)
			ref, err := n.StartTrim(ctx, "fast", root, run, v)
			if err != nil || ref.Ref != run {
				t.Fatal(ref, err)
			}
			if _, err = n.StartTrim(ctx, "fast", root, run, v); !errors.Is(err, ErrNotApplied) || launched != 1 {
				t.Fatal("duplicated trim")
			}
			state, _, err := n.ObserveTrim(ctx, "fast", root, run)
			if err != nil || state != "running" {
				t.Fatal(state, err)
			}
			fixtureFile(t, filepath.Join(jobdir, "exit"), "0")
			fixtureFile(t, filepath.Join(jobdir, "output"), "/mnt/other: 1 KiB (1024 bytes) trimmed")
			state, _, _ = n.ObserveTrim(ctx, "fast", root, run)
			if state != "unknown" {
				t.Fatal("stale device evidence accepted")
			}
			leaf = "100% trimmed, completed at Fri Jan  4 20:10:00 2030"
			if fs == "zfs" {
				state, _, _ = n.ObserveTrim(ctx, "fast", root, run)
				if state != "unknown" {
					t.Fatal("later live trim supplied this run's evidence")
				}
				fixtureFile(t, filepath.Join(jobdir, "terminal"), "pool: fast\n config:\n /dev/sdd1 ONLINE 0 0 0 ("+leaf+")\n")
			}
			fixtureFile(t, filepath.Join(jobdir, "output"), "/mnt/fast: 1 KiB (1024 bytes) trimmed")
			state, ref, err = n.ObserveTrim(ctx, "fast", root, run)
			if err != nil || state != "succeeded" || ref.Ref != run {
				t.Fatal(state, ref, err)
			}
			f.put("/sys/class/block/sdd/queue/rotational", "1")
			if _, err := n.TrimVersion(ctx, "fast"); err == nil {
				t.Fatal("rotational pool accepted")
			}
		})
	}
}

func TestNativeStorageSchedules(t *testing.T) {
	for _, test := range []struct {
		action   string
		in       map[string]any
		fragment string
		section  string
	}{
		{"storage.trim.settings.update", map[string]any{"mode": "weekly", "days": "2", "hour": float64(4), "minute": float64(5)}, "# Generated TRIM schedule:\n5 4 * * 2 /usr/local/emhttp/plugins/dynamix/scripts/ssd_trim cron|logger &> /dev/null\n", "ssd"},
		{"storage.parity.schedule.update", map[string]any{"mode": "custom", "days": "1,3", "months": "1,7", "day_of_month": "W2", "hour": float64(2), "minute": float64(30), "correct": false, "duration_hours": float64(4), "frequency_days": float64(1)}, "# Generated parity check schedule:\n30 6 * * * /usr/local/emhttp/webGui/scripts/parity_control pause &> /dev/null\n30 2 * * * /usr/local/emhttp/webGui/scripts/parity_control resume &> /dev/null\n30 2 * 1,7 1,3 [[ $(date +%e -d -7days) -le 7 ]] && /usr/local/sbin/mdcmd check NOCORRECT &> /dev/null || :\n", "parity"},
	} {
		t.Run(test.action, func(t *testing.T) {
			f := newPowerFixture(t)
			n := NativeStorage{diskAdminRoot: f.root}
			ctx := t.Context()
			src, _ := schedulerSource(test.action)
			const cfg = "/boot/config/plugins/dynamix/dynamix.cfg"
			f.put(cfg, "[display]\nlocale=de_DE\n")
			f.put("/etc/cron.d/root", "# A different task\n0 0 * * * /bin/true\n")
			job := "/boot/config/plugins/dynamix/" + src.job + ".cron"
			installed := false
			disabled := false
			n.tool = func(_ context.Context, path string, args ...string) (string, error) {
				if path != "/usr/bin/php" || len(args) != 7 || args[3] != schedulerPHP || args[6] != src.include {
					t.Fatal(path, args)
				}
				if disabled {
					if err := os.Remove(filepath.Join(f.root, job)); err != nil {
						t.Fatal(err)
					}
					f.put("/etc/cron.d/root", "# Other\n0 0 * * * /bin/true\n")
					return "", nil
				}
				f.put(job, test.fragment)
				if installed {
					f.put("/etc/cron.d/root", "# Other\n0 0 * * * /bin/true\n"+test.fragment)
				}
				return "", nil
			}
			version, err := n.ScheduleVersion(ctx, test.action, test.in)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = n.UpdateSchedule(ctx, test.action, test.in); !errors.Is(err, ErrNotApplied) {
				t.Fatal("no grant accepted")
			}
			ctx = powerGrant(t, test.action, "host")
			f.put(cfg, "[display]\nlocale=de_DE\n# concurrent edit\n")
			if _, err = n.UpdateSchedule(ctx, test.action, test.in, version); !errors.Is(err, ErrNotApplied) {
				t.Fatal("changed schedule generation dispatched")
			}
			if _, err = n.UpdateSchedule(ctx, test.action, test.in); err == nil {
				t.Fatal("saved-only cron accepted")
			}
			installed = true
			ref, err := n.UpdateSchedule(ctx, test.action, test.in)
			if err != nil || ref.Ref == "" || ref.Values["cron_digest"] != hash(test.fragment) {
				t.Fatal(ref, err)
			}
			if !strings.Contains(f.get(cfg), "locale=de_DE") || parseINI(f.get(cfg))[test.section]["mode"] == "0" {
				t.Fatal("config mismatch")
			}
			now, err := n.ScheduleVersion(ctx, test.action, test.in)
			if now == version || err != nil {
				t.Fatal("stale plan generation")
			}
			disabled = true
			_, err = n.UpdateSchedule(ctx, test.action, map[string]any{"mode": "disabled"})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

// TestStorageScheduleRollsBackOnToolFailure pins P1#13: after the settings file
// is replaced, a failing cron regeneration must put the observed dynamix.cfg
// bytes back instead of leaving a saved schedule with no cron entry.
func TestStorageScheduleRollsBackOnToolFailure(t *testing.T) {
	for _, action := range []string{"storage.trim.settings.update", "storage.parity.schedule.update"} {
		t.Run(action, func(t *testing.T) {
			f := newPowerFixture(t)
			n := NativeStorage{diskAdminRoot: f.root}
			const cfg = "/boot/config/plugins/dynamix/dynamix.cfg"
			before := "[display]\nlocale=de_DE\n"
			f.put(cfg, before)
			f.put("/etc/cron.d/root", "# A different task\n0 0 * * * /bin/true\n")
			ctx := powerGrant(t, action, "host")
			args := map[string]any{"mode": "weekly", "days": "2", "hour": float64(4), "minute": float64(5)}
			if action == "storage.parity.schedule.update" {
				args = map[string]any{"mode": "custom", "days": "1,3", "months": "1,7", "day_of_month": "W2", "hour": float64(2), "minute": float64(30), "correct": false, "duration_hours": float64(4), "frequency_days": float64(1)}
			}
			var observed string
			n.tool = func(_ context.Context, path string, args ...string) (string, error) {
				observed = f.get(cfg)
				return "", errors.New("cron regeneration failed")
			}
			_, err := n.UpdateSchedule(ctx, action, args)
			if err == nil || !strings.Contains(err.Error(), "cron regeneration failed") {
				t.Fatalf("failed regeneration reported as success: %v", err)
			}
			if observed == before {
				t.Fatal("settings were not written before the tool ran")
			}
			if got := f.get(cfg); got != before {
				t.Fatalf("settings not rolled back: %q", got)
			}
		})
	}
}
