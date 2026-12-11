//go:build linux && amd64 && integration

package pool_test

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const dynamixScheduleDir = "/boot/config/plugins/dynamix"
const installedPoolCron = "/etc/cron.d/root"

type poolScheduleCase struct {
	op, times, command string
	input              map[string]any
	saved              map[string]string
}

func poolScheduleFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func poolScheduleFixture(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteString(data)
	if closeErr := f.Close(); err != nil || closeErr != nil {
		t.Fatal(errors.Join(err, closeErr))
	}
}

func testPoolSchedules(t *testing.T, c poolClient, fs string) {
	t.Helper()
	var jobs []poolScheduleCase
	switch fs {
	case "btrfs":
		jobs = []poolScheduleCase{
			{"balance", "0 */3 * * *", "btrfs_balance start " + testPoolMount + " -dusage=0",
				map[string]any{"mode": "hourly", "interval": 3, "usage": 0}, map[string]string{"mode": "1", "min": "0", "hour": "*/3", "usage": "0"}},
			{"scrub", "5 22 * * 6", "btrfs_scrub start " + testPoolMount + " -r",
				map[string]any{"mode": "weekly", "minute": 5, "hour": 22, "day": 6}, map[string]string{"mode": "3", "min": "5", "hour": "22", "day": "6"}},
		}
	case "zfs":
		jobs = []poolScheduleCase{
			{"scrub", "25 2 11 * *", "zfs_scrub start " + testPoolName,
				map[string]any{"mode": "monthly", "minute": 25, "hour": 2, "day_of_month": 11}, map[string]string{"mode": "4", "min": "25", "hour": "2", "dotm": "11"}},
		}
	default:
		t.Fatalf("unsupported schedule fixture %q", fs)
	}

	// Register an independent fixture plugin. The stock update_cron enumerates
	// /var/log/plugins/*.plg to discover each plugin's cron fragments.
	const siblingPath = "/boot/config/plugins/pool-e2e-sibling/sibling.cron"
	const sibling = "# Pool acceptance sibling\n17 4 * * * : pool-acceptance-sibling\n"
	const cfgPath = dynamixScheduleDir + "/dynamix.cfg"
	poolScheduleFixture(t, "/var/log/plugins/pool-e2e-sibling.plg", "<PLUGIN name=\"pool-e2e-sibling\" version=\"1\"/>\n")
	poolScheduleFixture(t, siblingPath, sibling)
	poolScheduleFixture(t, cfgPath, "[pool_e2e_sibling]\nkeep=\"unchanged\"\n")
	if err := os.MkdirAll(filepath.Dir(installedPoolCron), 0755); err != nil {
		t.Fatal(err)
	}
	poolCommand(t, c.env, 0, "/bin/sh", "/usr/local/sbin/update_cron")
	baseline := poolScheduleFile(t, installedPoolCron)
	if strings.Count(baseline, sibling) != 1 {
		t.Fatalf("stock installer did not install exactly one sibling job: %q", baseline)
	}

	const scriptDir = "/usr/local/emhttp/plugins/dynamix/scripts/"
	const readConfig = `$cfg = parse_ini_file($argv[1], true, INI_SCANNER_RAW); if ($cfg === false) exit(1); echo json_encode($cfg, JSON_THROW_ON_ERROR);`
	// Enable both Btrfs jobs together, then disable balance while scrub is
	// still installed. Check every job after every CLI mutation.
	touched := make(map[string]bool)
	enabled := make(map[string]bool)
	for _, enable := range []bool{true, false} {
		for _, selected := range jobs {
			action := "storage.pool." + fs + "." + selected.op + ".schedule.update"
			input := map[string]any{"mode": "disabled"}
			if enable {
				input = maps.Clone(selected.input)
			}
			input["pool"] = testPoolName
			var receipt poolJobReceipt
			if err := json.Unmarshal(c.call(t, action, input, true), &receipt); err != nil {
				t.Fatal(err)
			}
			receipt.verify(t, action, []string{"pool:" + testPoolName})
			touched[selected.op], enabled[selected.op] = true, enable
			installed := poolScheduleFile(t, installedPoolCron)
			cfgJSON, _ := poolCommand(t, c.env, 0, "/usr/bin/php", "-n", "-r", readConfig, "--", cfgPath)
			var cfg map[string]map[string]string
			if err := json.Unmarshal(cfgJSON, &cfg); err != nil {
				t.Fatal(err)
			}
			if cfg["pool_e2e_sibling"]["keep"] != "unchanged" || strings.Count(installed, sibling) != 1 || poolScheduleFile(t, siblingPath) != sibling {
				t.Fatalf("%s altered the unrelated config or cron job: %s / %q", action, cfgJSON, installed)
			}
			var selectedFragment string
			for _, job := range jobs {
				section := job.op + "_" + testPoolName
				path := filepath.Join(dynamixScheduleDir, section+".cron")
				header := "# Generated " + fs + " " + job.op + " " + testPoolName + " schedule:"
				command := scriptDir + job.command
				line := job.times + " " + command + " &> /dev/null"
				fragment, err := os.ReadFile(path)
				if job.op == selected.op {
					selectedFragment = string(fragment)
				}
				// Match the executable, operation and target independently of time and flags.
				// A stray entry under another header must also be detected.
				var active []string
				id := strings.Fields(command)[:3]
				for row := range strings.SplitSeq(installed, "\n") {
					f := strings.Fields(row)
					if len(f) >= 8 && slices.Equal(f[5:8], id) {
						active = append(active, row)
					}
				}
				if enabled[job.op] {
					want := header + "\n" + line + "\n"
					if err != nil || string(fragment) != want+"\n" || strings.Count(installed, want) != 1 || !slices.Equal(active, []string{line}) {
						t.Fatalf("%s enabled fragment %q (%v), crontab %q", section, fragment, err, installed)
					}
				} else if !errors.Is(err, os.ErrNotExist) || strings.Contains(installed, header) || len(active) != 0 {
					t.Fatalf("%s unexpectedly installed: fragment %q (%v), crontab %q", section, fragment, err, installed)
				}
				if touched[job.op] {
					want := maps.Clone(job.saved)
					if !enabled[job.op] {
						want["mode"] = "0" // The GUI keeps the previous selections when disabled.
					}
					if !maps.Equal(cfg[section], want) {
						t.Fatalf("%s saved fields %v, want %v", section, cfg[section], want)
					}
				} else if _, exists := cfg[section]; exists {
					t.Fatalf("%s unexpectedly modified untouched section %s", action, section)
				}
			}
			row := receipt.Results[0]
			if receipt.Status != "succeeded" || row.Evidence.Ref == "" || row.Evidence.Values["pool"] != testPoolName ||
				row.Evidence.Values["mode"] != cfg[selected.op+"_"+testPoolName]["mode"] ||
				row.Evidence.Values["cron_digest"] != fmt.Sprintf("%x", sha256.Sum256([]byte(selectedFragment))) {
				t.Fatalf("%s receipt disagrees with native readback: %+v", action, receipt)
			}
			t.Logf("%s mode=%s verified config, fragment, root crontab and sibling; run %s", action, input["mode"], receipt.ID)
		}
	}
	if final := poolScheduleFile(t, installedPoolCron); final != baseline {
		t.Fatalf("after disabling pool schedules, installed crontab %q, want baseline %q", final, baseline)
	}
}
