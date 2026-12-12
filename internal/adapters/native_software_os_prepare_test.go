package adapters

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOSPrepareSelectedPublisherRelease(t *testing.T) {
	for _, tc := range []string{"empty", "replace", "stale-cache", "changed-report", "changed-subject", "digest-mismatch", "wrong-release-digest", "wrong-release-version", "empty-manifest", "denied", "ineligible", "same-version", "changed-sha", "no-license"} {
		t.Run(tc, func(t *testing.T) {
			n := osGUIReportFixture(t, "7.4.1")
			if tc != "no-license" {
				osPublisherTestIdentity(t, n)
			}
			report := osGUIReport("7.4.1", "stable", true, tc != "ineligible")
			report["version"], report["name"] = "7.4.10", "Unraid 7.4.10"
			if tc == "same-version" {
				report["version"], report["name"], report["isNewer"] = "7.4.1", "Unraid 7.4.1", false
			}
			writeOSGUIReport(t, n, report)
			releaseSHA := report["sha256"].(string)
			if tc == "changed-sha" {
				releaseSHA = strings.Repeat("f", 64)
			}
			path := n.path(osCache)
			sibling := filepath.Join(filepath.Dir(path), "sibling.plg")
			osFixtureWrite(t, sibling, "unchanged")
			before := ""
			if tc == "replace" {
				before = "previous cached release"
				osFixtureWrite(t, path, before)
				if err := os.Chmod(path, 0640); err != nil {
					t.Fatal(err)
				}
			}
			ctx := WithGrant(t.Context(), osPrepareAction, []string{"host"})
			if tc == "denied" {
				ctx = WithGrant(t.Context(), osPrepareAction, []string{"plugin:sibling"})
			}
			gen, err := n.OSPrepareVersion(ctx, OSReleaseSelection{SHA256: releaseSHA})
			if tc == "denied" || tc == "ineligible" || tc == "same-version" || tc == "changed-sha" || tc == "no-license" {
				if err == nil || gen != "" {
					t.Fatal("unauthorized or ineligible selection was accepted")
				}
				return
			}
			if err != nil || gen == "" {
				t.Fatal("prepare preflight", err)
			}
			manifest := []byte(`<PLUGIN name="unRAIDServer" version="7.4.10" category="stable"/>`)
			plgSHA := hash(string(manifest))
			calls := 0
			resolve := func(_ context.Context, identity, version, digest string) (OSPublisherRelease, error) {
				calls++
				if identity == "" || version != "7.4.10" || digest != releaseSHA {
					t.Fatal("resolver received wrong selection")
				}
				result := OSPublisherRelease{Version: version, ZipSHA256: digest, ManifestSHA256: plgSHA, Manifest: manifest}
				switch tc {
				case "stale-cache":
					before = "stock writer's new release"
					osFixtureWrite(t, path, before)
				case "changed-report":
					report["isEligible"] = false
					writeOSGUIReport(t, n, report)
				case "changed-subject":
					osFixtureWrite(t, n.path("/proc/sys/kernel/random/boot_id"), "3b893ae5-0f0e-4593-9a2f-f3a186d902ef")
				case "digest-mismatch":
					result.ManifestSHA256 = strings.Repeat("0", 64)
				case "wrong-release-digest":
					result.ZipSHA256 = strings.Repeat("0", 64)
				case "wrong-release-version":
					result.Version = "7.4.9"
				case "empty-manifest":
					result.Manifest = nil
					result.ManifestSHA256 = hash("")
				}
				return result, nil
			}
			if _, err := n.prepareOS(ctx, OSReleaseSelection{SHA256: releaseSHA}, gen+"stale", resolve); !errors.Is(err, ErrNotApplied) || calls != 0 {
				t.Fatal("stale plan contacted publisher")
			}
			ref, err := n.prepareOS(ctx, OSReleaseSelection{SHA256: releaseSHA}, gen, resolve)
			if calls != 1 {
				t.Fatal("resolver count", calls)
			}
			if tc == "empty" || tc == "replace" {
				if err != nil || ref.Ref != "os-release-plg:7.4.10:"+plgSHA || ref.Values["release_sha256"] != releaseSHA || ref.Values["plugin_sha256"] != plgSHA {
					t.Fatal("unverified prepare result", err)
				}
				before = string(manifest)
				if tc == "replace" {
					st, e := os.Stat(path)
					if e != nil || st.Mode().Perm() != 0640 {
						t.Fatal("cached manifest mode changed")
					}
				}
			} else if !errors.Is(err, ErrNotApplied) || ref.Ref != "" {
				t.Fatal("changed confirmation accepted", err)
			}
			got, e := os.ReadFile(path)
			if before == "" && !os.IsNotExist(e) || before != "" && (e != nil || string(got) != before) {
				t.Fatal("unexpected resulting OS PLG")
			}
			if b, e := os.ReadFile(sibling); e != nil || string(b) != "unchanged" {
				t.Fatal("changed unrelated plugin")
			}
		})
	}
}

func TestOSPrepareExplicitAccountSelection(t *testing.T) {
	for _, tc := range []struct {
		name, installed, version string
		denied                   bool
	}{
		{"other supported update without a GUI report", "7.4.1", "7.4.9", false},
		{"specific supported downgrade without a GUI report", "7.4.10", "7.4.1", false},
		{"unsupported historical release", "7.4.10", "7.4.0", true},
		{"prerelease older than minimum", "7.4.10", "7.4.1-rc.1", true},
		{"selected running version", "7.4.1", "7.4.1", true},
		{"current native report rejects selection", "7.4.1", "7.4.10", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := osGUIReportFixture(t, tc.installed)
			osPublisherTestIdentity(t, n)
			selectSHA := strings.Repeat("a", 64)
			selection := OSReleaseSelection{SHA256: selectSHA, Version: tc.version}
			if tc.name == "current native report rejects selection" {
				report := osGUIReport(tc.installed, "stable", true, false)
				report["version"], report["name"] = tc.version, "Unraid "+tc.version
				writeOSGUIReport(t, n, report)
			}
			currentTool := n.Tool
			n.Tool = func(ctx context.Context, cmd string, args ...string) (string, error) {
				if cmd == osManager && len(args) == 2 && args[0] == "version" && args[1] == n.path(osCache) {
					return tc.version, nil
				}
				return currentTool(ctx, cmd, args...)
			}
			ctx := WithGrant(t.Context(), osPrepareAction, []string{"host"})
			gen, err := n.OSPrepareVersion(ctx, selection)
			if tc.denied {
				if err == nil || gen != "" {
					t.Fatal("disallowed explicit selection accepted")
				}
				return
			}
			if err != nil || gen == "" {
				t.Fatal("explicit account preflight", err)
			}
			if _, err := n.OSPrepareVersion(ctx, OSReleaseSelection{SHA256: selectSHA}); err == nil {
				t.Fatal("implicit release chosen without a current GUI report")
			}
			manifest := []byte(`<PLUGIN name="unRAIDServer" version="` + tc.version + `"/>`)
			plgSHA := hash(string(manifest))
			if _, err := n.preparedPublisherIdentity(tc.version, selectSHA, plgSHA); err == nil {
				t.Fatal("unverified selection had proof")
			}
			prepared, err := n.prepareOS(ctx, selection, gen, func(_ context.Context, identity, v, sha string) (OSPublisherRelease, error) {
				if identity == "" || v != tc.version || sha != selectSHA {
					t.Fatal("wrong explicit release request")
				}
				return OSPublisherRelease{v, sha, plgSHA, manifest}, nil
			})
			if err != nil || prepared.Values["version"] != tc.version || prepared.Values["plugin_sha256"] != plgSHA {
				t.Fatal("prepare result mismatch", err)
			}
			if _, err = n.preparedPublisherIdentity(tc.version, selectSHA, plgSHA); err != nil {
				t.Fatal("confirmed release lost subject proof", err)
			}
			if _, err = n.preparedPublisherIdentity(tc.version, selectSHA, strings.Repeat("f", 64)); err == nil {
				t.Fatal("proof accepted a different manifest")
			}
			osFixtureWrite(t, n.path("/boot/config/Pro.key"), "changed synthetic fixture")
			if _, err = n.preparedPublisherIdentity(tc.version, selectSHA, plgSHA); err == nil {
				t.Fatal("proof survived a changed registration")
			}
		})
	}
}
