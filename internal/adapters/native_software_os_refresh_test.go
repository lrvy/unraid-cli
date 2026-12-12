package adapters

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestNativeOSRefreshPublishesCheckedReport(t *testing.T) {
	for _, failed := range []bool{false, true} {
		n := osGUIReportFixture(t, "7.4.1")
		check := n.Tool
		cache := n.path(guiReleaseCache)
		previous := osGUIReport("7.4.0", "stable", true, true)
		writeOSGUIReport(t, n, previous)
		if err := os.Chmod(cache, 0640); err != nil {
			t.Fatal(err)
		}
		ignored := filepath.Join(filepath.Dir(cache), "ignored.json")
		osFixtureWrite(t, ignored, `{"updateOsIgnoredReleases":["7.9.0"]}`)
		calls := 0
		n.Tool = func(ctx context.Context, cmd string, args ...string) (string, error) {
			if cmd != "/usr/bin/unshare" {
				return check(ctx, cmd, args...)
			}
			calls++
			if len(args) != 10 || !slices.Equal(args[:9], []string{"--mount", "--propagation", "private", "--", "/bin/sh", "-c", osRefreshRun, "unraid-os-refresh", osRefreshPHP}) ||
				filepath.Base(args[9]) != "result.json" || filepath.Dir(filepath.Dir(args[9])) != n.path("/tmp") || args[9] == cache {
				t.Fatal("unexpected native command or staging destination")
			}
			data := `{"params":{"branch":"stable","current_version":"7.4.1"},"version":"7.4.1","isNewer":false,"isEligible":true}`
			if failed {
				data = `{"params":{"branch":"stable","current_version":"7.4.1"},"error":"Release check failed"}`
			}
			return "", os.WriteFile(args[9], []byte(data), 0600)
		}
		gen, err := n.OSRefreshVersion(t.Context())
		if err != nil || gen == "" {
			t.Fatal(err)
		}
		if _, err := n.RefreshOS(t.Context(), gen); err == nil || calls != 0 {
			t.Fatal("refresh without host authorization")
		}
		ctx := WithGrant(t.Context(), osRefreshAction, []string{"host"})
		if _, err := n.RefreshOS(ctx, gen+"stale"); !errors.Is(err, ErrNotApplied) || calls != 0 {
			t.Fatal("refresh used stale plan")
		}
		ref, err := n.RefreshOS(ctx, gen)
		wantRef, wantStatus := "os-release:7.4.1:7.4.1", "up_to_date"
		if failed {
			wantRef, wantStatus = "os-release:7.4.1:failed", "failed"
		}
		if errors.Is(err, ErrOSRefreshFailed) != failed || !failed && err != nil || ref.Ref != wantRef || calls != 1 {
			t.Fatal("wrong refresh outcome", err)
		}
		if ref.Values["report_status"] != wantStatus || ref.Values["report_branch"] != "stable" {
			t.Fatal("receipt missing projected native status")
		}
		checkOSGUIReport(t, n, wantStatus)
		info, err := os.Stat(cache)
		if err != nil || info.Mode().Perm() != 0640 {
			t.Fatal("GUI cache permissions changed", err)
		}
		if data, err := os.ReadFile(ignored); err != nil || string(data) != `{"updateOsIgnoredReleases":["7.9.0"]}` {
			t.Fatal("changed independent ignored releases", err)
		}
		after, err := n.OSRefreshVersion(ctx)
		if err != nil || after == gen {
			t.Fatal("refresh left prior plan usable")
		}
	}
}

func TestNativeOSRefreshDoesNotReuseStaleSuccess(t *testing.T) {
	for _, tc := range []string{"no-output", "identity-mismatch", "concurrent-check", "directory-link", "hardlink-target"} {
		t.Run(tc, func(t *testing.T) {
			n := osGUIReportFixture(t, "7.4.1")
			check := n.Tool
			writeOSGUIReport(t, n, osGUIReport("7.4.1", "stable", false, true))
			path := n.path(guiReleaseCache)
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			switch tc {
			case "directory-link":
				dir := filepath.Dir(path)
				if err := os.Rename(dir, dir+"-other"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(dir+"-other", dir); err != nil {
					t.Fatal(err)
				}
			case "hardlink-target":
				if err := os.Link(path, path+"-other"); err != nil {
					t.Fatal(err)
				}
			}
			unsafe := tc == "directory-link" || tc == "hardlink-target"
			calls := 0
			n.Tool = func(ctx context.Context, cmd string, args ...string) (string, error) {
				if cmd != "/usr/bin/unshare" {
					return check(ctx, cmd, args...)
				}
				calls++
				if tc == "no-output" {
					return "", nil
				}
				candidate := args[len(args)-1]
				data := `{"version":"7.4.1","isNewer":false,"isEligible":true,"params":{"branch":"next","current_version":"7.4.1"}}`
				if tc == "concurrent-check" {
					data = string(before)
					before = []byte(`{"error":"other-check","params":{"branch":"stable","current_version":"7.4.1"}}`)
					if err := os.WriteFile(path, before, 0644); err != nil {
						t.Fatal(err)
					}
				}
				return "", os.WriteFile(candidate, []byte(data), 0600)
			}
			ctx := WithGrant(t.Context(), osRefreshAction, []string{"host"})
			gen, err := n.OSRefreshVersion(ctx)
			if (err != nil) != unsafe {
				t.Fatal("unexpected preflight eligibility", err)
			}
			if _, err := n.RefreshOS(ctx, gen); !errors.Is(err, ErrNotApplied) || (calls != 0) == unsafe {
				t.Fatal("unexpected command or final state", err)
			}
			got, err := os.ReadFile(path)
			if err != nil || string(got) != string(before) {
				t.Fatal("refresh clobbered previous or concurrently changed report", err)
			}
		})
	}
}
