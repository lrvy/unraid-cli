package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
)

func TestCommunityPluginRequiresBothNativeAcknowledgements(t *testing.T) {
	n := softwareFixture(t)
	seedRegistration(t, n, "community.applications.plg", testPLG("community.applications", "1", "https://example.org/community.applications.plg"))
	id := strings.Repeat("d", 64)
	source := "https://example.org/demo.plg"
	row := CommunityApp{ID: id, Name: "Demo", Kind: "plugin", Source: source}
	rows, err := json.Marshal([]CommunityApp{row})
	if err != nil {
		t.Fatal(err)
	}
	osFixtureWrite(t, n.path(caCache), "[]")
	approved := n.path("/approved/demo.plg")
	osFixtureWrite(t, approved, testPLG("demo", "1", source))
	n.Approved, err = ApprovePlugins([]string{approved})
	if err != nil {
		t.Fatal(err)
	}
	n.Tool = func(_ context.Context, path string, args ...string) (string, error) {
		if path != osPHP {
			t.Fatal("unexpected native dispatch", path)
		}
		return string(rows), nil
	}
	ctx := WithGrant(t.Context(), "software.community_apps.install", []string{"package:" + id})
	accepted := n.path(installed + "/community.applications/accepted")
	pluginsAccepted := n.path(installed + "/community.applications/plugins_accepted")
	denied := func() {
		t.Helper()
		if _, e := n.CommunityVersion(ctx, id); e == nil {
			t.Fatal("planned without both acknowledgements")
		}
		if _, e := n.CommunityInstall(ctx, id); !errors.Is(e, ErrNotApplied) {
			t.Fatal("dispatched without both acknowledgements", e)
		}
	}
	denied()
	osFixtureWrite(t, accepted, "warning dismissed")
	denied()
	if err = os.Symlink(accepted, pluginsAccepted); err != nil {
		t.Fatal(err)
	}
	denied()
	if err = os.Remove(pluginsAccepted); err != nil {
		t.Fatal(err)
	}
	osFixtureWrite(t, pluginsAccepted, "disclaimer ok")
	if v, err := n.CommunityVersion(ctx, id); err != nil || v == "" {
		t.Fatal("approved package preflight failed", err)
	}
}
