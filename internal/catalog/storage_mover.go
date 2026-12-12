package catalog

// MoverSettings.page offers four schedule shapes and an explicit disabled
// state. No free-form crontab, command, month or simultaneous day selectors.
const moverMinute = "(0|5|[1-5][05])"
const moverHour = "(0|[1-9]|1[0-9]|2[0-3])"
const moverDay = "([1-9]|[12][0-9]|3[01])"
const moverSchedulePattern = `^(disabled|0 \*/(1|2|3|4|6|8) \* \* \*|` + moverMinute + " " + moverHour + ` (\* \* (\*|[0-6])|` + moverDay + ` \* \*))$`

func ValidMoverSchedule(s string) bool { return pattern(moverSchedulePattern).Valid(s) }

func storageMoverActions() []Action {
	kind := targetSchema("host")
	evidence := runSchema(Object(map[string]Schema{"ref": Str, "values": {Type: "object"}}, "ref"))
	return []Action{
		{ID: "storage.mover.run", Effect: "exec", Target: "host", Preflight: true, Input: Object(map[string]Schema{"target": kind}), Output: evidence, Requires: []string{"mover", "/var/local/emhttp", "/boot/config"}, Evidence: "Native mover PID, start and finish markers and exit status; lookup continues observation after a disconnect"},
		{ID: "storage.mover.settings.update", Effect: "write", Target: "host", Preflight: true, Input: Object(map[string]Schema{"target": kind, "schedule": pattern(moverSchedulePattern), "logging": pattern("^(yes|no)$"), "progress": pattern("^(yes|no)$")}), Output: evidence, Requires: []string{"emcmd", "/var/local/emhttp", "/boot/config"}, Evidence: "Saved mover settings and observed cron state, including dormant scheduling on a stopped array"},
		{ID: "storage.newperms.apply", Effect: "exec", Target: "share", Preflight: true, Input: Object(map[string]Schema{"target": targetSchema("share"), "confirm": Bool}, "target", "confirm"), Output: evidence, Requires: []string{"/var/local/emhttp"}, Evidence: "Ownership and permissions verified for the authorized share tree"},
	}
}
