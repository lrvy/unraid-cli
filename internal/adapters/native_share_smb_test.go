package adapters

import (
	"context"
	"slices"
	"testing"
)

func TestShareSMBEffectiveConfig(t *testing.T) {
	n := NativeShares{}
	text := ""
	n.tool = func(_ context.Context, path string, args ...string) (string, error) {
		if path != shareTestparm || !slices.Equal(args, []string{"-s"}) {
			t.Fatal("unexpected Samba probe")
		}
		return text, nil
	}
	for _, tc := range []struct {
		title, export, security, settings string
		want                              bool
	}{
		{"private visible defaults", "e", "private", "[global]\n[Media]\npath = /mnt/user/Media", true},
		{"disabled absent", "-", "private", "[global]\n[Sibling]\npath = /mnt/user/Sibling", true},
		{"disabled still served", "-", "private", "[global]\n[media]\npath = /mnt/user/Media", false},
		{"disabled unreadable config", "-", "private", "", false},
		{"wrong directory", "e", "private", "[global]\n[Media]\npath = /mnt/user/Sibling", false},
		{"private inherited guest", "e", "private", "[global]\nguest ok = Yes\n[Media]\npath = /mnt/user/Media", false},
		{"hidden public writable", "eh", "public", "[global]\n[Media]\npath = /mnt/user/Media\nguest ok = Yes\nread only = No\nbrowseable = No", true},
		{"public not writable", "e", "public", "[global]\n[Media]\npath = /mnt/user/Media\nguest ok = Yes", false},
		{"secure guest read only", "e", "secure", "[global]\n[Media]\npath = /mnt/user/Media\nguest ok = Yes", true},
	} {
		t.Run(tc.title, func(t *testing.T) {
			text = tc.settings
			if got := n.checkSMBExport(t.Context(), "Media", map[string]string{"export": tc.export, "security": tc.security}); got != tc.want {
				t.Fatalf("readback = %v", got)
			}
		})
	}
}
