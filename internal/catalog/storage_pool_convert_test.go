package catalog

import (
	"strings"
	"testing"
)

// TestPoolConvertRequiresConfirm pins P1#12: a Btrfs profile conversion rewrites
// every block group and cannot be cancelled, so the action must reject a plan
// that did not pass confirm: true.
func TestPoolConvertRequiresConfirm(t *testing.T) {
	var convert Action
	for _, a := range Actions {
		if a.ID == PoolConvert {
			convert = a
		}
	}
	if convert.ID != PoolConvert {
		t.Fatal("conversion action missing")
	}
	base := M{"pool": "cache", "profile": "raid1"}
	if _, err := convert.Targets(M{"pool": "cache", "profile": "raid1", "confirm": false}); err == nil {
		t.Fatal("unconfirmed conversion accepted")
	}
	if _, err := convert.Targets(base); err == nil {
		t.Fatal("missing confirm accepted")
	}
	targets, err := convert.Targets(M{"pool": "cache", "profile": "raid1", "confirm": true})
	if err != nil || len(targets) != 1 || targets[0] != "pool:cache" {
		t.Fatal(targets, err)
	}
	// The rejection must name the confirmation so an operator can fix the call.
	if _, err := convert.Targets(M{"pool": "cache", "profile": "raid1", "confirm": false}); err == nil || !strings.Contains(err.Error(), "confirm") {
		t.Fatal("unconfirmed rejection is not explainable", err)
	}
}
