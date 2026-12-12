package catalog

func flashBackupActions() []Action {
	ref := Object(map[string]Schema{"ref": uuid, "expires_at": Str, "values": {Type: "object"}}, "ref")
	meta := Object(map[string]Schema{"id": uuid, "filename": Str, "expires": Str, "size_bytes": Number, "sha256": pattern(`^[a-f0-9]{64}$`)}, "id", "filename", "expires", "size_bytes", "sha256")
	target := targetSchema("host")
	return []Action{
		{ID: "storage.flash.backup.create", Effect: "exec", Target: "host", Preflight: true, Requires: []string{"flash_backup", "/boot/config"}, Input: Object(map[string]Schema{"target": target, "compression": {Type: "integer", Maximum: 9}}), Output: runSchema(ref), Evidence: "Validated native boot ZIP, byte size, SHA-256 and expiring owner-bound reference"},
		{ID: "storage.flash.backup.download", Effect: "read", Target: "host", Input: Schema{Type: "object", OneOf: []Schema{Object(map[string]Schema{"target": target, "backup_ref": uuid}, "backup_ref"), Object(map[string]Schema{"target": target, "filename": pattern(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,151}-boot-backup-[0-9]{8}-[0-9]{4}\.zip$`)}, "filename")}}, Output: meta, Evidence: "Authorized saved native backup reference. Fetch ZIP bytes with artifact get"},
	}
}
