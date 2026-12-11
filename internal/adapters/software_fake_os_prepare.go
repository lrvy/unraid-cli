package adapters

import (
	"context"
	"strings"
)

func (f FakeSoftware) osPreparedSubject(version, releaseSHA, pluginSHA string) string {
	return hash(strings.Join([]string{f.Versions["host"], f.Versions["os-registration"], f.OS["installed"], version, releaseSHA, pluginSHA}, "\x00"))
}

func (f FakeSoftware) osPrepareGeneration(selection OSReleaseSelection) (string, error) {
	version := selection.Version
	if version == "" {
		if f.OS["report_status"] != "update_available" || f.OS["report_eligible"] != "true" || f.OS["report_sha256"] != selection.SHA256 {
			return "", ErrNotApplied
		}
		version = f.OS["report_version"]
	} else if f.OS["report_version"] == version && (f.OS["report_eligible"] == "false" || f.OS["report_sha256"] != "" && f.OS["report_sha256"] != selection.SHA256) {
		return "", ErrNotApplied
	}
	if !validPublisherSHA(selection.SHA256) || !validPublisherVersion(version) || version == f.OS["installed"] || f.Versions["os-registration"] == "" || f.Versions["host"] == "" {
		return "", ErrNotApplied
	}
	return hash(strings.Join([]string{f.Versions["host"], f.Versions["os-registration"], f.OS["installed"], version, selection.SHA256, selection.Version, f.OS["target"], f.OS["candidate_sha256"]}, "\x00")), nil
}

func (f FakeSoftware) OSPrepareVersion(ctx context.Context, selection OSReleaseSelection) (string, error) {
	if err := authorize(ctx, osPrepareAction, "host"); err != nil {
		return "", err
	}
	defer f.locked("osPrepareVersion")()
	return f.osPrepareGeneration(selection)
}

func (f FakeSoftware) PrepareOS(ctx context.Context, selection OSReleaseSelection, expected string) (Reference, error) {
	if err := authorize(ctx, osPrepareAction, "host"); err != nil {
		return Reference{}, err
	}
	defer f.locked("prepareOS")()
	current, err := f.osPrepareGeneration(selection)
	response := f.Configs["os-release:"+selection.SHA256]
	version, manifest := response["version"], response["manifest"]
	wantVersion := selection.Version
	if wantVersion == "" {
		wantVersion = f.OS["report_version"]
	}
	if err != nil || current != expected || version != wantVersion || manifest == "" || f.Fail[osPrepareAction] {
		return Reference{}, ErrNotApplied
	}
	pluginSHA := hash(manifest)
	f.OS["target"], f.OS["candidate_sha256"] = version, pluginSHA
	f.OS["prepared_registration"] = f.osPreparedSubject(version, selection.SHA256, pluginSHA)
	return Reference{Ref: "os-release-plg:" + version + ":" + pluginSHA, Values: map[string]string{"version": version, "release_sha256": selection.SHA256, "plugin_sha256": pluginSHA}}, nil
}
