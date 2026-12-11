package adapters

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/lrvy/unraid-cli/internal/catalog"
	"github.com/lrvy/unraid-cli/internal/disk"
)

type systemSetting struct{ path, section string }

var systemConfig = map[string]systemSetting{
	"system.console.settings.update":       {dynamixCFG, "console"},
	"system.display.settings.update":       {dynamixCFG, "display"},
	"system.language.update":               {dynamixCFG, "display"},
	"system.notifications.settings.update": {dynamixCFG, "notify"},
	"system.smtp.update":                   {dynamixCFG, "ssmtp"},
	"system.php.settings.update":           {"/etc/php.d/errors-php.ini", ""},
	"system.syslog.settings.update":        {"/boot/config/rsyslog.cfg", ""},
}

// Preserve comments, unrelated sections and untouched keys. Ambiguous input
// cannot establish a unique readback, so fail before replacing the file.
func patchSystemSection(data []byte, section string, values map[string]string) ([]byte, error) {
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if len(data) == 0 {
		lines = nil
	}
	start, end := -1, len(lines)
	if section == "" {
		start = 0
	}
	for i, line := range lines {
		trim := strings.TrimSpace(line)
		if !strings.HasPrefix(trim, "[") {
			continue
		}
		if !strings.HasSuffix(trim, "]") {
			return nil, errTarget
		}
		if start >= 0 && end == len(lines) {
			end = i
		}
		if trim == "["+section+"]" {
			if start >= 0 {
				return nil, errTarget
			}
			start = i + 1
		}
	}
	if start < 0 {
		lines = append(lines, "["+section+"]")
		start = len(lines)
		end = start
	}
	seen := map[string]bool{}
	for i := start; i < end; i++ {
		key, _, ok := strings.Cut(lines[i], "=")
		key = strings.TrimSpace(key)
		if !ok {
			continue
		}
		v, ok := values[key]
		if !ok {
			continue
		}
		if seen[key] {
			return nil, errTarget
		}
		seen[key] = true
		lines[i] = key + "=\"" + v + "\""
	}
	var added []string
	for _, k := range slices.Sorted(maps.Keys(values)) {
		if !seen[k] {
			added = append(added, k+"=\""+values[k]+"\"")
		}
	}
	return []byte(strings.Join(slices.Insert(lines, end, added...), "\n") + "\n"), nil
}

var systemConfigLock sync.Mutex

const resetTimezone = "/usr/local/emhttp/webGui/include/ResetTZ.php"

func (n NativeSystem) emhttpSettings(ctx context.Context, action string, v map[string]string) (Reference, error) {
	zone := v["timeZone"]
	if zone != "" {
		if _, e := time.LoadLocation(zone); e != nil || zone == "Local" {
			return Reference{}, ErrNotApplied
		}
	}
	params := url.Values{}
	before, e := systemFile(n.path(systemVar), 1<<20)
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	live := parseINI(string(before))[""]
	keys := []string{"USE_NTP", "timeZone", "NTP_SERVER1", "NTP_SERVER2", "NTP_SERVER3", "NTP_SERVER4"}
	if action == "system.identification.update" {
		keys = []string{"NAME", "COMMENT", "SYS_MODEL"}
	}
	for _, k := range keys {
		if prior, ok := live[k]; ok || action == "system.identification.update" {
			params.Set(k, prior)
		}
	}
	for k, val := range v {
		params.Set(k, val)
	}
	if action == "system.identification.update" {
		if params.Get("NAME") == "" {
			return Reference{}, ErrNotApplied
		}
		// Native emcmd posts to http://localhost/update on emhttpd's Unix
		// socket. Match the request context fields on Identification.page.
		params.Set("server_https", "")
		params.Set("server_name", "localhost")
		params.Set("server_addr", "127.0.0.1")
		params.Set("changeNames", "Apply")
	} else {
		params.Set("setDateTime", "apply")
		// In manual mode emhttpd requires the local civil time from the
		// DateTime form, including when only the synchronization mode changes.
		if params.Get("USE_NTP") == "no" {
			effectiveZone := params.Get("timeZone")
			location, err := time.LoadLocation(effectiveZone)
			if effectiveZone == "" || effectiveZone == "Local" || err != nil {
				return Reference{}, ErrNotApplied
			}
			now := time.Now()
			if n.now != nil {
				now = n.now()
			}
			params.Set("newDateTime", now.In(location).Format(time.DateTime))
		}
		if zone != "" && live["timeZone"] != zone {
			if _, e := n.tool.run(ctx, "/usr/bin/php", "-d", "short_open_tag=1", resetTimezone); e != nil {
				return Reference{}, e
			}
		}
	}
	if _, e := n.tool.run(ctx, emcmd, params.Encode()); e != nil {
		return Reference{}, e
	}
	timer := time.NewTicker(100 * time.Millisecond)
	defer timer.Stop()
	wait, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for {
		b, e := systemFile(n.path(systemVar), 1<<20)
		if e == nil {
			live := parseINI(string(b))[""]
			if valuesMatch(live, v) && n.timezoneApplied(zone) &&
				(action != "system.identification.update" || n.identificationApplied(v)) {
				return Reference{Ref: hash(params.Encode())}, nil
			}
		}
		select {
		case <-wait.Done():
			return Reference{}, wait.Err()
		case <-timer.C:
		}
	}
}

func (n NativeSystem) identificationApplied(values map[string]string) bool {
	saved, err := n.getConfig(ident)
	if err != nil || !valuesMatch(parseINI(string(saved))[""], values) {
		return false
	}
	if name, changed := values["NAME"]; changed {
		hostname, err := systemFile(n.path("/proc/sys/kernel/hostname"), 4096)
		return err == nil && strings.TrimSpace(string(hostname)) == name
	}
	return true
}

// Unraid links /etc/localtime to the selected zoneinfo file. Reading the
// link also distinguishes zones with identical UTC offsets.
func (n NativeSystem) timezoneApplied(zone string) bool {
	if zone == "" {
		return true
	}
	target, err := os.Readlink(n.path("/etc/localtime"))
	return err == nil && target == "/usr/share/zoneinfo/"+zone
}

func valuesMatch(actual, desired map[string]string) bool {
	for k, v := range desired {
		got, ok := actual[k]
		if !ok || got != v {
			return false
		}
	}
	return true
}
func (n NativeSystem) agentState(v map[string]string) (bool, string, error) {
	if !catalog.SystemSettingsValid("system.notifications.agents.update", v) {
		return false, "", errTarget
	}
	base := "/boot/config/plugins/dynamix/notifications/"
	var state bool
	var sig string
	for _, dir := range []string{"agents", "agents-disabled"} {
		b, e := systemFile(n.path(base+dir+"/"+v["agent"]+".sh"), 1<<20)
		if errors.Is(e, fs.ErrNotExist) {
			continue
		}
		if e != nil || sig != "" {
			return false, "", errTarget
		}
		state = dir == "agents"
		sig = disk.Hash(b)
	}
	if sig == "" {
		return n.agentUnconfigured(v)
	}
	return state, sig, nil
}
func (n NativeSystem) updateAgent(ctx context.Context, v map[string]string) (Reference, error) {
	enabled, before, e := n.agentState(v)
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	want := v["enabled"] == "yes"
	if enabled != want {
		verb := "disable"
		if want {
			verb = "enable"
		}
		if _, e = n.tool.run(ctx, "/usr/local/emhttp/webGui/scripts/agent", verb, v["agent"]+".sh"); e != nil {
			return Reference{}, e
		}
	}
	after, sig, e := n.agentState(v)
	if e != nil || after != want || sig != before {
		return Reference{}, errTarget
	}
	return Reference{Ref: v["agent"] + ":" + v["enabled"]}, nil
}
func (n NativeSystem) updateSettings(ctx context.Context, action string, v map[string]string, secret string) (Reference, error) {
	systemConfigLock.Lock()
	defer systemConfigLock.Unlock()
	switch action {
	case "system.time.settings.update":
		return n.clockSettings(ctx, v)
	case "system.identification.update":
		return n.emhttpSettings(ctx, action, v)
	case "system.notifications.agents.update":
		return n.updateAgent(ctx, v)
	}
	spec, ok := systemConfig[action]
	if !ok {
		return Reference{}, ErrNotApplied
	}
	b, e := n.getConfig(spec.path)
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	values := maps.Clone(v)
	delete(values, "credential_ref")
	if secret != "" {
		encoded, e := n.encodeSMTP(ctx, secret)
		if e != nil {
			return Reference{}, ErrNotApplied
		}
		values["AuthPass"] = encoded
	}
	if action == "system.language.update" && v["locale"] != "" {
		if _, e := os.Stat(n.path("/usr/local/emhttp/languages/" + v["locale"] + "/translations.txt")); e != nil {
			return Reference{}, ErrNotApplied
		}
	}
	if action == "system.php.settings.update" {
		values["log_errors"] = "1"
		values["error_log"] = "/var/log/phplog"
		values["display_startup_errors"] = "0"
	}
	if action == "system.notifications.settings.update" {
		cfg := parseINI(string(b))["notify"]
		if cfg == nil {
			cfg = map[string]string{}
		}
		for k, v := range values {
			cfg[k] = v
		}
		// The browser entity bit is derived from all three importance masks.
		if _, a := values["normal"]; a || values["warning"] != "" || values["alert"] != "" {
			defaults, e := systemFile(n.path("/usr/local/emhttp/plugins/dynamix/default.cfg"), 1<<20)
			if e != nil {
				return Reference{}, ErrNotApplied
			}
			def := parseINI(string(defaults))["notify"]
			entity := "0"
			for _, k := range []string{"normal", "warning", "alert"} {
				mask := cfg[k]
				if mask == "" {
					mask = def[k]
				}
				if len(mask) != 1 || mask[0] < '0' || mask[0] > '7' {
					return Reference{}, ErrNotApplied
				}
				if (mask[0]-'0')&1 != 0 {
					entity = "1"
				}
			}
			values["entity"] = entity
		}
	}
	out, e := patchSystemSection(b, spec.section, values)
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	var tool string
	var args []string
	merged := parseINI(string(out))[spec.section]
	if spec.path == dynamixCFG {
		defaults, e := n.getConfig("/usr/local/emhttp/plugins/dynamix/default.cfg")
		if e != nil {
			return Reference{}, ErrNotApplied
		}
		effective := map[string]string{}
		maps.Copy(effective, parseINI(string(defaults))[spec.section])
		maps.Copy(effective, merged)
		merged = effective
	}
	if action == "system.smtp.update" && secret != "" && merged["AuthMethod"] == "none" {
		return Reference{}, ErrNotApplied
	}
	if folder, ok := v["server_folder"]; ok {
		if st, e := os.Stat(n.path(folder)); e != nil || !st.IsDir() {
			return Reference{}, ErrNotApplied
		}
	}
	switch action {
	case "system.console.settings.update":
		keyboard := merged["keyboard_layout"]
		if keyboard == "" {
			keyboard = "us"
		}
		blank := merged["screen_blank"]
		if blank == "" {
			blank = "default"
		}
		history := merged["persist_bash_history"]
		if history == "" {
			history = "0"
		}
		fields := map[string]string{"keyboard_layout": keyboard, "screen_blank": blank, "persist_bash_history": history}
		if !catalog.SystemSettingsValid(action, fields) {
			return Reference{}, ErrNotApplied
		}

	case "system.php.settings.update":
		tool = "/etc/rc.d/rc.php-fpm"
		args = []string{"reload"}
	case "system.syslog.settings.update":
		tool = "/usr/local/emhttp/webGui/scripts/rsyslog_config"
	case "system.notifications.settings.update":
		tool = notificationTool
		args = []string{"cron-init"}
	case "system.smtp.update":
		tool = notificationTool
		args = []string{"smtp-init"}
	}
	if e = n.writeSettingsFile(spec.path, b, out, secret != ""); e != nil {
		return Reference{}, e
	}
	if action == "system.console.settings.update" {
		if e := n.consoleUpdate(ctx, v, merged, parseINI(string(b))[spec.section]); e != nil {
			return Reference{}, e
		}
	}
	if tool != "" {
		if _, e = n.tool.run(ctx, tool, args...); e != nil {
			return Reference{}, e
		}
	}
	actual, e := n.getConfig(spec.path)
	if e != nil || !valuesMatch(parseINI(string(actual))[spec.section], values) {
		return Reference{}, errTarget
	}
	if action == "system.syslog.settings.update" {
		if e := n.verifySyslog(v, merged); e != nil {
			return Reference{}, e
		}
	}
	if action == "system.notifications.settings.update" {
		jobs := map[string]string{"system": "monitor", "unraidos": "unraid-check", "version": "plugin-check", "docker_update": "docker-check", "language_update": "language-check", "status": "status-check"}
		for k, job := range jobs {
			schedule, ok := v[k]
			if !ok {
				continue
			}
			b, e := systemFile(n.path("/boot/config/plugins/dynamix/"+job+".cron"), 65536)
			if schedule == "" {
				if !errors.Is(e, fs.ErrNotExist) {
					return Reference{}, errTarget
				}
				continue
			}
			if e != nil || !strings.Contains(string(b), "\n"+schedule+" ") {
				return Reference{}, errTarget
			}
		}
	}
	if action == "system.smtp.update" {
		cfg, e := systemFile(n.path("/etc/ssmtp/ssmtp.conf"), 1<<20)
		if e != nil {
			return Reference{}, e
		}
		live := parseINI(string(cfg))[""]
		if (v["server"] != "" || v["port"] != "") && live["Mailhub"] != merged["server"]+":"+merged["port"] {
			return Reference{}, errTarget
		}
		if secret != "" {
			matched := false
			for _, line := range strings.Split(string(cfg), "\n") {
				if value, ok := strings.CutPrefix(line, "AuthPass="); ok {
					if value != secret {
						return Reference{}, errTarget
					}
					matched = true
				}
			}
			if !matched {
				return Reference{}, errTarget
			}
		}
		for k, liveKey := range map[string]string{"AuthUser": "AuthUser", "UseTLS": "UseTLS", "UseSTARTTLS": "UseSTARTTLS", "root": "Root"} {
			if val, ok := v[k]; ok && live[liveKey] != val {
				return Reference{}, errTarget
			}
		}
	}
	return Reference{Ref: disk.Hash(actual)}, nil
}

// Confirm the active configuration generated by the 7.4.1 rsyslog_config
// script whenever the requested option applies to an enabled server.
func (n NativeSystem) verifySyslog(v, merged map[string]string) error {
	_, host := v["remote_server"]
	_, port := v["remote_port"]
	_, proto := v["remote_protocol"]
	if host || port || proto {
		b, e := systemFile(n.path("/etc/rsyslog.conf"), 1<<20)
		if e != nil {
			return e
		}
		address := merged["remote_server"]
		port := merged["remote_port"]
		if port == "" {
			port = "514"
		}
		prefix := "@@"
		if merged["remote_protocol"] == "udp" {
			prefix = "@"
		}
		observed := false
		for _, row := range strings.Split(string(b), "\n") {
			row = strings.TrimSpace(row)
			if !strings.HasPrefix(row, "*.* @") {
				continue
			}
			if address == "" {
				return errTarget
			}
			if row == "*.* "+prefix+address+":"+port {
				observed = true
			}
		}
		if address != "" && !observed {
			return errTarget
		}
	}
	_, rotating := v["log_rotation"]
	if merged["local_server"] == "1" && (v["log_size"] != "" || v["log_files"] != "" || rotating) {
		b, e := systemFile(n.path("/etc/logrotate.d/rsyslog.local"), 1<<20)
		if merged["log_rotation"] == "" {
			if errors.Is(e, fs.ErrNotExist) {
				return nil
			}
			return errTarget
		}
		if e != nil || !strings.Contains(string(b), "size "+merged["log_size"]+"\n") || !strings.Contains(string(b), "rotate "+merged["log_files"]+"\n") {
			return errTarget
		}
	}
	return nil
}
