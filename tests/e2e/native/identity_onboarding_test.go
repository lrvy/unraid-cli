//go:build linux && amd64 && integration

package native_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/lrvy/unraid-cli/internal/disk"
)

func TestNativeIsolatedOnboarding(t *testing.T) {
	if os.Getenv("UNRAID_NATIVE_ONBOARDING_E2E") != "1" {
		t.Skip("requires an isolated official API with a fresh onboarding tracker")
	}
	ctx, stop := context.WithTimeout(t.Context(), 60*time.Second)
	defer stop()
	cli := guestWorkflowCLI(t, ctx)
	const tracker = "/boot/config/plugins/dynamix.my.servers/configs/onboarding-tracker.json"
	const action = "identity.onboarding.complete"
	if _, err := os.Lstat("/fixture/isolated-identity-root"); err != nil {
		t.Fatal("private guest namespace marker missing")
	}
	if _, err := os.Lstat(tracker); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a fresh isolated tracker is required")
	}
	key, err := identityReportFile(os.Getenv("UNRAID_NATIVE_GRAPHQL_KEY_FILE"), 4096, true)
	defer clear(key)
	if err != nil {
		t.Fatal("private bridge key required")
	}
	type state struct {
		Completed          *bool
		CompletedAtVersion string
		Status             string
	}
	read := func() state {
		var result struct{ Customization struct{ Onboarding state } }
		if officialTestAPI(ctx, key, "query FixtureOnboarding { customization { onboarding { completed completedAtVersion status } } }", nil, &result) != nil {
			t.Fatal("official tracker read unavailable")
		}
		return result.Customization.Onboarding
	}
	initial := read()
	if initial.Completed == nil || *initial.Completed || initial.Status != "INCOMPLETE" {
		t.Fatal("official tracker was not initially incomplete")
	}
	req := disk.ID()
	body, err := cli("call", action, "--input", "{}", "--apply", "--request-id", req)
	if err != nil {
		t.Fatalf("onboarding call returned HTTP %d", keyCLIHTTPStatus(err))
	}
	var receipt keyRunReceipt
	if json.Unmarshal(body, &receipt) != nil {
		t.Fatal("unexpected onboarding receipt")
	}
	e, ok := receipt.verifiedKeyResult(action, []string{"host"})
	if !ok || e.Ref != "onboarding:completed:7.4.1" {
		t.Fatal("onboarding receipt was not confirmed")
	}
	b, err := identityReportFile(tracker, 64<<10, false)
	var local struct {
		Completed, ForceOpen bool
		CompletedAtVersion   string
	}
	if err != nil || json.Unmarshal(b, &local) != nil || !local.Completed || local.ForceOpen || local.CompletedAtVersion != "7.4.1" {
		t.Fatal("persisted private tracker did not match the installed release")
	}
	after := read()
	if after.Completed == nil || !*after.Completed || after.Status != "COMPLETED" || after.CompletedAtVersion != "7.4.1" {
		t.Fatal("official onboarding readback did not match the installed release")
	}
	raw, err := cli("run", "lookup", req)
	var saved keyRunReceipt
	if err != nil || json.Unmarshal(raw, &saved) != nil || saved.Action != action || saved.Status != "succeeded" {
		t.Fatal("durable onboarding receipt unavailable")
	}
}
