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
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestCommunityLanguageSourceBinding(t *testing.T) {
	const id, name, text = "zz_ZZ", "lang-zz_ZZ", "translation"
	var z bytes.Buffer
	archive := zip.NewWriter(&z)
	member, err := archive.Create("Translations.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = member.Write([]byte(text)); err != nil {
		t.Fatal(err)
	}
	if err = archive.Close(); err != nil {
		t.Fatal(err)
	}
	var manifest string
	mode := "ok"
	mux := http.NewServeMux()
	mux.HandleFunc("/"+name+".xml", func(w http.ResponseWriter, r *http.Request) {
		switch mode {
		case "XML replaced":
			fmt.Fprint(w, "changed")
		case "redirect":
			http.Redirect(w, r, "/unused.xml", http.StatusFound)
		default:
			fmt.Fprint(w, manifest)
		}
	})
	mux.HandleFunc("/"+name+".zip", func(w http.ResponseWriter, _ *http.Request) {
		w.Write(z.Bytes())
		if mode == "ZIP appended" {
			fmt.Fprint(w, "extra")
		}
	})
	mux.HandleFunc("/unused.xml", func(_ http.ResponseWriter, _ *http.Request) { t.Error("client followed a redirect") })
	origin := httptest.NewTLSServer(mux)
	defer origin.Close()
	templateURL, zipURL := origin.URL+"/"+name+".xml", origin.URL+"/"+name+".zip"
	manifest = fmt.Sprintf("<Language><LanguagePack>%s</LanguagePack><Version>1</Version><TemplateURL>%s</TemplateURL><LanguageURL>%s</LanguageURL></Language>", id, templateURL, zipURL)
	n := softwareFixture(t)
	n.client = origin.Client()
	seedRegistration(t, n, "community.applications.plg", testPLG("community.applications", "1", ""))
	osFixtureWrite(t, n.path(caCache), "[]")
	osFixtureWrite(t, n.path(installed+"/community.applications/accepted"), "warning dismissed")
	xmlPath, zipPath := n.path("/approved/"+name+".xml"), n.path("/approved/"+name+".zip")
	osFixtureWrite(t, xmlPath, manifest)
	osFixtureWrite(t, zipPath, z.String())
	n.Approved, err = ApprovePlugins([]string{xmlPath, zipPath})
	if err != nil {
		t.Fatal(err)
	}
	pkg := strings.Repeat("c", 64)
	app := CommunityApp{ID: pkg, Kind: "language", Name: "Language", TemplateURL: templateURL, Source: zipURL, LanguagePack: id}
	installs := 0
	n.Tool = func(ctx context.Context, tool string, args ...string) (string, error) {
		switch {
		case tool == osPHP && slices.Contains(args, caQuery):
			rows, e := json.Marshal([]CommunityApp{app})
			return string(rows), e
		case tool == languageManager && len(args) == 2 && args[0] == "install":
			installs++
			doc, e := os.ReadFile(args[1])
			if e != nil || filepath.Base(args[1]) != name+".xml" || string(doc) != manifest {
				t.Fatal("native install received different XML")
			}
			seedRegistration(t, n, name+".xml", manifest)
			osFixtureWrite(t, n.path(languagesDir+"/"+id+"/translations.txt"), text)
			return "", nil
		default:
			t.Fatalf("unexpected native invocation %s", tool)
			return "", nil
		}
	}
	ctx := WithGrant(t.Context(), "software.community_apps.install", []string{"package:" + pkg})
	for _, candidate := range []struct{ xml, zip string }{{templateURL + "other", zipURL}, {templateURL, zipURL + "other"}, {"", zipURL}} {
		app.TemplateURL, app.Source = candidate.xml, candidate.zip
		if _, err := n.CommunityVersion(ctx, pkg); err == nil {
			t.Fatal("incorrect source pair preflighted")
		}
		if _, err := n.CommunityInstall(ctx, pkg); !errors.Is(err, ErrNotApplied) || installs != 0 {
			t.Fatal("incorrect source pair installed", err)
		}
	}
	app.TemplateURL, app.Source = templateURL, zipURL
	if version, err := n.CommunityVersion(ctx, pkg); err != nil || version == "" {
		t.Fatal(version, err)
	}
	for _, mismatch := range []string{"XML replaced", "ZIP appended", "redirect"} {
		mode = mismatch
		if _, err := n.CommunityInstall(ctx, pkg); !errors.Is(err, ErrNotApplied) || installs != 0 {
			t.Fatalf("%s dispatched: %v", mismatch, err)
		}
		if _, err := os.Lstat(n.path(installed + "/dynamix/" + name + ".zip")); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("an unapproved catalog published an archive")
		}
	}
	mode = "ok"
	ref, err := n.CommunityInstall(ctx, pkg)
	if err != nil || !strings.HasPrefix(ref.Ref, name+":") || installs != 1 {
		t.Fatal(ref, err, installs)
	}
}
