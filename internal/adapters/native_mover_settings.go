package adapters

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/lrvy/unraid-cli/internal/catalog"
)

const moverSettingsAction = "storage.mover.settings.update"

var moverKeys = map[string]string{"schedule": "shareMoverSchedule", "logging": "shareMoverLogging", "progress": "shareMoverProgress"}

type moverSettingsBackend struct {
	storage                     NativeStorage
	saved, generated, installed string
}

func (n NativeStorage) moverSettings() moverSettingsBackend {
	return moverSettingsBackend{n, "/boot/config/share.cfg", "/boot/config/plugins/dynamix/mover.cron", "/etc/cron.d/root"}
}

func (n NativeStorage) MoverSettingsVersion(ctx context.Context) (string, error) {
	state, err := n.moverSettings().observe(ctx)
	if err != nil {
		return "", err
	}
	return storageDigest(state), nil
}
func (n NativeStorage) UpdateMoverSettings(ctx context.Context, fields map[string]string) (Reference, error) {
	return n.moverSettings().apply(ctx, fields)
}

type moverSettingsState struct {
	ArrayStopped         bool
	Runtime, Saved       map[string]string
	Generated, Installed []string
	HasGenerated         bool
}

func moverValues(state map[string]string) map[string]string {
	return selected(state, "shareMoverSchedule", "shareMoverLogging", "shareMoverProgress").Values
}

// A new system may have no share.cfg or mover-specific cron files yet.
func optionalMoverFile(path string) (data []byte, exists bool, err error) {
	st, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if !st.Mode().IsRegular() {
		return nil, true, errTarget
	}
	data, err = os.ReadFile(path)
	return data, true, err
}

// update_cron concatenates the native cron fragments verbatim. Compare only
// the tagged generated block in the installed table, leaving custom entries
// (including administrator-defined mover jobs) outside the evidence.
func moverCronLines(data []byte, installed bool) []string {
	var result []string
	lines := strings.Split(string(data), "\n")
	for i, line := range lines {
		if installed {
			if strings.TrimSpace(line) == "# Generated mover schedule:" {
				var next string
				if i+1 < len(lines) {
					next = lines[i+1]
				}
				result = append(result, strings.Join(strings.Fields(next), " "))
			}
		} else if text := strings.TrimSpace(line); text != "" && !strings.HasPrefix(text, "#") {
			result = append(result, strings.Join(strings.Fields(text), " "))
		}
	}
	return result
}

func (b moverSettingsBackend) observe(ctx context.Context) (moverSettingsState, error) {
	var state moverSettingsState
	if err := ctx.Err(); err != nil {
		return state, err
	}
	vars, err := b.storage.arrayStatus()
	if err != nil {
		return state, err
	}
	// The WebGUI allows emptying disks without a pool, even when user shares
	// are disabled. Assigned pools require user shares for the Mover form.
	if vars["shareUser"] == "-" {
		disks, e := b.storage.diskRecords()
		if e != nil {
			return state, e
		}
		for _, row := range disks {
			if row["type"] == "Cache" && row["devices"] != "" {
				return state, errTarget
			}
		}
	}
	state.ArrayStopped = vars["mdState"] == "STOPPED" && vars["fsState"] == "Stopped"
	state.Runtime = moverValues(vars)
	if len(state.Runtime) == 0 {
		return state, errTarget
	}
	saved, _, err := optionalMoverFile(b.saved)
	if err != nil {
		return state, err
	}
	state.Saved = moverValues(parseINI(string(saved))[""])
	gen, exists, err := optionalMoverFile(b.generated)
	if err != nil {
		return state, err
	}
	state.HasGenerated = exists
	state.Generated = moverCronLines(gen, false)
	active, _, err := optionalMoverFile(b.installed)
	if err != nil {
		return state, err
	}
	state.Installed = moverCronLines(active, true)
	return state, nil
}

// Convert only the UI's supported schedules and yes/no toggles. Retained
// values go through the same validation before they are sent back to emhttp.
func moverDesired(before, changes map[string]string) (map[string]string, error) {
	if len(changes) == 0 {
		return nil, errTarget
	}
	result := map[string]string{"shareMoverSchedule": "", "shareMoverProgress": "no", "shareMoverLogging": "no"}
	maps.Copy(result, moverValues(before))
	for k, v := range changes {
		field, ok := moverKeys[k]
		if !ok {
			return nil, errTarget
		}
		if k == "schedule" {
			if !catalog.ValidMoverSchedule(v) {
				return nil, errTarget
			}
			if v == "disabled" {
				v = ""
			}
		}
		result[field] = v
	}
	if s := result["shareMoverSchedule"]; s == "disabled" || (s != "" && !catalog.ValidMoverSchedule(s)) {
		return nil, errTarget
	}
	for _, key := range []string{"shareMoverLogging", "shareMoverProgress"} {
		if v := result[key]; v != "yes" && v != "no" {
			return nil, errTarget
		}
	}
	return result, nil
}

func (state moverSettingsState) matches(want map[string]string) bool {
	if !maps.Equal(state.Runtime, want) || !maps.Equal(state.Saved, want) {
		return false
	}
	if state.ArrayStopped && !state.HasGenerated && len(state.Installed) == 0 {
		// emhttp persists settings while the array is stopped. The scheduler
		// fragment and its crontab entry need not exist until activation.
		return true
	}
	schedule := want["shareMoverSchedule"]
	if schedule == "" {
		return !state.HasGenerated && len(state.Installed) == 0
	}
	if !state.HasGenerated || len(state.Generated) != 1 {
		return false
	}
	command := schedule + " /usr/local/sbin/mover start "
	if want["shareMoverLogging"] == "yes" {
		command += "|& logger -t move"
	} else {
		command += "> /dev/null 2> >(logger -t move)"
	}
	return len(state.Installed) == 1 && state.Generated[0] == command && state.Installed[0] == command
}

func (b moverSettingsBackend) apply(ctx context.Context, fields map[string]string) (Reference, error) {
	if e := authorize(ctx, moverSettingsAction, "host"); e != nil {
		return Reference{}, errors.Join(ErrNotApplied, e)
	}
	state, err := b.observe(ctx)
	if err != nil {
		return Reference{}, errors.Join(ErrNotApplied, err)
	}
	desired, err := moverDesired(state.Runtime, fields)
	if err != nil {
		return Reference{}, errors.Join(ErrNotApplied, err)
	}
	form := url.Values{"changeMover": {"Apply"}}
	for k, v := range desired {
		form.Set(k, v)
	}
	if _, err = b.storage.tool.run(ctx, emcmd, form.Encode()); err != nil {
		return Reference{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		now, e := b.observe(ctx)
		if e == nil && now.matches(desired) {
			values := maps.Clone(now.Runtime)
			switch {
			case now.ArrayStopped && !now.HasGenerated && len(now.Installed) == 0:
				values["cron_state"] = "inactive_array_stopped"
			case desired["shareMoverSchedule"] == "":
				values["cron_state"] = "disabled"
			default:
				values["cron_state"] = "installed"
			}
			return Reference{Ref: storageDigest(now), Values: values}, nil
		}
		select {
		case <-ctx.Done():
			return Reference{}, errors.New("mover settings readback not confirmed")
		case <-ticker.C:
		}
	}
}

func (f FakeStorage) MoverSettingsVersion(ctx context.Context) (string, error) {
	defer f.locked("version")()
	if f.Versions["host"] == "" {
		return "", errTarget
	}
	return storageDigest([]any{f.Versions["host"], moverValues(f.ArrayState)}), nil
}

func (f FakeStorage) UpdateMoverSettings(ctx context.Context, fields map[string]string) (Reference, error) {
	if e := authorize(ctx, moverSettingsAction, "host"); e != nil {
		return Reference{}, ErrNotApplied
	}
	defer f.locked(moverSettingsAction)()
	values, err := moverDesired(f.ArrayState, fields)
	if err != nil {
		return Reference{}, ErrNotApplied
	}
	ref, err := f.change("host", func() { maps.Copy(f.ArrayState, values) })
	if err == nil {
		ref.Values = moverValues(f.ArrayState)
		switch {
		case f.ArrayState["mdState"] == "STOPPED" && f.ArrayState["fsState"] == "Stopped":
			ref.Values["cron_state"] = "inactive_array_stopped"
		case values["shareMoverSchedule"] == "":
			ref.Values["cron_state"] = "disabled"
		default:
			ref.Values["cron_state"] = "installed"
		}
	}
	return ref, err
}
