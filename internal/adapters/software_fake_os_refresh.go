package adapters

import (
	"context"
	"maps"
	"strings"

	"github.com/lrvy/unraid-cli/internal/disk"
)

func (f FakeSoftware) osRefreshGeneration() string {
	return hash(strings.Join([]string{f.Versions["host"], f.Versions[osRefreshAction], f.OS["installed"], f.OS["report_status"]}, "\x00"))
}

func (f FakeSoftware) OSRefreshVersion(context.Context) (string, error) {
	defer f.locked("osRefreshVersion")()
	if f.Versions["host"] == "" || f.OS["installed"] == "" {
		return "", errTarget
	}
	return f.osRefreshGeneration(), nil
}

func (f FakeSoftware) RefreshOS(ctx context.Context, expected string) (Reference, error) {
	if err := authorize(ctx, osRefreshAction, "host"); err != nil {
		return Reference{}, err
	}
	defer f.locked("refreshOS")()
	installed := f.OS["installed"]
	if installed == "" || f.Versions["host"] == "" || f.Fail["host"] || expected != f.osRefreshGeneration() {
		return Reference{}, ErrNotApplied
	}
	values := map[string]string{"installed": installed, "report_current_version": installed, "report_branch": "stable"}
	result := installed
	var err error
	delete(f.OS, "report_sha256")
	if f.Fail[osRefreshAction] {
		for _, field := range []string{"report_version", "report_available", "report_eligible"} {
			delete(f.OS, field)
		}
		values["report_status"] = "failed"
		result = "failed"
		err = ErrOSRefreshFailed
	} else {
		values["report_version"] = installed
		values["report_available"] = "false"
		values["report_eligible"] = "true"
		values["report_status"] = "up_to_date"
		if report := f.Configs["os-publisher-report"]; report["newer"] == "true" {
			result = report["version"]
			values["report_status"], values["report_available"] = "update_available", "true"
			values["report_version"], values["report_eligible"] = result, report["eligible"]
			if report["eligible"] == "true" && validPublisherSHA(report["sha256"]) {
				values["report_sha256"] = report["sha256"]
			}
		}
	}
	maps.Copy(f.OS, values)
	f.Versions[osRefreshAction] = disk.ID()
	return Reference{Ref: "os-release:" + installed + ":" + result, Values: values}, err
}
