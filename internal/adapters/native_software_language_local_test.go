package adapters

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"os"
	"testing"
)

func TestDeveloperLanguage(t *testing.T) {
	n := softwareFixture(t)
	const id = "lang-de_DE"
	const locale = "de_DE"
	dir := n.path(languagesDir + "/" + locale)
	reg := n.path(registered + "/" + id + ".xml")
	gui := n.path("/usr/local/emhttp/webGui")
	for _, p := range []string{n.path(languagesDir), gui + "/javascript", n.path("/tmp")} {
		if err := os.MkdirAll(p, 0755); err != nil {
			t.Fatal(err)
		}
	}
	osFixtureWrite(t, gui+"/include/languages.key", "de_DE=Deutsch (German)\nfr_FR=Français (French)\nen_US=English (American)")
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	w, e := z.Create("nested/Translations.TXT")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = w.Write([]byte("v1")); e != nil {
		t.Fatal(e)
	}
	if e = z.Close(); e != nil {
		t.Fatal(e)
	}
	archive := n.path("/approved/" + id + ".zip")
	osFixtureWrite(t, archive, b.String())
	n.Approved, e = ApprovePlugins([]string{archive})
	if e != nil {
		t.Fatal(e)
	}
	host, e := os.Hostname()
	if e != nil {
		t.Fatal(e)
	}
	doc := `<Language><LanguagePack>de_DE</LanguagePack><Language>German</Language><LanguageLocal>Deutsch</LanguageLocal><Name>German translation</Name><Version>2026.12.01</Version><Author>` + host + `</Author><TemplateURL>/var/log/plugins/lang-de_DE.xml</TemplateURL></Language>`
	writes := 0
	unchanged := false
	n.Tool = func(ctx context.Context, tool string, args ...string) (string, error) {
		if tool != osPHP || len(args) < 7 || args[3] != developerLanguagePHP || args[6] != locale {
			t.Fatal("unexpected native invocation", tool, args)
		}
		writes++
		if unchanged {
			return "", nil
		}
		switch args[5] {
		case "add":
			if args[7] != "Deutsch (German)" || args[8] != archive || args[9] != n.Approved[id+".zip"].SHA256 {
				t.Fatal("wrong archive identity")
			}
			osFixtureWrite(t, reg, doc)
			osFixtureWrite(t, dir+"/translations.txt", "v1")
			if e = os.Remove(n.path("/tmp/" + id + ".zip")); e != nil {
				t.Fatal(e)
			}
		case "rm":
			if e = os.RemoveAll(dir); e != nil {
				t.Fatal(e)
			}
			if e = os.Remove(reg); e != nil {
				t.Fatal(e)
			}
		default:
			t.Fatal(args)
		}
		return "", nil
	}
	key := "plugin:" + id
	add := WithGrant(t.Context(), localLanguageAdd, []string{key})
	rm := WithGrant(t.Context(), localLanguageRemove, []string{key})
	if _, e = n.ChangePlugin(WithGrant(t.Context(), localLanguageAdd, []string{"plugin:lang-fr_FR"}), localLanguageAdd, id, ""); e == nil || writes != 0 {
		t.Fatal("wrong-locale grant")
	}
	tmp := n.path("/tmp/" + id + ".zip")
	osFixtureWrite(t, tmp, "sibling")
	if _, e = n.ChangePlugin(add, localLanguageAdd, id, ""); !errors.Is(e, ErrNotApplied) || writes != 0 {
		t.Fatal("existing native temp")
	}
	if v, _ := os.ReadFile(tmp); string(v) != "sibling" {
		t.Fatal("temporary path changed")
	}
	if e = os.Remove(tmp); e != nil {
		t.Fatal(e)
	}
	if _, e = n.ChangePlugin(add, localLanguageAdd, id, ""); e != nil || writes != 1 {
		t.Fatal(e, writes)
	}
	row, e := n.installedLanguage(id)
	if e != nil || row.Source != "local" {
		t.Fatal(row, e)
	}
	v, e := n.PluginVersion(rm, localLanguageRemove, key, "")
	if e != nil {
		t.Fatal(e)
	}
	osFixtureWrite(t, dir+"/retained.json", "{}")
	v2, e := n.PluginVersion(rm, localLanguageRemove, key, "")
	if e != nil || v2 == v {
		t.Fatal("stale generation", e)
	}
	extra := dir + "/other-file"
	osFixtureWrite(t, extra, "unowned")
	if _, e = n.ChangePlugin(rm, localLanguageRemove, id, ""); !errors.Is(e, ErrNotApplied) || writes != 1 {
		t.Fatal("foreign file accepted")
	}
	if e = os.Remove(extra); e != nil {
		t.Fatal(e)
	}
	if e = os.Link(dir+"/translations.txt", extra+".txt"); e != nil {
		t.Fatal(e)
	}
	if _, e = n.ChangePlugin(add, localLanguageAdd, id, ""); !errors.Is(e, ErrNotApplied) || writes != 1 {
		t.Fatal("linked destination accepted")
	}
	if e = os.Remove(extra + ".txt"); e != nil {
		t.Fatal(e)
	}
	unchanged = true
	if _, e = n.ChangePlugin(rm, localLanguageRemove, id, ""); e == nil || errors.Is(e, ErrNotApplied) {
		t.Fatal("unobserved removal accepted")
	}
	unchanged = false
	if ref, e := n.ChangePlugin(rm, localLanguageRemove, id, ""); e != nil || ref.Ref == "" {
		t.Fatal(ref, e)
	}
	if !absentLanguagePath(reg) || !absentLanguagePath(dir) {
		t.Fatal("incomplete removal")
	}
}
