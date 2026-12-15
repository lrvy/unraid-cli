package catalog

import (
	"errors"
	"maps"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const NotificationIDPattern = "^[A-Za-z0-9_@%+][A-Za-z0-9_.@%+ ^-]{0,247}\\.notify$"
const SyslogDownloadPattern = "^[a-z0-9][a-z0-9_.-]{0,90}-syslog(-[A-Za-z0-9_.-]+)?-[0-9]{8}-[0-9]{4}\\.zip$"

var sysBool = pattern("^[01]$")
var sysOpt = pattern("^(1|)$")
var sysDNS = pattern(`^([a-zA-Z0-9]([.a-zA-Z0-9-]{0,150}[a-zA-Z0-9])?|[A-Fa-f0-9:.]{2,45}|\[[A-Fa-f0-9:.]{2,45}\]|)$`)
var sysPort = pattern("^[1-9][0-9]{0,4}$")
var sysText = pattern(`^[\p{L}\p{M}\p{N} .,:/_+，。、：()-]{0,256}$`)

func systemChoices(v ...string) Schema {
	vals := make([]string, len(v))
	for i, s := range v {
		vals[i] = regexp.QuoteMeta(s)
	}
	return pattern("^(" + strings.Join(vals, "|") + ")$")
}

var systemSettings = fullSystemSettings(map[string]map[string]Schema{
	"system.identification.update": {
		"NAME":      pattern("^[A-Za-z0-9]([A-Za-z0-9.-]{0,13}[A-Za-z0-9])?$"),
		"COMMENT":   sysText,
		"SYS_MODEL": sysText,
	},
	"system.time.settings.update": {
		"timeZone":      pattern("^[A-Za-z0-9_+-]+(/[A-Za-z0-9_+-]+)*$"),
		"USE_NTP":       pattern("^(yes|no)$"),
		"NTP_SERVER1":   sysDNS,
		"NTP_SERVER2":   sysDNS,
		"NTP_SERVER3":   sysDNS,
		"NTP_SERVER4":   sysDNS,
		"NTP_POLL":      pattern("^(3|5|8|)$"),
		"PTP_SYNC":      pattern("^(yes|no)$"),
		"PTP_TRANSPORT": pattern("^(L2|UDPv4|UDPv6)$"),
		"PTP_MODE":      pattern("^(unicast|multicast)$"),
		"PTP_CLOCK":     pattern("^(hardware|software)$"),
		"PTP_PORT":      pattern("^[A-Za-z0-9_][A-Za-z0-9_.-]{0,14}$"),
		"PTP_SERVER1":   pattern("^[A-Fa-f0-9:.]{0,40}$"),
		"PTP_SERVER2":   pattern("^[A-Fa-f0-9:.]{0,40}$"),
		"PTP_SERVER3":   pattern("^[A-Fa-f0-9:.]{0,40}$"),
		"PTP_SERVER4":   pattern("^[A-Fa-f0-9:.]{0,40}$"),
	},
	"system.notifications.settings.update": {
		"normal":   pattern("^[0-7]$"),
		"warning":  pattern("^[0-7]$"),
		"alert":    pattern("^[0-7]$"),
		"position": pattern("^(top-left|top-right|bottom-left|bottom-right|center)$"),
		"date":     pattern("^(d-m-Y|m-d-Y|Y-m-d)$"),
		"time":     pattern("^(h:i A|H:i)$"),
	},
	"system.notifications.agents.update": {
		"credential_ref": uuid,
		"agent":          pattern("^[A-Za-z0-9_][A-Za-z0-9_.-]{0,63}$"),
		"enabled":        pattern("^(yes|no)$"),
	},
	"system.smtp.update": {
		"credential_ref": uuid,
		"AuthMethod":     pattern("^(none|login|cram-md5)$"),
		"AuthUser":       pattern("^[a-zA-Z0-9_.@+-]{1,128}$"),
		"server":         sysDNS,
		"port":           sysPort,
		"UseTLS":         pattern("^(YES|NO)$"),
		"UseSTARTTLS":    pattern("^(YES|NO)$"),
		"root":           pattern("^[A-Za-z0-9._+-]+@[A-Za-z0-9.-]+$"),
		"RcptTo":         pattern("^[A-Za-z0-9._+-]+@[A-Za-z0-9.-]+$"),
	},
	"system.syslog.settings.update": {
		"remote_server":   sysDNS,
		"remote_port":     sysPort,
		"remote_protocol": pattern("^(tcp|udp)$"),
		"log_rotation":    sysOpt,
		"log_size":        pattern("^(1|5|10|25|50|100|200|500)M$"),
		"log_files":       pattern("^[1-4]$"),
		"syslog_flash":    sysOpt,
		"syslog_shutdown": sysOpt,
	},
	"system.php.settings.update": {
		"error_reporting": pattern("^[0-9]{1,5}$"),
		"display_errors":  sysBool,
	},
	"system.console.settings.update": {
		"keyboard_layout":      pattern("^[a-zA-Z][a-zA-Z0-9_-]{0,39}$"),
		"screen_blank":         pattern("^(default|disabled|1|5|10|15|30|45|60)$"),
		"persist_bash_history": sysBool,
	},
	"system.display.settings.update": {
		"theme":          pattern("^(white|black|gray|azure)$"),
		"unit":           pattern("^(C|F)$"),
		"header":         pattern("^([a-fA-F0-9]{3}|[a-fA-F0-9]{6})$"),
		"width":          sysOpt,
		"total":          sysBool,
		"usage":          sysBool,
		"tty":            pattern("^(13|15|17)$"),
		"font":           pattern("^(56[.]25|68[.]75|)$"),
		"terminalButton": pattern("^(yes|no)$"),
	},
	"system.language.update": {
		"locale": pattern("^([a-z]{2}(_[A-Z]{2})?|)$"),
	},
})

func fullSystemSettings(spec map[string]map[string]Schema) map[string]map[string]Schema {
	display := spec["system.display.settings.update"]
	for _, k := range []string{"tabs", "resize", "wwn"} {
		display[k] = sysBool
	}
	for _, k := range []string{"headerdescription", "showBannerGradient", "favorites"} {
		display[k] = systemChoices("yes", "no")
	}
	for _, k := range []string{"headermetacolor", "background"} {
		display[k] = display["header"]
	}
	display["raw"] = sysOpt
	display["banner"] = systemChoices("", "image")
	display["users"] = systemChoices("Tasks:3", "UserPreferences")
	display["headerLogo"] = systemChoices("", "theme")
	display["text"] = systemChoices("0", "1", "2", "10", "20", "11", "21")
	display["number"] = systemChoices(".,", ". ", ".", ",.", ", ", ",")
	display["scale"] = systemChoices("-1", "0", "1", "2", "3", "4", "5")
	n := spec["system.notifications.settings.update"]
	for _, k := range []string{"unraid", "plugin", "docker_notify", "language_notify", "report"} {
		n[k] = n["normal"]
	}
	n["path"] = systemChoices("/tmp/notifications", "/boot/config/plugins/dynamix/notifications")
	n["system"] = systemChoices("", "*/1 * * * *")
	for k, minute := range map[string]string{"unraidos": "11", "version": "10", "docker_update": "10", "language_update": "10"} {
		n[k] = systemChoices("", minute+" */6 * * *", minute+" 0,12 * * *", minute+" 0 * * *", minute+" 0 * * 1", minute+" 0 1 * *")
	}
	n["status"] = systemChoices("", "20 * * * *", "20 */2 * * *", "20 */6 * * *", "20 */8 * * *", "20 0,12 * * *", "20 0 * * *", "20 0 * * 1", "20 0 1 * *")
	log := spec["system.syslog.settings.update"]
	log["local_server"] = sysOpt
	log["server_protocol"] = systemChoices("udp", "tcp", "both")
	log["server_port"] = sysPort
	log["server_folder"] = pattern("^/mnt/user/[A-Za-z0-9_][A-Za-z0-9_ .-]{0,126}$")
	log["server_filename"] = systemChoices("syslog-%FROMHOST-IP%.log", "syslog-%HOSTNAME%.log", "syslog-%FROMHOST%.log")
	log["log_size"] = systemChoices("1M", "2M", "5M", "10M", "20M", "50M", "100M", "200M", "500M")
	smtp := spec["system.smtp.update"]
	smtp["SetEmailPriority"] = systemChoices("False", "True")
	smtp["Subject"] = sysText
	return spec
}
func SystemSettingsValid(id string, fields map[string]string) bool {
	spec, ok := systemSettings[id]
	if !ok || len(fields) == 0 {
		return false
	}
	for k, v := range fields {
		s, ok := spec[k]
		if !ok || !s.Valid(v) {
			return false
		}
		if (k == "server" || k == "remote_server" || strings.HasPrefix(k, "NTP_SERVER")) && strings.Contains(v, ":") {
			if net.ParseIP(strings.TrimSuffix(strings.TrimPrefix(v, "["), "]")) == nil {
				return false
			}
		}
		if k == "port" || k == "remote_port" || k == "server_port" {
			p, e := strconv.Atoi(v)
			if e != nil || p > 65535 {
				return false
			}
		}
	}
	return id != "system.notifications.agents.update" || (fields["agent"] != "" && fields["enabled"] != "")
}
func systemManagementActions() []Action {
	ref := runSchema(Object(map[string]Schema{"ref": Str}, "ref"))
	var list []Action
	add := func(id, effect, kind string, p map[string]Schema, required []string, out Schema, ev string) {
		p["target"] = targetSchema(kind)
		if kind != "host" && !collection(id) {
			required = append(required, "target")
		}
		list = append(list, Action{ID: id, Effect: effect, Target: kind, Input: Object(p, required...), Output: out, Evidence: ev, Requires: systemRequirements(id), Preflight: effect != "read"})
	}
	for _, id := range slices.Sorted(maps.Keys(systemSettings)) {
		var req []string
		if id == "system.notifications.agents.update" {
			req = []string{"agent", "enabled"}
		}
		add(id, "write", "host", maps.Clone(systemSettings[id]), req, ref, "Read back selected native settings")
	}
	for _, v := range []string{"archive", "delete", "hide"} {
		add("system.notifications."+v, "write", "notification", map[string]Schema{}, nil, ref, "Read back named notification in unread and archive stores")
	}
	file := Object(map[string]Schema{"file": Str, "size": Number}, "file", "size")
	add("system.logs.list", "read", "host", map[string]Schema{}, nil, Object(map[string]Schema{"items": {Type: "array", Items: &file}}, "items"), "Log names and byte sizes")
	add("system.logs.get", "read", "host", map[string]Schema{"file": pattern("^(runtime|flash|remote)/[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,127}$")}, []string{"file"}, Object(map[string]Schema{"file": Str, "text": Str, "truncated": Bool}, "file", "text", "truncated"), "Bounded tail of a regular log file")
	add("system.logs.delete", "write", "host", map[string]Schema{"file": pattern(SyslogDownloadPattern)}, []string{"file"}, ref, "Absence of the WebGUI syslog download ZIP")
	for _, v := range []string{"reboot", "shutdown"} {
		fields := map[string]Schema{"confirm": systemChoices(v)}
		if v == "reboot" {
			fields["safe_mode"] = systemChoices("yes", "no")
		}
		add("system."+v, "exec", "host", fields, []string{"confirm"}, ref, "Independent power-state observation required after dispatch")
	}
	task := Object(map[string]Schema{"id": Str, "type": Str, "status": Str, "created": Number, "finished": Number, "abort_requested": Number}, "id", "type", "status", "created")
	add("system.tasks.list", "read", "task", map[string]Schema{}, nil, Object(map[string]Schema{"items": {Type: "array", Items: &task}}, "items"), "Native TaskQueue records")
	add("system.tasks.get", "read", "task", map[string]Schema{}, nil, task, "Native task status by ID")
	add("system.tasks.log", "read", "task", map[string]Schema{}, nil, Object(map[string]Schema{"file": Str, "text": Str, "truncated": Bool}, "file", "text", "truncated"), "Bounded native task log")
	for _, v := range []string{"cancel", "dismiss"} {
		add("system.tasks."+v, "write", "task", map[string]Schema{}, nil, ref, "Native queue record and cancellation process-group observation")
	}
	list = append(list, Action{ID: "system.tasks.clear", Requires: systemRequirements("system.tasks.clear"), Target: "task", Effect: "write", Preflight: true, Input: Object(map[string]Schema{"targets": array(targetSchema("task"), maxExplicitTargets)}, "targets"), Output: ref, Evidence: "Absence of each selected terminal task, with separate outcomes"})
	return list
}
func validateSystemInput(id string, m M) error {
	if _, ok := systemSettings[id]; !ok {
		return nil
	}
	v := map[string]string{}
	for k, x := range m {
		if k != "target" {
			s, ok := x.(string)
			if !ok {
				return errors.New("invalid setting")
			}
			v[k] = s
		}
	}
	if !SystemSettingsValid(id, v) {
		return errors.New("invalid system setting")
	}
	return nil
}
func notificationListSchema() Schema {
	row := Object(map[string]Schema{"id": Str, "state": Str, "values": {Type: "object"}}, "id", "state", "values")
	return Object(map[string]Schema{"items": {Type: "array", Items: &Str}, "records": {Type: "array", Items: &row}}, "items", "records")
}

func systemRequirements(id string) []string {
	switch id {
	case "system.time.set":
		return []string{"system_date", "/var/local/emhttp"}
	case "system.time.settings.update":
		return []string{"emcmd", "php", "system_reset_timezone", "/var/local/emhttp"}
	case "system.identification.update":
		return []string{"emcmd", "/var/local/emhttp"}
	case "system.notifications.archive", "system.notifications.settings.update", "system.smtp.update":
		return []string{"system_notify", "/boot/config/plugins"}
	case "system.notifications.delete", "system.notifications.hide", "system.display.settings.update", "system.language.update":
		return []string{"/boot/config/plugins"}
	case "system.notifications.agents.update":
		return []string{"system_notify_agent", "/boot/config/plugins"}
	case "system.php.settings.update":
		return []string{"system_php_fpm"}
	case "system.console.settings.update":
		return []string{"system_console", "/boot/config/plugins"}
	case "system.syslog.settings.update":
		return []string{"system_syslog", "/boot/config"}
	case "system.diagnostics.export":
		return []string{"system_diagnostics", "system_unshare", "system_chroot", "system_setpriv", "system_mount"}
	case "system.reboot":
		return []string{"system_reboot", "/var/local/emhttp"}
	case "system.shutdown":
		return []string{"system_poweroff", "/var/local/emhttp"}
	case "system.tasks.list", "system.tasks.get", "system.tasks.log":
		return []string{"system_task_queue", "/var/local/emhttp"}
	case "system.tasks.cancel", "system.tasks.dismiss", "system.tasks.clear":
		return []string{"system_task_queue", "php", "/var/local/emhttp"}
	}
	return nil
}
