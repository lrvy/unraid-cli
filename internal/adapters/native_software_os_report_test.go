package adapters

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const testGUIReportPath = "/tmp/unraidcheck/result.json"
const testGUIReleasePlugin = "/usr/local/emhttp/plugins/unRAIDServer/unRAIDServer.plg"
const testGUIPrivate = "private-report-test-sentinel"

func osGUIReportFixture(t *testing.T, installed string) NativeSoftware {
	t.Helper()
	n := osFixture(t)
	osFixtureWrite(t, n.path("/etc/unraid-version"), "version="+installed+"\n")
	osFixtureRelease(t, n, "/boot", installed)
	osFixtureWrite(t, n.path("/var/local/emhttp/var.ini"), "version="+installed+"\nmdState=STOPPED\nfsState=Stopped\n")
	osFixtureWrite(t, n.path(testGUIReleasePlugin), fmt.Sprintf(`<!DOCTYPE PLUGIN [
<!ENTITY name "unRAIDServer">
<!ENTITY version "%s">
<!ENTITY category "stable">
]>
<PLUGIN name="&name;" version="&version;" category="&category;"/>`, installed))
	if err := os.Remove(n.path(osCache)); err != nil {
		t.Fatal(err)
	}
	n.Tool = func(_ context.Context, command string, args ...string) (string, error) {
		if command == osManager && len(args) == 2 && args[1] == n.path(osCache) {
			switch args[0] {
			case "name":
				return "unRAIDServer", nil
			case "version":
				return "7.4.10", nil
			}
		}
		if command == osPHP && len(args) == 5 && slices.Equal(args[:3], []string{"-r", osCompare, "--"}) {
			// Fixed release order of the fixture's versions, including the patch level.
			versions := []string{"7.4.0", "7.4.1", "7.4.1.1", "7.4.10"}
			left, right := slices.Index(versions, args[3]), slices.Index(versions, args[4])
			if left >= 0 && right >= 0 {
				switch {
				case left < right:
					return "-1", nil
				case left > right:
					return "1", nil
				default:
					return "0", nil
				}
			}
		}
		t.Fatal("unexpected native operation during read-only OS update check", command)
		return "", nil
	}
	return n
}

// Match the WebGUI result.json envelope. The two stable publisher responses
// to 7.4.0 and 7.4.1 both selected 7.4.1, with different isNewer values.
func osGUIReport(current, branch string, newer, eligible bool) map[string]any {
	return map[string]any{
		"name": "Unraid 7.4.1", "version": "7.4.1", "isNewer": newer, "isEligible": eligible,
		"sha256":    "3372cf69676d28c31e9e92e2d6f9ebfe51b8fdabfe23d965a059a090a516c3b7",
		"params":    map[string]any{"current_version": current, "branch": branch, "update_exp": testGUIPrivate},
		"changelog": "https://example.invalid/" + testGUIPrivate, "changelogPretty": "<p>" + testGUIPrivate + "</p>",
		"GUID": testGUIPrivate, "license": testGUIPrivate,
	}
}

func writeOSGUIReport(t *testing.T, n NativeSoftware, report map[string]any) {
	t.Helper()
	b, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	osFixtureWrite(t, n.path(testGUIReportPath), string(b))
}

func checkOSGUIReport(t *testing.T, n NativeSoftware, wantStatus string) map[string]string {
	t.Helper()
	result, err := n.OSUpdate(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if result.Values["report_status"] != wantStatus {
		t.Fatalf("report status %q, want %q", result.Values["report_status"], wantStatus)
	}
	for k, v := range result.Values {
		if strings.Contains(v, testGUIPrivate) || slices.Contains([]string{"params", "update_exp", "license", "GUID", "changelog", "changelogPretty", "error"}, k) {
			t.Fatal("private release report data returned", k)
		}
	}
	if wantStatus != "up_to_date" && wantStatus != "update_available" {
		for _, key := range []string{"report_available", "report_eligible", "report_version"} {
			if _, present := result.Values[key]; present {
				t.Errorf("unverified release field %q returned", key)
			}
		}
	}
	return result.Values
}

func TestNativeOSGUIReportAndStagingCandidate(t *testing.T) {
	for _, tc := range []struct {
		installed string
		newer     bool
		eligible  bool
		status    string
	}{
		{"7.4.0", true, true, "update_available"},
		{"7.4.0", true, false, "update_available"},
		{"7.4.1", false, true, "up_to_date"},
	} {
		t.Run(fmt.Sprintf("%s-eligible-%t", tc.installed, tc.eligible), func(t *testing.T) {
			n := osGUIReportFixture(t, tc.installed)
			if got := checkOSGUIReport(t, n, "not_checked"); got["installed"] != tc.installed || got["status"] != "no cached update" {
				t.Fatal("missing report changed the local candidate result")
			}
			writeOSGUIReport(t, n, osGUIReport(tc.installed, "stable", tc.newer, tc.eligible))
			got := checkOSGUIReport(t, n, tc.status)
			if got["report_current_version"] != tc.installed || got["report_branch"] != "stable" || got["report_version"] != "7.4.1" ||
				got["report_available"] != fmt.Sprint(tc.newer) || got["report_eligible"] != fmt.Sprint(tc.eligible) {
				t.Fatal("incomplete publisher report projection")
			}
			_, selectable := got["report_sha256"]
			if selectable != (tc.newer && tc.eligible) || selectable && got["report_sha256"] != "3372cf69676d28c31e9e92e2d6f9ebfe51b8fdabfe23d965a059a090a516c3b7" {
				t.Fatal("unexpected release selection digest")
			}
			if _, ok := got["cached_version"]; ok || got["status"] != "no cached update" {
				t.Fatal("publisher response was treated as a locally staged candidate")
			}
			if _, err := n.OSVersion(t.Context(), osApplyAction); err == nil {
				t.Fatal("publisher response allowed OS staging preflight without a candidate")
			}
		})
	}
	// A candidate can exist even when the publisher says the installed OS is current.
	n := osGUIReportFixture(t, "7.4.1")
	osFixtureWrite(t, n.path(osCache), `<PLUGIN name="unRAIDServer" version="7.4.10"/>`)
	writeOSGUIReport(t, n, osGUIReport("7.4.1", "stable", false, true))
	got := checkOSGUIReport(t, n, "up_to_date")
	if got["cached_version"] != "7.4.10" || got["status"] != "update available" {
		t.Fatal("GUI report hid the independent staging candidate")
	}
	generation, err := n.OSVersion(t.Context(), osApplyAction)
	if err != nil || generation == "" {
		t.Fatal("missing authorized staging candidate", err)
	}
	writeOSGUIReport(t, n, osGUIReport("7.4.0", "stable", true, false))
	checkOSGUIReport(t, n, "stale")
	again, err := n.OSVersion(t.Context(), osApplyAction)
	if err != nil || again != generation {
		t.Fatal("GUI report changed staging preflight")
	}
}

func TestNativeOSGUIReportIdentityAndFailure(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status string
		edit   func(map[string]any)
	}{
		{"failure", "failed", func(r map[string]any) {
			clear(r)
			r["params"] = map[string]string{"branch": "stable", "current_version": "7.4.1", "update_exp": testGUIPrivate}
			r["error"] = "Invalid response from https://example.invalid/" + testGUIPrivate
		}},
		{"different-release", "stale", func(r map[string]any) { r["params"].(map[string]any)["current_version"] = "7.4.0" }},
		{"different-origin", "stale", func(r map[string]any) {
			r["params"].(map[string]any)["altUrl"] = "https://example.invalid/" + testGUIPrivate
		}},
		{"different-branch", "stale", func(r map[string]any) { r["params"].(map[string]any)["branch"] = "next" }},
		{"same-release-claimed-newer", "invalid", func(r map[string]any) { r["isNewer"] = true }},
		{"wrong-publisher-name", "invalid", func(r map[string]any) { r["name"] = "Unraid 7.4.0" }},
		{"wrong-publisher-digest", "invalid", func(r map[string]any) { r["sha256"] = testGUIPrivate }},
		{"missing-eligibility", "invalid", func(r map[string]any) { delete(r, "isEligible") }},
		{"malformed-flag", "invalid", func(r map[string]any) { r["isNewer"] = "false" }},
		{"malformed-release", "invalid", func(r map[string]any) { r["version"] = testGUIPrivate + "/7.4.1" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := osGUIReportFixture(t, "7.4.1")
			r := osGUIReport("7.4.1", "stable", false, true)
			tc.edit(r)
			writeOSGUIReport(t, n, r)
			checkOSGUIReport(t, n, tc.status)
		})
	}
}

func TestNativeOSGUIReportPatcherBinding(t *testing.T) {
	n := osGUIReportFixture(t, "7.4.1")
	patches := n.path("/tmp/Patcher/patches.json")
	osFixtureWrite(t, patches, `{"unraidVersion":"7.4.1","combinedVersion":"7.4.1.1"}`)
	writeOSGUIReport(t, n, osGUIReport("7.4.1.1", "stable", false, true))
	got := checkOSGUIReport(t, n, "up_to_date")
	if got["installed"] != "7.4.1" || got["report_current_version"] != "7.4.1.1" {
		t.Fatal("running base release or matching patch level lost")
	}
	writeOSGUIReport(t, n, osGUIReport("7.4.1", "stable", false, true))
	checkOSGUIReport(t, n, "stale")
	osFixtureWrite(t, patches, `{"unraidVersion":"7.4.0","combinedVersion":"7.4.1.1"}`)
	checkOSGUIReport(t, n, "up_to_date")
}

func TestNativeOSGUIReportInstalledPluginIdentity(t *testing.T) {
	n := osGUIReportFixture(t, "7.4.1")
	writeOSGUIReport(t, n, osGUIReport("7.4.1", "stable", false, true))
	for _, tc := range []struct{ name, version string }{{"other", "7.4.1"}, {"unRAIDServer", "7.4.0"}} {
		osFixtureWrite(t, n.path(testGUIReleasePlugin), fmt.Sprintf(`<PLUGIN name="%s" version="%s" category="stable"/>`, tc.name, tc.version))
		checkOSGUIReport(t, n, "stale")
	}
}

func TestNativeOSGUIReportProtectedCache(t *testing.T) {
	for _, tc := range []string{"symlink-file", "symlink-directory", "writable-file", "writable-directory", "hardlink", "truncated-json"} {
		t.Run(tc, func(t *testing.T) {
			n := osGUIReportFixture(t, "7.4.1")
			writeOSGUIReport(t, n, osGUIReport("7.4.1", "stable", false, true))
			path := n.path(testGUIReportPath)
			var err error
			switch tc {
			case "symlink-file", "symlink-directory":
				if tc == "symlink-directory" {
					path = filepath.Dir(path)
				}
				moved := path + ".other"
				if err = os.Rename(path, moved); err == nil {
					err = os.Symlink(moved, path)
				}
			case "writable-file":
				err = os.Chmod(path, 0666)
			case "writable-directory":
				err = os.Chmod(filepath.Dir(path), 0777)
			case "hardlink":
				err = os.Link(path, path+".alias")
			case "truncated-json":
				err = os.WriteFile(path, []byte(`{"version":`), 0644)
			}
			if err != nil {
				t.Fatal(err)
			}
			checkOSGUIReport(t, n, "invalid")
		})
	}
}
