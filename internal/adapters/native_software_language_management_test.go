package adapters

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestLanguageRemovalAndInventory(t *testing.T) {
	n := softwareFixture(t)
	const id, locale, action = "lang-de_DE", "de_DE", "software.language.remove"
	const doc = "<Language><LanguagePack>de_DE</LanguagePack><Version>2026.12.01</Version></Language>"
	paths := n.languageRemovalPaths(id)
	xml := n.path("/approved/" + id + ".xml")
	archive := n.path("/approved/" + id + ".zip")
	osFixtureWrite(t, xml, doc)
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	w, err := z.Create("nested/COMMON.TXT")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = w.Write([]byte("fixture")); err != nil {
		t.Fatal(err)
	}
	if err = z.Close(); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(archive, b.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	n.Approved, err = ApprovePlugins([]string{xml, archive})
	if err != nil {
		t.Fatal(err)
	}
	seedRegistration(t, n, id+".xml", doc)
	osFixtureWrite(t, paths[5], b.String())
	osFixtureWrite(t, filepath.Join(paths[0], "common.txt"), "fixture")
	osFixtureWrite(t, filepath.Join(paths[0], "common.dot"), "generated")
	osFixtureWrite(t, paths[1], "generated")
	osFixtureWrite(t, paths[4], doc)
	if err = os.MkdirAll(n.path(languagesDir+"/en_US"), 0700); err != nil {
		t.Fatal(err)
	}
	osFixtureWrite(t, n.path(languagesDir+"/fr_FR/translations.txt"), "bonjour")
	osFixtureWrite(t, n.path(registered+"/lang-fr_FR.xml"), "<Language><LanguagePack>fr_FR</LanguagePack><Version>2</Version></Language>")

	rows, err := n.Languages(t.Context(), "")
	want := []LanguagePack{{id, locale, "2026.12.01", "registered"}, {"lang-en_US", "en_US", "", "builtin"}, {"lang-fr_FR", "fr_FR", "2", "local"}}
	if err != nil || !reflect.DeepEqual(rows.Items, want) {
		t.Fatal(rows, err)
	}
	rows, err = n.Languages(t.Context(), id)
	if err != nil || !reflect.DeepEqual(rows.Items, want[:1]) {
		t.Fatal(rows, err)
	}
	key := "plugin:" + id
	ctx := WithGrant(t.Context(), action, []string{key})
	if _, err = n.PluginVersion(ctx, action, "plugin:lang-en_US", ""); err == nil {
		t.Fatal("built-in language eligible for removal")
	}
	if _, err = n.PluginVersion(ctx, action, "plugin:lang-fr_FR", ""); err == nil {
		t.Fatal("unapproved developer language eligible for removal")
	}
	if _, err = n.ChangePlugin(WithGrant(t.Context(), action, []string{"plugin:lang-fr_FR"}), action, id, ""); err == nil {
		t.Fatal("ungranted removal")
	}
	osFixtureWrite(t, n.path(dynamixCFG), "[display]\nlocale=de_DE\n")
	active := locale
	leaveCache := true
	n.Tool = func(ctx context.Context, tool string, args ...string) (string, error) {
		switch tool {
		case osPHP:
			if len(args) != 4 || args[0] != "-r" || args[2] != "--" || args[3] != n.path(dynamixCFG) {
				t.Fatal("unexpected locale lookup", args)
			}
			return active, nil
		case languageManager:
			if !reflect.DeepEqual(args, []string{"remove", locale}) {
				t.Fatal(args)
			}
			for _, path := range paths {
				if leaveCache && path == paths[4] {
					continue
				}
				if err := os.RemoveAll(path); err != nil {
					t.Fatal(err)
				}
			}
			return "", nil
		}
		t.Fatal(tool)
		return "", nil
	}
	if _, err = n.ChangePlugin(ctx, action, id, ""); !errors.Is(err, ErrNotApplied) {
		t.Fatal("active language eligible", err)
	}
	active = "fr_FR"
	web := n.path("/usr/local/emhttp/webGui")
	dynamix := n.path("/usr/local/emhttp/plugins/dynamix")
	if err = os.MkdirAll(filepath.Dir(dynamix), 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(web, dynamix); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink("plugins/dynamix", web); err != nil {
		t.Fatal(err)
	}
	substitute := filepath.Join(paths[0], "unowned.txt")
	osFixtureWrite(t, substitute, "preserve")
	if _, err = n.ChangePlugin(ctx, action, id, ""); !errors.Is(err, ErrNotApplied) {
		t.Fatal("directory with extra files eligible", err)
	}
	if err = os.Remove(substitute); err != nil {
		t.Fatal(err)
	}
	// PHP can exit successfully despite a failed unlink. Detect the remaining cache.
	if _, err = n.ChangePlugin(ctx, action, id, ""); err == nil || errors.Is(err, ErrNotApplied) {
		t.Fatal("unchecked native deletion", err)
	}
	seedRegistration(t, n, id+".xml", doc)
	osFixtureWrite(t, paths[5], b.String())
	osFixtureWrite(t, filepath.Join(paths[0], "common.txt"), "fixture")
	leaveCache = false
	ref, err := n.ChangePlugin(ctx, action, id, "")
	if err != nil || ref.Ref != "removed:"+id {
		t.Fatal(ref, err)
	}
	rows, err = n.Languages(t.Context(), "")
	if err != nil || !reflect.DeepEqual(rows.Items, want[1:]) {
		t.Fatal(rows, err)
	}
}

func TestCheckedLanguageUpdate(t *testing.T) {
	const id, action, key = "lang-de_DE", "software.language.update", "plugin:lang-de_DE"
	n := softwareFixture(t)
	paths := n.languageRemovalPaths(id)
	ctx := WithGrant(t.Context(), action, []string{key})
	xmlPath, zipPath := n.path("/approved/"+id+".xml"), n.path("/approved/"+id+".zip")
	zipBytes := func(contents string) []byte {
		var b bytes.Buffer
		z := zip.NewWriter(&b)
		w, err := z.Create("common.txt")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = w.Write([]byte(contents)); err != nil {
			t.Fatal(err)
		}
		if err = z.Close(); err != nil {
			t.Fatal(err)
		}
		return b.Bytes()
	}
	v1, v2 := zipBytes("old"), zipBytes("new")
	const head = "<Language><TemplateURL>https://example.test/pack.xml</TemplateURL><LanguagePack>de_DE</LanguagePack>"
	const old = head + "<Version>1</Version></Language>"
	const next = head + "<Version>2</Version></Language>"
	osFixtureWrite(t, xmlPath, next)
	osFixtureWrite(t, zipPath, string(v2))
	seedRegistration(t, n, id+".xml", old)
	osFixtureWrite(t, paths[5], string(v1))
	osFixtureWrite(t, filepath.Join(paths[0], "common.txt"), "old")
	var err error
	n.Approved, err = ApprovePlugins([]string{xmlPath, zipPath})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = n.PluginVersion(ctx, action, key, ""); err == nil {
		t.Fatal("approved, unchecked update was eligible")
	}
	failInstall := true
	n.Tool = func(ctx context.Context, tool string, args ...string) (string, error) {
		if tool != languageManager || len(args) != 2 {
			t.Fatal(tool, args)
		}
		switch args[0] {
		case "check":
			if args[1] != "de_DE" {
				t.Fatal(args)
			}
			osFixtureWrite(t, paths[4], next)
		case "install":
			actual, err := regular(paths[5])
			if err != nil || !bytes.Equal(actual, v2) {
				t.Fatal("incorrect archive")
			}
			m, err := os.ReadFile(args[1])
			if err != nil || string(m) != next {
				t.Fatal("incorrect XML")
			}
			if failInstall {
				return "", errors.New("native install failed")
			}
			seedRegistration(t, n, id+".xml", next)
			osFixtureWrite(t, filepath.Join(paths[0], "common.txt"), "new")
		default:
			t.Fatal(args)
		}
		return "", nil
	}
	const check = "software.language.check_updates"
	version, err := n.PluginVersion(t.Context(), check, key, "")
	if err != nil || version == "" {
		t.Fatal("language check preflight", err)
	}
	if _, err := n.CheckLanguage(ctx, id); err == nil {
		t.Fatal("update grant allowed a language check")
	}
	if _, err := os.Lstat(paths[4]); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("check preflight or denied check populated the cache")
	}
	results, err := n.CheckLanguage(WithGrant(t.Context(), check, []string{key}), id)
	if err != nil || results.Values["id"] != id || results.Values["installed"] != "1" || results.Values["available"] != "2" || results.Values["sha256"] != hash(next) {
		t.Fatal(results, err)
	}
	if after, err := n.PluginVersion(t.Context(), check, key, ""); err != nil || after == version {
		t.Fatal("refresh did not change the planned cache generation", err)
	}
	osFixtureWrite(t, paths[4], old)
	if _, err = n.PluginVersion(ctx, action, key, ""); err == nil {
		t.Fatal("unapproved cache accepted")
	}
	osFixtureWrite(t, paths[4], next)
	if _, err = n.ChangePlugin(ctx, action, id, ""); err == nil || errors.Is(err, ErrNotApplied) {
		t.Fatal("uncertain dispatch", err)
	}
	actual, err := regular(paths[5])
	if err != nil || !bytes.Equal(actual, v1) {
		t.Fatal("previous ZIP not restored for original registration")
	}
	failInstall = false
	if _, err = n.ChangePlugin(ctx, action, id, ""); err != nil {
		t.Fatal(err)
	}
	if _, err = n.PluginVersion(ctx, action, key, ""); err == nil {
		t.Fatal("same-version update still eligible")
	}
}

func TestLanguageMetadataRequiresUniqueIdentity(t *testing.T) {
	for _, fields := range []string{
		"<LanguagePack>de_DE</LanguagePack>",
		"<Version>1</Version><Version>2</Version>",
		"<TemplateURL>a</TemplateURL><TemplateURL>b</TemplateURL>",
	} {
		doc := "<Language><LanguagePack>de_DE</LanguagePack>" + fields + "</Language>"
		if _, e := readLanguageMetadata([]byte(doc), "lang-de_DE"); e == nil {
			t.Fatal("ambiguous language metadata accepted")
		}
	}
}
