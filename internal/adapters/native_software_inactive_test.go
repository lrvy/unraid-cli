package adapters

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lrvy/unraid-cli/internal/disk"
)

func TestNativeInactivePlugin(t *testing.T) {
	n := softwareFixture(t)
	const id = "retired"
	const action = "software.plugin.inactive.delete"
	const data = "incomplete manifest from an unsuccessful installation"
	const name = id + ".plg"
	approved := n.path("/approved/" + name)
	osFixtureWrite(t, approved, data)
	var err error
	n.Approved, err = ApprovePlugins([]string{approved})
	if err != nil {
		t.Fatal(err)
	}
	archive := n.path(installed + "-error/" + name)
	stale := n.path(installed + "-stale/" + name)
	sibling := n.path(installed + "-error/other.plg")
	for _, path := range []string{archive, stale, sibling} {
		osFixtureWrite(t, path, data)
	}
	osFixtureWrite(t, n.path(installed+"-error/unRAIDServer.plg"), data)
	if err = os.Symlink(approved, n.path(installed+"-error/linked.plg")); err != nil {
		t.Fatal(err)
	}
	digest := disk.Hash([]byte(data))
	ctx := WithGrant(t.Context(), action, []string{"plugin:" + id})
	list, err := n.InactivePlugins(t.Context(), "", "error")
	if err != nil || len(list.Items) != 2 || list.Items[0].ID != "other" || list.Items[1] != (InactivePlugin{id, "error", digest}) {
		t.Fatal(list, err)
	}
	calls := 0
	n.Tool = func(_ context.Context, path string, argv ...string) (string, error) {
		calls++
		if path != pluginArchiveRemover || len(argv) != 1 || filepath.Dir(argv[0]) != filepath.Dir(archive) || argv[0] == archive {
			t.Fatal(path, argv)
		}
		b, err := os.ReadFile(argv[0])
		if err != nil || string(b) != data {
			t.Fatal(err)
		}
		switch calls {
		case 1:
			return "", nil // manager acknowledges but retains the file
		case 2:
			osFixtureWrite(t, archive, "newer archive")
		}
		return "", os.Remove(argv[0])
	}
	if _, err = n.DeleteInactive(t.Context(), id, "error", digest); err == nil || calls != 0 {
		t.Fatal("missing grant")
	}
	for _, p := range []string{n.path(installed + "/" + name), n.path(registered + "/" + name), n.path("/usr/local/emhttp/plugins/" + id)} {
		osFixtureWrite(t, p, data)
		if _, err = n.DeleteInactive(ctx, id, "error", digest); !errors.Is(err, ErrNotApplied) || calls != 0 {
			t.Fatal("active plugin accepted")
		}
		if err = os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = n.DeleteInactive(ctx, id, "error", strings.Repeat("b", 64)); !errors.Is(err, ErrNotApplied) || calls != 0 {
		t.Fatal("stale digest accepted")
	}
	if _, err = n.DeleteInactive(ctx, id, "../plugins", digest); !errors.Is(err, ErrNotApplied) || calls != 0 {
		t.Fatal("wrong archive directory accepted")
	}
	if _, err = n.DeleteInactive(ctx, id, "error", digest); err == nil || calls != 1 {
		t.Fatal("missing deletion treated as success")
	}
	if b, e := os.ReadFile(archive); e != nil || string(b) != data {
		t.Fatal("archive was not restored", e)
	}
	if _, err = n.DeleteInactive(ctx, id, "error", digest); err == nil || calls != 2 {
		t.Fatal("replacement treated as absent")
	}
	if b, e := os.ReadFile(archive); e != nil || string(b) != "newer archive" {
		t.Fatal("concurrent replacement was removed", e)
	}
	osFixtureWrite(t, archive, data)
	if ref, err := n.DeleteInactive(ctx, id, "error", digest); err != nil || ref.Ref != "removed:error:"+id+":"+digest || calls != 3 {
		t.Fatal(ref, err)
	}
	if _, e := os.Lstat(archive); !errors.Is(e, os.ErrNotExist) {
		t.Fatal("archive still present")
	}
	for _, path := range []string{stale, sibling, approved} {
		if b, e := os.ReadFile(path); e != nil || string(b) != data {
			t.Fatal("other file changed", e)
		}
	}
}
