package capabilities

import "maps"

func init() {
	maps.Copy(paths, map[string]string{
		"system_date": "/bin/date", "system_notify": "/usr/local/emhttp/webGui/scripts/notify",
		"system_notify_agent": "/usr/local/emhttp/webGui/scripts/agent", "system_diagnostics": "/usr/local/emhttp/webGui/scripts/diagnostics",
		"system_php_fpm": "/etc/rc.d/rc.php-fpm", "system_console": "/usr/local/emhttp/webGui/scripts/console",
		"system_syslog": "/usr/local/emhttp/webGui/scripts/rsyslog_config", "system_poweroff": "/sbin/poweroff", "system_reboot": "/sbin/reboot",
		"system_unshare": "/usr/bin/unshare", "system_chroot": "/usr/bin/chroot",
		"system_setpriv": "/usr/bin/setpriv", "system_mount": "/sbin/mount",
		"system_reset_timezone": "/usr/local/emhttp/webGui/include/ResetTZ.php",
		"system_task_queue":     "/usr/local/emhttp/plugins/dynamix/include/TaskQueue.php",
	})
}
