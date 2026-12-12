package adapters

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
)

const (
	guiReleaseCache = "/tmp/unraidcheck/result.json"
	guiReleasePLG   = "/usr/local/emhttp/plugins/unRAIDServer/unRAIDServer.plg"
	guiReleasePatch = "/tmp/Patcher/patches.json"
)

// The GUI can check a Patcher combinedVersion as well as an OS image version.
var guiVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(?:[.+-][A-Za-z0-9]+)*$`)
var guiBranch = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

func validGUIVersion(version string) bool {
	return len(version) <= 64 && guiVersion.MatchString(version)
}

// Only the presence of a publisher error is public. Its text, like any
// unrecognized response fields or additional query parameters, is discarded.
type releaseError bool

func (e *releaseError) UnmarshalJSON([]byte) error {
	*e = true
	return nil
}

type guiReleaseReport struct {
	Params struct {
		Current string `json:"current_version"`
		Branch  string `json:"branch"`
		AltURL  string `json:"altUrl"`
	} `json:"params"`
	Version  string       `json:"version"`
	Name     string       `json:"name"`
	Digest   string       `json:"sha256"`
	Newer    *bool        `json:"isNewer"`
	Eligible *bool        `json:"isEligible"`
	Error    releaseError `json:"error"`
}

// All inputs have fixed locations. Pin the protected parent and open the
// final name without following links, including when a cache is being replaced.
func readReleaseFile(path string) ([]byte, error) {
	dir := filepath.Dir(path)
	parent, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if err := protectedPluginCache(path); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	opened, err := root.Stat(".")
	if err != nil || !os.SameFile(parent, opened) {
		return nil, errTarget
	}
	f, err := root.OpenFile(filepath.Base(path), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0022 != 0 || st.Size() > maxManifest {
		return nil, errTarget
	}
	stat := st.Sys().(*syscall.Stat_t)
	if stat.Nlink != 1 || stat.Uid != uint32(os.Geteuid()) {
		return nil, errTarget
	}
	b, err := io.ReadAll(io.LimitReader(f, maxManifest+1))
	if err != nil || int64(len(b)) != st.Size() {
		return nil, errTarget
	}
	return b, nil
}

// Match the request identity assembled by 7.4.1 UnraidOsCheck. A Patcher
// record from a previous OS installation has no bearing on the current check.
func (n NativeSoftware) guiReleaseIdentity(installed string) (current, branch string, err error) {
	b, err := readReleaseFile(n.path(guiReleasePLG))
	if err != nil {
		return "", "", err
	}
	m, err := parsePlugin(b)
	if err != nil || m.Name != "unRAIDServer" || m.Version != installed || !guiBranch.MatchString(m.Category) {
		return "", "", errTarget
	}
	b, err = readReleaseFile(n.path(guiReleasePatch))
	if errors.Is(err, os.ErrNotExist) {
		return installed, m.Category, nil
	}
	var patch struct {
		UnraidVersion string `json:"unraidVersion"`
		Combined      string `json:"combinedVersion"`
	}
	if err != nil || json.Unmarshal(b, &patch) != nil {
		return "", "", errTarget
	}
	if patch.UnraidVersion != installed || patch.Combined == "" {
		return installed, m.Category, nil
	}
	suffix, ok := strings.CutPrefix(patch.Combined, installed)
	if !ok || suffix != "" && !strings.ContainsRune(".+-", rune(suffix[0])) || !validGUIVersion(patch.Combined) {
		return "", "", errTarget
	}
	return patch.Combined, m.Category, nil
}

func (n NativeSoftware) guiReleaseStatus(ctx context.Context, values map[string]string) string {
	data, err := readReleaseFile(n.path(guiReleaseCache))
	if errors.Is(err, os.ErrNotExist) {
		return "not_checked"
	}
	if err != nil {
		return "invalid"
	}
	return n.projectReleaseReport(ctx, data, values)
}

func (n NativeSoftware) projectReleaseReport(ctx context.Context, data []byte, values map[string]string) string {
	var report guiReleaseReport
	if json.Unmarshal(data, &report) != nil || !validGUIVersion(report.Params.Current) || !guiBranch.MatchString(report.Params.Branch) {
		return "invalid"
	}
	current, branch, err := n.guiReleaseIdentity(values["installed"])
	if err != nil || report.Params.Current != current || report.Params.Branch != branch ||
		report.Params.AltURL != "" && report.Params.AltURL != "https://releases.unraid.net/os" {
		return "stale"
	}
	values["report_current_version"] = current
	values["report_branch"] = branch
	if report.Error {
		return "failed"
	}
	if !validGUIVersion(report.Version) || report.Newer == nil || report.Eligible == nil ||
		report.Name != "" && report.Name != "Unraid "+report.Version {
		return "invalid"
	}
	if report.Digest != "" {
		d, err := hex.DecodeString(report.Digest)
		if err != nil || len(d) != 32 {
			return "invalid"
		}
	}
	cmp, err := n.Tool.run(ctx, osPHP, "-r", osCompare, "--", report.Version, current)
	if err != nil || cmp != "-1" && cmp != "0" && cmp != "1" || (cmp == "1") != *report.Newer {
		return "invalid"
	}
	values["report_version"] = report.Version
	values["report_available"] = strconv.FormatBool(*report.Newer)
	values["report_eligible"] = strconv.FormatBool(*report.Eligible)
	if *report.Newer {
		if *report.Eligible && report.Digest != "" {
			values["report_sha256"] = strings.ToLower(report.Digest)
		}
		return "update_available"
	}
	return "up_to_date"
}
