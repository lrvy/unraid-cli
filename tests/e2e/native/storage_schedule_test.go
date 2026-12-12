//go:build linux && amd64 && integration

package native_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const dynamixDir = "/boot/config/plugins/dynamix"
const installedCron = "/etc/cron.d/root"

func scheduleFile(t *testing.T, path string) (string, bool) {
	t.Helper()
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", false
	}
	if err != nil {
		t.Fatalf("cannot read %s: %v", filepath.Base(path), err)
	}
	return string(b), true
}

// update_cron replaces the entire installed table with the concatenation of
// persistent plugin fragments. Skip a guest with local, untracked cron entries.
func regeneratedCron(t *testing.T) string {
	t.Helper()
	glob := func(pattern string) []string {
		paths, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatal(err)
		}
		return paths
	}
	fragments := glob(dynamixDir + "/*.cron")
	for _, manifest := range glob("/var/log/plugins/*.plg") {
		name := strings.TrimSuffix(filepath.Base(manifest), ".plg")
		fragments = append(fragments, glob(filepath.Join("/boot/config/plugins", name, "*.cron"))...)
	}
	var table strings.Builder
	for _, path := range fragments {
		s, present := scheduleFile(t, path)
		if !present {
			t.Fatal("cron configuration changed while reading")
		}
		table.WriteString(s)
	}
	return strings.TrimRight(table.String(), "\n")
}

func persistedSchedule(t *testing.T, section string) map[string]string {
	t.Helper()
	// Use the guest's INI parser independently of the agent's parser.
	if _, exists := scheduleFile(t, dynamixDir+"/dynamix.cfg"); !exists {
		return nil
	}
	const read = `$x = parse_ini_file($argv[1], true, INI_SCANNER_RAW); if ($x === false) exit(1); echo json_encode((object)($x[$argv[2]] ?? []), JSON_THROW_ON_ERROR);`
	cmd := exec.Command("/usr/bin/php", "-r", read, "--", dynamixDir+"/dynamix.cfg", section)
	data, err := cmd.Output()
	if err != nil {
		t.Fatalf("cannot read saved [%s] settings", section)
	}
	var m map[string]string
	if err = json.Unmarshal(data, &m); err != nil {
		t.Fatalf("cannot decode saved [%s] settings", section)
	}
	return m
}

func scheduleCLI(t *testing.T) func(*testing.T, string, map[string]any) map[string]string {
	t.Helper()
	server := os.Getenv("UNRAID_NATIVE_URL")
	u, err := url.Parse(server)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		t.Fatal("set UNRAID_NATIVE_URL to the HTTPS origin of the guest agent")
	}
	ip, err := netip.ParseAddr(u.Hostname())
	if err != nil || !ip.IsLoopback() {
		t.Fatal("schedule acceptance requires guest loopback")
	}
	bin := os.Getenv("UNRAID_NATIVE_CLI")
	if bin == "" {
		bin = "unraid-cli"
	}
	token := os.Getenv("UNRAID_NATIVE_TOKEN_FILE")
	if token == "" {
		t.Fatal("set UNRAID_NATIVE_TOKEN_FILE to the host-scoped schedule token file")
	}
	return func(t *testing.T, action string, in map[string]any) map[string]string {
		t.Helper()
		data, err := json.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, "--server", server, "--token-file", token, "--json", "call", action, "--input", string(data), "--apply")
		var requestID bytes.Buffer
		cmd.Stderr = &requestID
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("CLI %s: %v", action, err)
		}
		var r struct {
			ID, Action, Status string
			RequestID          string `json:"request_id"`
			Targets            []string
			Results            []struct {
				Target, Status string
				Evidence       struct {
					Ref    string
					Values map[string]string
				}
			}
		}
		if json.Unmarshal(out, &r) != nil || r.ID == "" || r.RequestID == "" || r.RequestID != strings.TrimSpace(requestID.String()) || r.Action != action || r.Status != "succeeded" || !slices.Equal(r.Targets, []string{"host"}) || len(r.Results) != 1 {
			t.Fatalf("%s returned an unverified run", action)
		}
		row := r.Results[0]
		if row.Target != "host" || row.Status != "succeeded" || row.Evidence.Ref == "" {
			t.Fatalf("%s lacks host readback", action)
		}
		return row.Evidence.Values
	}
}

func TestNativeStorageSchedules(t *testing.T) {
	if os.Getenv("UNRAID_NATIVE_SCHEDULE_E2E") != "1" {
		t.Skip("requires UNRAID_NATIVE_SCHEDULE_E2E=1 inside the disposable guest")
	}
	osVersion, _ := scheduleFile(t, "/etc/unraid-version")
	kernel, _ := scheduleFile(t, "/proc/sys/kernel/osrelease")
	if !slices.Contains(strings.Split(strings.TrimSpace(osVersion), "\n"), `version="7.4.1"`) || !strings.HasSuffix(strings.TrimSpace(kernel), "-Unraid") {
		t.Fatal("requires the installed Unraid 7.4.1 guest")
	}
	call := scheduleCLI(t)
	for _, tc := range []struct{ action, section, file, mode, header, command string }{
		{"storage.trim.settings.update", "ssd", "ssd-trim.cron", "3", "# Generated TRIM schedule:", "/usr/local/emhttp/plugins/dynamix/scripts/ssd_trim cron|logger &> /dev/null"},
		{"storage.parity.schedule.update", "parity", "parity-check.cron", "2", "# Generated parity check schedule:", "/usr/local/sbin/mdcmd check NOCORRECT &> /dev/null"},
	} {
		t.Run(tc.action, func(t *testing.T) {
			baseline, _ := scheduleFile(t, installedCron)
			if strings.TrimRight(baseline, "\n") != regeneratedCron(t) {
				t.Skip("installed cron differs from persistent plugin job files")
			}
			path := filepath.Join(dynamixDir, tc.file)
			_, saved := scheduleFile(t, path)
			mode := persistedSchedule(t, tc.section)["mode"]
			if saved || mode != "" && mode != "0" || strings.Contains(baseline, tc.header) || strings.Contains(baseline, tc.command) {
				t.Skip("existing schedule must be preserved")
			}
			// Leave two calendar days between the test and the next potential run.
			day := strconv.Itoa(int(time.Now().AddDate(0, 0, 2).Weekday()))
			input := map[string]any{"mode": "weekly", "days": day, "hour": 3, "minute": 30}
			want := map[string]string{"mode": tc.mode, "day": day, "hour": "3", "min": "30"}
			if tc.section == "parity" {
				input["correct"] = false
				want = map[string]string{"mode": tc.mode, "day": day, "hour": "30 3", "write": "NOCORRECT", "cumulative": ""}
			}
			wantJob := tc.header + "\n30 3 * * " + day + " " + tc.command + "\n"
			defer func() {
				r := call(t, tc.action, map[string]any{"mode": "disabled"})
				if r["mode"] != "0" || persistedSchedule(t, tc.section)["mode"] != "0" {
					t.Error("schedule disable was not persisted")
				}
				if _, exists := scheduleFile(t, path); exists {
					t.Error("disabled schedule still has a cron file")
				}
				installed, _ := scheduleFile(t, installedCron)
				if strings.TrimRight(installed, "\n") != strings.TrimRight(baseline, "\n") {
					t.Error("disabled schedule did not restore the previous installed jobs")
				}
			}()
			r := call(t, tc.action, input)
			cfg := persistedSchedule(t, tc.section)
			for key, value := range want {
				observed, ok := cfg[key]
				receipt, present := r[key]
				if !ok || !present || observed != value || receipt != value {
					t.Errorf("saved %s or receipt differs from requested value", key)
				}
			}
			job, exists := scheduleFile(t, path)
			if !exists || job != wantJob || r["cron_digest"] != fmt.Sprintf("%x", sha256.Sum256([]byte(job))) {
				t.Fatal("generated cron file differs from the requested schedule or receipt")
			}
			installed, _ := scheduleFile(t, installedCron)
			if strings.Count(installed, job) != 1 || strings.TrimRight(strings.Replace(installed, job, "", 1), "\n") != strings.TrimRight(baseline, "\n") {
				t.Fatal("installed cron differs from the saved job and baseline")
			}
		})
	}
}
