package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/lrvy/unraid-cli/internal/catalog"
)

type storageSchedule struct{ section, job, header, include string }

func schedulerSource(action string) (storageSchedule, error) {
	switch action {
	case "storage.trim.settings.update":
		return storageSchedule{"ssd", "ssd-trim", "# Generated TRIM schedule:", "/usr/local/emhttp/webGui/include/update.trim.php"}, nil
	case "storage.parity.schedule.update":
		return storageSchedule{"parity", "parity-check", "# Generated parity check schedule:", "/usr/local/emhttp/webGui/include/update.parity.php"}, nil
	default:
		return storageSchedule{}, errTarget
	}
}

type scheduleSnapshot struct {
	saved          powerFile
	fragment       []byte
	installed      []string
	fragmentExists bool
}

func (n NativeStorage) scheduleSnapshot(src storageSchedule) (scheduleSnapshot, error) {
	var s scheduleSnapshot
	var err error
	path := func(p string) string { return filepath.Join(n.diskAdminRoot, p) }
	s.saved, err = readPowerFile(path("/boot/config/plugins/dynamix/dynamix.cfg"), true)
	if err != nil {
		return s, err
	}
	s.fragment, s.fragmentExists, err = optionalMoverFile(path("/boot/config/plugins/dynamix/" + src.job + ".cron"))
	if err != nil {
		return s, err
	}
	cron, _, err := optionalMoverFile(path("/etc/cron.d/root"))
	if err != nil {
		return s, err
	}
	collecting := false
	for line := range strings.SplitSeq(string(cron), "\n") {
		line = strings.TrimSpace(line)
		if line == src.header {
			if s.installed != nil {
				return s, errors.New("duplicate scheduled operation")
			}
			collecting = true
			s.installed = []string{src.header}
			continue
		}
		if strings.HasPrefix(line, "#") || line == "" {
			collecting = false
		}
		if collecting {
			// Adjacent jobs from other plugins can omit a heading.
			if src.section == "ssd" && !strings.Contains(line, "/scripts/ssd_trim cron") || src.section == "parity" && !strings.Contains(line, "/mdcmd check") && !strings.Contains(line, "/parity_control ") {
				collecting = false
				continue
			}
			s.installed = append(s.installed, line)
		}
	}
	return s, nil
}
func (n NativeStorage) ScheduleVersion(ctx context.Context, action string, args map[string]any) (string, error) {
	if _, err := catalog.StorageScheduleForm(action, args); err != nil {
		return "", err
	}
	src, err := schedulerSource(action)
	if err != nil {
		return "", err
	}
	s, err := n.scheduleSnapshot(src)
	if err != nil {
		return "", err
	}
	return n.scheduleGeneration(s)
}
func (n NativeStorage) scheduleGeneration(s scheduleSnapshot) (string, error) {
	boot, err := file(filepath.Join(n.diskAdminRoot, "/proc/sys/kernel/random/boot_id"))
	if err != nil || boot == "" {
		return "", errTarget
	}
	return storageDigest([]any{boot, hash(string(s.saved.bytes)), s.fragmentExists, hash(string(s.fragment)), s.installed}), nil
}

func cronField(form map[string]string, key string) string {
	if value, ok := form[key]; ok {
		return value
	}
	return "*"
}
func (s scheduleSnapshot) matches(src storageSchedule, form map[string]string) bool {
	actual := parseINI(string(s.saved.bytes))[src.section]
	for k, v := range form {
		if val, ok := actual[k]; !ok || v != val {
			return false
		}
	}
	if form["mode"] == "0" {
		return !s.fragmentExists && len(s.installed) == 0
	}
	lines := strings.Split(strings.TrimSpace(string(s.fragment)), "\n")
	if len(lines) < 2 || lines[0] != src.header || len(s.installed) != len(lines) {
		return false
	}
	for i, line := range lines {
		if strings.TrimSpace(line) != s.installed[i] {
			return false
		}
	}
	dotm, month, day := cronField(form, "dotm"), cronField(form, "month"), cronField(form, "day")
	if src.section == "ssd" {
		return len(lines) == 2 && lines[1] == fmt.Sprintf("%s %s %s * %s /usr/local/emhttp/plugins/dynamix/scripts/ssd_trim cron|logger &> /dev/null", form["min"], form["hour"], dotm, day)
	}
	// The stock generator handles last-day and nth-week calendar predicates.
	// Verify their offsets as well as the invocation, correction flag and times.
	guard := map[string]string{"28-31": "-d +1day", "W1": "-le 7", "W2": "-d -7days", "W3": "-d -14days", "W4": "-d -21days", "WL": "-d +7days"}[dotm]
	if strings.HasPrefix(dotm, "W") {
		dotm = "*"
	}
	start := lines[len(lines)-1]
	if !strings.HasPrefix(start, form["hour"]+" "+dotm+" "+month+" "+day+" ") || !strings.Contains(start, "/usr/local/sbin/mdcmd check "+form["write"]+" &> /dev/null") {
		return false
	}
	if guard != "" && !strings.Contains(start, guard) {
		return false
	}
	if form["cumulative"] != "1" {
		return len(lines) == 2
	}
	if len(lines) != 4 {
		return false
	}
	m, h, _ := strings.Cut(form["hour"], " ")
	hour, _ := strconv.Atoi(h)
	duration, _ := strconv.Atoi(form["duration"])
	if lines[1] != fmt.Sprintf("%s %d * * * /usr/local/emhttp/webGui/scripts/parity_control pause &> /dev/null", m, (hour+duration)%24) {
		return false
	}
	resume := lines[2]
	return strings.HasPrefix(resume, form["hour"]+" * * * ") && strings.Contains(resume, "/usr/local/emhttp/webGui/scripts/parity_control resume &> /dev/null") && strings.Contains(resume, "%7") == (form["frequency"] == "7")
}

const schedulerPHP = `$_POST=json_decode($argv[1],true,16,JSON_THROW_ON_ERROR); $_POST['#apply']='Apply'; require $argv[2];`

// scheduleRollbackLimit bounds the fail-safe settings write after a failed
// cron regeneration; the caller context may already be expired.
const scheduleRollbackLimit = 10 * time.Second

// restoreScheduleSettings writes the observed settings bytes back after a
// failed schedule update and verifies them under a fresh deadline so a
// half-applied update does not leave a saved schedule without its cron entry
// (P1#13). The caller hands in the exact bytes it wrote (written) because the
// comparison in writeWithin requires the current file to match the observed
// baseline before it will replace it.
func restoreScheduleSettings(ctx context.Context, saved powerFile, written []byte) bool {
	rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), scheduleRollbackLimit)
	defer cancel()
	if !saved.exists {
		return true
	}
	restore := saved
	restore.bytes = written
	if err := restore.writeWithin(rollback, saved.bytes); err != nil {
		return false
	}
	got, err := readPowerFile(saved.path, false)
	return err == nil && bytes.Equal(got.bytes, saved.bytes)
}

func (n NativeStorage) UpdateSchedule(ctx context.Context, action string, args map[string]any, expected ...string) (Reference, error) {
	if err := authorize(ctx, action, "host"); err != nil {
		return Reference{}, errors.Join(ErrNotApplied, err)
	}
	form, err := catalog.StorageScheduleForm(action, args)
	if err != nil {
		return Reference{}, errors.Join(ErrNotApplied, err)
	}
	src, err := schedulerSource(action)
	if err != nil {
		return Reference{}, ErrNotApplied
	}
	before, err := n.scheduleSnapshot(src)
	if err != nil {
		return Reference{}, errors.Join(ErrNotApplied, err)
	}
	if len(expected) > 0 {
		generation, err := n.scheduleGeneration(before)
		if err != nil || len(expected) != 1 || expected[0] != generation {
			return Reference{}, ErrNotApplied
		}
	}
	next, err := patchSystemSection(before.saved.bytes, src.section, form)
	if err != nil {
		return Reference{}, errors.Join(ErrNotApplied, err)
	}
	if err = before.saved.write(next); err != nil {
		return Reference{}, err
	}
	payload, err := json.Marshal(form)
	if err != nil {
		return Reference{}, err
	}
	if _, err = n.tool.run(ctx, "/usr/bin/php", "-d", "short_open_tag=1", "-r", schedulerPHP, "--", string(payload), src.include); err != nil {
		// The native cron regeneration failed after the settings file was
		// replaced: put the observed section back so the host is not left with
		// a saved schedule that no cron entry follows (P1#13).
		if !restoreScheduleSettings(ctx, before.saved, next) {
			return Reference{}, errors.Join(err, errors.New("saved schedule settings could not be rolled back"))
		}
		return Reference{}, err
	}
	after, err := n.scheduleSnapshot(src)
	if err != nil || !after.matches(src, form) {
		cause := err
		if cause == nil {
			cause = errTarget
		}
		if !restoreScheduleSettings(ctx, before.saved, next) {
			return Reference{}, errors.Join(errors.New("saved schedule or installed cron entries differ"), errors.New("saved schedule settings could not be rolled back"), cause)
		}
		return Reference{}, errors.Join(errors.New("saved schedule or installed cron entries differ"), cause)
	}
	evidence := maps.Clone(form)
	evidence["cron_digest"] = hash(string(after.fragment))
	return Reference{Ref: storageDigest(evidence), Values: evidence}, nil
}
