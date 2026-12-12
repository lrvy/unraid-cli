package adapters

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/lrvy/unraid-cli/internal/catalog"
)

func TestIgnoredNativeStagesApprovedStockAction(t *testing.T) {
	n := softwareFixture(t)
	original := `{"keep": {"opaque":3.000}, "updateOsIgnoredReleases":["7.4.0","7.4.1"]}`
	file := n.path("/tmp/unraidcheck/ignored.json")
	osFixtureWrite(t, file, original)
	var noEffect, concurrent bool
	var calls int
	n.Tool = func(_ context.Context, cmd string, args ...string) (string, error) {
		calls++
		if cmd != "/usr/bin/unshare" || len(args) != 12 || !slices.Equal(args[:8], []string{"--mount", "--propagation", "private", "--", "/bin/sh", "-c", ignoredStageShell, "unraid-ignored"}) || args[9] != ignoredStagePHP || args[10] != "removeAllIgnored" || args[11] != "" {
			t.Fatalf("incorrect stock dispatch %s %v", cmd, args)
		}
		staged := filepath.Join(args[8], "unraidcheck", "ignored.json")
		b, err := os.ReadFile(staged)
		if err != nil || string(b) != original {
			t.Fatalf("unexpected staged manifest %v", err)
		}
		if noEffect {
			return "", nil
		}
		if concurrent {
			osFixtureWrite(t, file, original+" ")
		}
		return "", os.Remove(staged)
	}
	const action = catalog.IgnoredReleaseClear
	selected := []string{"7.4.0", "7.4.1"}
	ctx := WithGrant(t.Context(), action, []string{"release:7.4.0", "release:7.4.1"})
	bound, err := n.IgnoredVersion(ctx, action, selected)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", bound + "changed"} {
		if _, err = n.ChangeIgnored(ctx, action, selected, bad); !errors.Is(err, ErrNotApplied) {
			t.Fatal("accepted wrong generation", err)
		}
	}
	partial := WithGrant(t.Context(), action, []string{"release:7.4.0"})
	if _, err = n.ChangeIgnored(partial, action, selected, bound); err == nil || calls != 0 {
		t.Fatal("incomplete scope invoked stock")
	}
	noEffect = true
	if _, err = n.ChangeIgnored(ctx, action, selected, bound); !errors.Is(err, ErrNotApplied) {
		t.Fatal("success without stock change", err)
	}
	noEffect = false
	concurrent = true
	if _, err = n.ChangeIgnored(ctx, action, selected, bound); !errors.Is(err, ErrNotApplied) {
		t.Fatal("overwrote concurrent changes", err)
	}
	b, _ := os.ReadFile(file)
	if string(b) != original+" " {
		t.Fatal("concurrent writer lost")
	}
	concurrent = false
	osFixtureWrite(t, file, original)
	bound, err = n.IgnoredVersion(ctx, action, selected)
	if err != nil {
		t.Fatal(err)
	}
	ref, err := n.ChangeIgnored(ctx, action, selected, bound)
	b, _ = os.ReadFile(file)
	if err != nil || ref.Ref == "" || string(b) != `{"keep": {"opaque":3.000}, "updateOsIgnoredReleases":[]}` {
		t.Fatal(ref, err, string(b))
	}
}
