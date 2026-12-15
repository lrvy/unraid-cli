package adapters

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func softwareFixture(t *testing.T) NativeSoftware {
	t.Helper()
	root, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	n := NativeSoftware{Root: root}
	for _, d := range []string{registered, installed, installed + "/dynamix", "/tmp/plugins", "/approved", dockerTemplates} {
		if e = os.MkdirAll(n.path(d), 0700); e != nil {
			t.Fatal(e)
		}
	}
	return n
}
func testPLG(id, version, source string) string {
	return fmt.Sprintf(`<!DOCTYPE PLUGIN [<!ENTITY name "%s"><!ENTITY version "%s">]><PLUGIN name="&name;" version="&version;" pluginURL="%s"/>`, id, version, source)
}
func seedRegistration(t *testing.T, n NativeSoftware, name, text string) {
	t.Helper()
	path := n.path(installed + "/" + name)
	osFixtureWrite(t, path, text)
	link := n.path(registered + "/" + name)
	_ = os.Remove(link)
	if e := os.Symlink(path, link); e != nil {
		t.Fatal(e)
	}
}
func TestNativeSoftwarePLGLifecycle(t *testing.T) {
	n := softwareFixture(t)
	ctx := t.Context()
	var manifest, reply string
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/demo.plg" {
			t.Errorf("wrong download %s", r.URL.Path)
		}
		fmt.Fprint(w, reply)
	}))
	defer ts.Close()
	n.client = ts.Client()
	url := ts.URL + "/demo.plg"
	manifest = testPLG("demo", "2.1", url)
	reply = manifest
	p := n.path("/approved/demo.plg")
	osFixtureWrite(t, p, manifest)
	var e error
	n.Approved, e = ApprovePlugins([]string{p})
	if e != nil {
		t.Fatal(e)
	}
	calls := 0
	n.Tool = func(_ context.Context, tool string, args ...string) (string, error) {
		calls++
		if tool != pluginTool || len(args) != 2 {
			t.Fatal(tool, args)
		}
		switch args[0] {
		case "install":
			if args[1] == p || filepath.Base(args[1]) != "demo.plg" {
				t.Fatal("unstaged manifest", args)
			}
			b, e := os.ReadFile(args[1])
			if e != nil {
				t.Fatal(e)
			}
			seedRegistration(t, n, "demo.plg", string(b))
		case "remove":
			if args[1] != "demo.plg" {
				t.Fatal("remove needs basename", args)
			}
			for _, dir := range []string{installed, registered} {
				if e := os.Remove(n.path(dir + "/demo.plg")); e != nil {
					t.Fatal(e)
				}
			}
		case "check":
			if args[1] != "demo.plg" {
				t.Fatal(args)
			}
			osFixtureWrite(t, n.path("/tmp/plugins/demo.plg"), manifest)
		default:
			t.Fatal(args)
		}
		return "", nil
	}
	grant := func(action string) context.Context { return WithGrant(ctx, action, []string{"plugin:demo"}) }
	const installURL = "software.plugin.install_url"
	if _, e = n.ChangePlugin(ctx, installURL, "demo", url); e == nil || calls != 0 {
		t.Fatal("ungranted dispatch")
	}
	reply = "different approved version"
	if _, e = n.ChangePlugin(grant(installURL), installURL, "demo", url); !errors.Is(e, ErrNotApplied) || calls != 0 {
		t.Fatal(e, calls)
	}
	reply = manifest
	if ref, e := n.ChangePlugin(grant(installURL), installURL, "demo", url); e != nil || !strings.HasPrefix(ref.Ref, "demo:2.1:") {
		t.Fatal(ref, e)
	}
	inv, e := n.PluginInventory(ctx, "demo")
	if e != nil || inv.Versions["demo"] != "2.1" {
		t.Fatal(inv, e)
	}
	if _, e = n.Plugin(grant("software.plugin.remove"), "demo", false); e != nil {
		t.Fatal(e)
	}
	seedRegistration(t, n, "demo.plg", testPLG("demo", "2.0", url))
	const check = "software.plugin.check_updates"
	before := calls
	version, e := n.PluginVersion(ctx, check, "plugin:demo", "")
	if e != nil || version == "" || calls != before {
		t.Fatal("check preflight", e, calls)
	}
	if _, e = n.CheckPlugin(ctx, "demo"); e == nil || calls != before {
		t.Fatal("ungranted check reached the manager")
	}
	got, e := n.CheckPlugin(grant(check), "demo")
	if e != nil || got.Values["available"] != "2.1" || got.Values["installed"] != "2.0" || got.Values["sha256"] != hash(manifest) {
		t.Fatal(got, e)
	}
	if next, err := n.PluginVersion(ctx, check, "plugin:demo", ""); err != nil || next == version || calls != before+1 {
		t.Fatal("refresh did not change the planned cache generation", err)
	}
	marker := n.path("/tmp/plugins/demo.plg.invalid")
	osFixtureWrite(t, marker, `{"version":"2.2","category":"integrity"}`)
	rejected, err := n.CheckPlugin(grant(check), "demo")
	if err != nil || rejected.Values["status"] != "validation_failed" || rejected.Values["rejected_version"] != "2.2" {
		t.Fatal(rejected, err)
	}
	if err = os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if _, e = n.PluginVersion(ctx, "software.plugin.update", "plugin:demo", ""); e != nil {
		t.Fatal(e)
	}
	osFixtureWrite(t, n.path("/tmp/plugins/demo.plg"), "unapproved cache")
	if _, e = n.PluginVersion(ctx, "software.plugin.update", "plugin:demo", ""); e == nil {
		t.Fatal("changed update still eligible")
	}
	osFixtureWrite(t, n.path("/tmp/plugins/demo.plg"), manifest)
	if _, e = n.ChangePlugin(grant("software.plugin.update"), "software.plugin.update", "demo", ""); e != nil {
		t.Fatal(e)
	}
	if _, e = n.PluginVersion(ctx, "software.plugin.update", "plugin:demo", ""); e == nil {
		t.Fatal("already installed update still eligible")
	}
	if e = os.Remove(n.path(registered + "/demo.plg")); e != nil {
		t.Fatal(e)
	}
	if _, e = n.Version(ctx, "plugin:demo"); e == nil {
		t.Fatal("unregistered flash manifest treated as absent")
	}
}

func TestNativeSoftwareLanguageRegistration(t *testing.T) {
	n := softwareFixture(t)
	xml := `<Language><LanguagePack>de_DE</LanguagePack></Language>`
	p := n.path("/approved/lang-de_DE.xml")
	osFixtureWrite(t, p, xml)
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	w, e := z.Create("files/common.txt")
	if e != nil {
		t.Fatal(e)
	}
	fmt.Fprint(w, "de")
	if e = z.Close(); e != nil {
		t.Fatal(e)
	}
	archive := n.path("/approved/lang-de_DE.zip")
	if e = os.WriteFile(archive, b.Bytes(), 0600); e != nil {
		t.Fatal(e)
	}
	n.Approved, e = ApprovePlugins([]string{p, archive})
	if e != nil {
		t.Fatal(e)
	}
	n.Tool = func(ctx context.Context, tool string, args ...string) (string, error) {
		if tool != languageManager || args[0] != "install" || filepath.Base(args[1]) != "lang-de_DE.xml" {
			t.Fatal(tool, args)
		}
		seedRegistration(t, n, "lang-de_DE.xml", xml)
		osFixtureWrite(t, n.path("/usr/local/emhttp/languages/de_DE/common.txt"), "de")
		return "", nil
	}
	const action = "software.plugin.install_language"
	ctx := WithGrant(t.Context(), action, []string{"plugin:lang-de_DE"})
	loose := n.path(languagesDir + "/de_DE")
	osFixtureWrite(t, filepath.Join(loose, "local.txt"), "unpublished")
	if _, e = n.PluginVersion(ctx, action, "plugin:lang-de_DE", ""); e == nil {
		t.Fatal("would clear an unregistered translation directory")
	}
	if e = os.RemoveAll(loose); e != nil {
		t.Fatal(e)
	}
	if _, e = n.ChangePlugin(ctx, action, "lang-de_DE", ""); e != nil {
		t.Fatal(e)
	}
	osFixtureWrite(t, n.path(installed+"/dynamix/lang-de_DE.zip"), "changed")
	if _, e = n.PluginVersion(t.Context(), action, "plugin:lang-de_DE", ""); e == nil {
		t.Fatal("unapproved archive")
	}
}

func TestNativeSoftwareCommunityContainer(t *testing.T) {
	n := softwareFixture(t)
	ctx := t.Context()
	const app = "Demo"
	const repo = "example/demo:1.0"
	seedRegistration(t, n, "community.applications.plg", testPLG("community.applications", "1", "https://example.org/community.applications.plg"))
	osFixtureWrite(t, n.path(installed+"/community.applications/accepted"), "accepted")
	osFixtureWrite(t, n.path(caCache), "[]")
	id := strings.Repeat("a", 64)
	a := CommunityApp{ID: id, Name: app, Kind: "container", Repository: repo}
	result, _ := json.Marshal([]CommunityApp{a})
	xml := `<Container version="2"><Name>Demo</Name><Repository>example/demo:1.0</Repository><Network>bridge</Network></Container>`
	p := n.path("/approved/ca-demo.xml")
	osFixtureWrite(t, p, xml)
	var e error
	n.Approved, e = ApprovePlugins([]string{p})
	if e != nil {
		t.Fatal(e)
	}
	ran := false
	n.Tool = func(ctx context.Context, tool string, args ...string) (string, error) {
		switch {
		case tool == osPHP && slices.Contains(args, caQuery):
			return string(result), nil
		case tool == "/usr/bin/docker" && args[1] == "ls":
			return "", nil
		case tool == osPHP && slices.Contains(args, caDeploy):
			stored, e := regular(n.path(dockerTemplates + "/my-Demo.xml"))
			if e != nil || string(stored) != xml {
				t.Fatal(e)
			}
			ran = true
			return "", nil
		case tool == "/usr/bin/docker" && args[1] == "inspect":
			return strings.Repeat("f", 64) + " /Demo " + repo + " true dockerman", nil
		}
		t.Fatalf("unexpected native invocation %s %v", tool, args)
		return "", nil
	}
	if _, e = n.CommunityVersion(ctx, id); e != nil {
		t.Fatal(e)
	}
	if _, e = n.CommunityInstall(ctx, id); e == nil || ran {
		t.Fatal("missing grant ignored")
	}
	ref, e := n.CommunityInstall(WithGrant(ctx, "software.community_apps.install", []string{"package:" + id}), id)
	if e != nil || !ran || !strings.HasPrefix(ref.Ref, strings.Repeat("f", 64)) {
		t.Fatal(ref, e)
	}
	if _, e = n.CommunityVersion(ctx, id); e == nil {
		t.Fatal("existing template can be overwritten")
	}
}

func TestNativeSoftwareCommunityCacheFormats(t *testing.T) {
	bin, e := exec.LookPath("php")
	if e != nil {
		t.Skip("PHP CLI is required to test native CA cache decoding")
	}
	n := softwareFixture(t)
	seedRegistration(t, n, "community.applications.plg", testPLG("community.applications", "1", ""))
	n.Tool = func(ctx context.Context, tool string, args ...string) (string, error) {
		if tool != osPHP {
			t.Fatal(tool)
		}
		b, e := exec.CommandContext(ctx, bin, args...).Output()
		return string(b), e
	}
	for _, data := range []string{`[{"Name":"Demo","Repository":"demo:v1"}]`, `a:1:{i:0;a:2:{s:4:"Name";s:4:"Demo";s:10:"Repository";s:7:"demo:v1";}}`} {
		osFixtureWrite(t, n.path(caCache), data)
		list, e := n.CommunitySearch(t.Context(), "", "demo")
		if e != nil || len(list.Items) != 1 || list.Items[0].Name != "Demo" {
			t.Fatal(list, e)
		}
	}
}

func TestNativePluginCheckCacheOwnership(t *testing.T) {
	n := softwareFixture(t)
	id := "fixture"
	ctx := WithGrant(t.Context(), "software.plugin.check_updates", []string{"plugin:" + id})
	seedRegistration(t, n, id+".plg", testPLG(id, "1", "https://example.org/fixture.plg"))
	cache := n.path("/tmp/plugins/" + id + ".plg")
	marker := cache + ".invalid"
	other := n.path("/approved/other")
	osFixtureWrite(t, other, "other file")
	n.Tool = func(context.Context, string, ...string) (string, error) {
		t.Fatal("native manager called with an unprotected download destination")
		return "", nil
	}
	for _, tc := range []struct {
		name string
		path string
		link func(string, string) error
	}{{"cache symlink", cache, os.Symlink}, {"validation marker symlink", marker, os.Symlink}, {"cache hard link", cache, os.Link}} {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.link(other, tc.path); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := os.Remove(tc.path); err != nil {
					t.Error(err)
				}
			})
			if _, err := n.CheckPlugin(ctx, id); err == nil {
				t.Fatal("unprotected destination accepted")
			}
		})
	}
	if err := os.Chmod(filepath.Dir(cache), 0777); err != nil {
		t.Fatal(err)
	}
	if _, err := n.CheckPlugin(ctx, id); err == nil {
		t.Fatal("writable plugin cache directory accepted")
	}
}

func TestNativeForcedPluginReinstall(t *testing.T) {
	n := softwareFixture(t)
	const id = "fixture"
	const action = "software.plugin.reinstall"
	data := testPLG(id, "2", "https://example.org/fixture.plg")
	approved := n.path("/approved/fixture.plg")
	osFixtureWrite(t, approved, data)
	var err error
	n.Approved, err = ApprovePlugins([]string{approved})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = n.PluginVersion(t.Context(), action, "plugin:"+id, ""); err == nil {
		t.Fatal("forced reinstall planned without registration")
	}
	seedRegistration(t, n, id+".plg", data)
	key := "plugin:" + id
	ctx := WithGrant(t.Context(), action, []string{key})
	callCount := 0
	n.Tool = func(_ context.Context, manager string, args ...string) (string, error) {
		callCount++
		if manager != pluginTool || len(args) != 3 || args[0] != "install" || filepath.Base(args[1]) != "fixture.plg" || args[2] != "force" {
			t.Fatalf("unexpected reinstall invocation %q %v", manager, args)
		}
		b, err := os.ReadFile(args[1])
		if err != nil || string(b) != data {
			t.Fatal("changed staged manifest")
		}
		if callCount == 2 {
			link := n.path(registered + "/fixture.plg")
			// Hold the old inode via rename to make replacement deterministic.
			if e := os.Rename(link, link+".old"); e != nil {
				t.Fatal(e)
			}
			seedRegistration(t, n, id+".plg", data)
		}
		return "", nil
	}
	if _, err = n.ChangePlugin(t.Context(), action, id, ""); err == nil || callCount != 0 {
		t.Fatal("ungranted reinstall reached manager")
	}
	if _, err = n.ChangePlugin(ctx, action, id, ""); err == nil {
		t.Fatal("unchanged registration accepted on manager acknowledgement")
	}
	ref, err := n.ChangePlugin(ctx, action, id, "")
	if err != nil || !strings.HasPrefix(ref.Ref, id+":2:") {
		t.Fatal(ref, err)
	}
}
