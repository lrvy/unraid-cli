package adapters

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

var publisherSyntheticKey = []byte{0xfb, 0xff, 0x00, 0x10}

const testPublisherGUID = "ABCD-1234-1200-0123456789AB"

func osPublisherTestIdentity(t *testing.T, n NativeSoftware) {
	t.Helper()
	vars := n.path("/var/local/emhttp/var.ini")
	b, err := os.ReadFile(vars)
	if err != nil {
		t.Fatal(err)
	}
	_, version, err := n.osBoot()
	if err != nil {
		t.Fatal(err)
	}
	osFixtureWrite(t, vars, string(b)+"\nversion="+version+"\nflashGUID="+testPublisherGUID+"\nregGUID="+testPublisherGUID+"\nregFILE=/boot/config/Pro.key\nregTy=Pro\nregExp=0\nregCheck=\"\"\n")
	osFixtureWrite(t, n.path("/boot/config/Pro.key"), string(publisherSyntheticKey))
}

type publisherFixture struct{ version, zip, manifest, zipURL, plgURL string }

func makePublisherFixture() publisherFixture {
	f := publisherFixture{version: "7.4.1", zip: strings.Repeat("2", 64)}
	base := "https://stable.dl.unraid.net/" + f.version + "/" + strings.Repeat("4", 64) + "/"
	f.zipURL = base + "unRAIDServer-7.4.1-x86_64.zip"
	f.plgURL = base + "unRAIDServer.plg"
	f.manifest = `<!DOCTYPE PLUGIN [<!ENTITY zip "` + f.zipURL + `">]><PLUGIN name="unRAIDServer" version="7.4.1" category="stable" pluginURL="` + f.plgURL + `"/>`
	return f
}
func (f publisherFixture) response() map[string]string {
	return map[string]string{"version": f.version, "name": "Unraid " + f.version, "basefile": "unRAIDServer-7.4.1-x86_64.zip", "url": f.zipURL, "sha256": f.zip, "plugin_url": f.plgURL, "plugin_sha256": hash(f.manifest)}
}

func TestNativeOSPublisherBoundLookupTLS(t *testing.T) {
	n := osGUIReportFixture(t, "7.4.0")
	osPublisherTestIdentity(t, n)
	// Only the regFILE selected by a healthy emhttp snapshot is read.
	osFixtureWrite(t, n.path("/boot/config/Unselected.key"), "unrelated synthetic contents")
	id, err := n.osPublisherIdentity()
	if err != nil {
		t.Fatal(err)
	}
	f := makePublisherFixture()
	var hosts []string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hosts = append(hosts, r.Host)
		switch r.Host {
		case "releases.unraid.net":
			if r.Method != "GET" || r.URL.RequestURI() != "/sha256/"+f.zip || r.Header.Get("X-Unraid-Keyfile") != base64.RawURLEncoding.EncodeToString(publisherSyntheticKey) || r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" {
				t.Error("wrong publisher request or encoding")
			}
			json.NewEncoder(w).Encode(f.response())
		case "stable.dl.unraid.net":
			if r.Method != "GET" || r.Header.Get("X-Unraid-Keyfile") != "" || r.URL.RawQuery != "" || "https://"+r.Host+r.URL.Path != f.plgURL {
				t.Error("credential or wrong destination on PLG download")
			}
			io.WriteString(w, f.manifest)
		default:
			t.Error("unexpected host")
		}
	}))
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, ServerName: "example.com", MinVersion: tls.VersionTLS12}, DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		var dialer net.Dialer
		return dialer.DialContext(ctx, network, server.Listener.Addr().String())
	}}
	defer transport.CloseIdleConnections()
	ctx := WithGrant(t.Context(), "software.os_update.prepare", []string{"host"})
	got, err := n.resolvePublisherManifest(ctx, transport, id, f.version, f.zip)
	if err != nil || !slices.Equal(hosts, []string{"releases.unraid.net", "stable.dl.unraid.net"}) || got.Version != f.version || got.ZipSHA256 != f.zip || got.ManifestSHA256 != hash(f.manifest) || !bytes.Equal(got.Manifest, []byte(f.manifest)) {
		t.Fatal("publisher callback and manifest validation failed", err)
	}
}

type osPublisherRoundTrip func(*http.Request) (*http.Response, error)

func (r osPublisherRoundTrip) RoundTrip(req *http.Request) (*http.Response, error) { return r(req) }

func TestNativeOSPublisherRejectsInvalidCallback(t *testing.T) {
	for _, name := range []string{"no-grant", "registered-subject-changed", "version-equals-installed", "digest-input", "denied", "redirect", "plg-redirect", "wrong-host", "other-release", "wrong-archive-digest", "wrong-plugin-digest", "generic-plg", "plg-zip-alias", "wrong-embedded-version", "other-release-token", "weak-zip-hash", "error-response", "no-credential-on-foreign-host"} {
		t.Run(name, func(t *testing.T) {
			n := osGUIReportFixture(t, "7.4.0")
			osPublisherTestIdentity(t, n)
			id, err := n.osPublisherIdentity()
			if err != nil {
				t.Fatal(err)
			}
			f := makePublisherFixture()
			doc := f.response()
			selected, sha := f.version, f.zip
			limit := 1
			ctx := WithGrant(t.Context(), "software.os_update.prepare", []string{"host"})
			switch name {
			case "no-grant":
				ctx = t.Context()
				limit = 0
			case "registered-subject-changed":
				osFixtureWrite(t, n.path("/boot/config/Pro.key"), "other synthetic bytes")
				limit = 0
			case "version-equals-installed":
				selected = "7.4.0"
				limit = 0
			case "digest-input":
				sha = "../sha256"
				limit = 0
			case "plg-redirect", "wrong-plugin-digest":
				limit = 2
			case "wrong-host":
				doc["plugin_url"] = "https://other.invalid/unRAIDServer-7.4.1.plg"
			case "other-release":
				doc["version"] = "7.4.2"
			case "wrong-archive-digest":
				doc["sha256"] = strings.Repeat("0", 64)
			case "generic-plg":
				doc["plugin_url"] = "https://stable.dl.unraid.net/unRAIDServer.plg"
			case "weak-zip-hash":
				doc["plugin_sha256"] = strings.Repeat("1", 32)
			case "plg-zip-alias":
				f.manifest = strings.Replace(f.manifest, f.zipURL, "https://other.invalid/unRAIDServer-7.4.1-x86_64.zip", 1)
				doc["plugin_sha256"] = hash(f.manifest)
				limit = 2
			case "wrong-embedded-version":
				f.manifest = strings.Replace(f.manifest, `version="7.4.1"`, `version="7.4.0"`, 1)
				doc["plugin_sha256"] = hash(f.manifest)
				limit = 2
			case "other-release-token":
				doc["url"] = strings.Replace(f.zipURL, strings.Repeat("4", 64), strings.Repeat("5", 64), 1)
			case "no-credential-on-foreign-host":
				doc["url"] = "https://stable.dl.unraid.net@other.invalid/free.zip"
			}
			count := 0
			rt := osPublisherRoundTrip(func(r *http.Request) (*http.Response, error) {
				count++
				if count > limit {
					t.Fatal("unexpected extra/redirect request")
				}
				header := http.Header{}
				code := 200
				body := ""
				switch r.URL.Host {
				case "releases.unraid.net":
					if count != 1 || r.Header.Get("X-Unraid-Keyfile") == "" {
						t.Fatal("missing scoped credentials")
					}
					if name == "error-response" {
						return nil, errors.New("private proxy-error fixture")
					}
					if name == "denied" {
						code = 403
						body = "private diagnostic fixture"
					} else if name == "redirect" {
						code = 302
						header.Set("Location", "https://stable.dl.unraid.net/unrelated")
					} else {
						b, _ := json.Marshal(doc)
						body = string(b)
					}
				case "stable.dl.unraid.net":
					if r.Header.Get("X-Unraid-Keyfile") != "" {
						t.Fatal("credential on download host")
					}
					body = f.manifest
					if name == "wrong-plugin-digest" {
						body += "changed"
					}
					if name == "plg-redirect" {
						code = 307
						header.Set("Location", "https://other.invalid/redirect")
					}
				default:
					t.Fatal("request to disallowed host")
				}
				return &http.Response{StatusCode: code, Header: header, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
			})
			result, err := n.resolvePublisherManifest(ctx, rt, id, selected, sha)
			if err == nil || count != limit || len(result.Manifest) != 0 || strings.Contains(err.Error(), "private") {
				t.Fatal("failed release lookup exposed data or returned material", count, err)
			}
		})
	}
}

func TestNativeOSPublisherBoundSubject(t *testing.T) {
	for _, name := range []string{"unbound-guid", "missing-guid", "invalid-registration", "expired-update", "expired-trial", "outside-key", "key-symlink", "multiple-key-error", "insecure-key-dir", "unregistered"} {
		t.Run(name, func(t *testing.T) {
			n := osGUIReportFixture(t, "7.4.0")
			osPublisherTestIdentity(t, n)
			v := n.path("/var/local/emhttp/var.ini")
			b, err := os.ReadFile(v)
			if err != nil {
				t.Fatal(err)
			}
			s := string(b)
			key := n.path("/boot/config/Pro.key")
			switch name {
			case "unbound-guid":
				s = strings.Replace(s, "regGUID="+testPublisherGUID, "regGUID=other-device", 1)
			case "missing-guid":
				s = strings.ReplaceAll(s, testPublisherGUID, "")
			case "invalid-registration":
				s = strings.Replace(s, `regCheck=""`, "regCheck=EGUID", 1)
			case "expired-update":
				s = strings.Replace(s, "regExp=0", "regExp=1", 1)
			case "expired-trial":
				s = strings.Replace(s, "regTy=Pro", "regTy=Trial\nregTm2=1", 1)
			case "outside-key":
				s = strings.Replace(s, "=/boot/config/Pro.key", "=/var/tmp/Pro.key", 1)
			case "key-symlink":
				if err := os.Rename(key, key+".moved"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(key+".moved", key); err != nil {
					t.Fatal(err)
				}
			case "multiple-key-error":
				s = strings.Replace(s, `regCheck=""`, "regCheck=EGUID1", 1)
			case "insecure-key-dir":
				if err := os.Chmod(filepath.Dir(key), 0777); err != nil {
					t.Fatal(err)
				}
			case "unregistered":
				if err := os.Remove(key); err != nil {
					t.Fatal(err)
				}
			}
			osFixtureWrite(t, v, s)
			if id, err := n.osPublisherIdentity(); err == nil || id != "" {
				t.Fatal("accepted unbound registration")
			}
		})
	}
}

func TestNativeOSPublisherAccountBranchSelection(t *testing.T) {
	for _, tc := range []struct{ installed, selected, from, to string }{
		{"7.4.1", "7.5.0-rc.1", "stable", "next"},
		{"7.5.0-rc.1", "7.4.1", "next", "stable"},
		{"7.5.0", "7.4.1", "stable", "stable"},
	} {
		t.Run(tc.from+"-to-"+tc.to, func(t *testing.T) {
			n := osGUIReportFixture(t, tc.installed)
			osFixtureWrite(t, n.path(guiReleasePLG), `<PLUGIN name="unRAIDServer" version="`+tc.installed+`" category="`+tc.from+`"/>`)
			osPublisherTestIdentity(t, n)
			subject, err := n.osPublisherIdentity()
			if err != nil {
				t.Fatal(err)
			}
			original := makePublisherFixture()
			rename := strings.NewReplacer(original.version, tc.selected, "stable.dl.unraid.net", tc.to+".dl.unraid.net", `category="stable"`, `category="`+tc.to+`"`)
			manifest, plgURL := rename.Replace(original.manifest), rename.Replace(original.plgURL)
			doc := original.response()
			for key, value := range doc {
				doc[key] = rename.Replace(value)
			}
			doc["plugin_sha256"] = hash(manifest)
			doc["branch"], doc["category"] = tc.to, tc.to
			payload, err := json.Marshal(doc)
			if err != nil {
				t.Fatal(err)
			}
			requests := 0
			transport := osPublisherRoundTrip(func(r *http.Request) (*http.Response, error) {
				var body string
				switch r.URL.String() {
				case "https://releases.unraid.net/sha256/" + original.zip:
					if requests != 0 || r.Header.Get("X-Unraid-Keyfile") == "" {
						t.Fatal("unauthorized release callback")
					}
					body = string(payload)
				case plgURL:
					if requests != 1 || r.Header.Get("X-Unraid-Keyfile") != "" {
						t.Fatal("credential followed the selected branch")
					}
					body = manifest
				default:
					t.Fatal("unapproved branch or target")
				}
				requests++
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}, Request: r}, nil
			})
			got, err := n.resolvePublisherManifest(WithGrant(t.Context(), osPrepareAction, []string{"host"}), transport, subject, tc.selected, original.zip)
			if err != nil || requests != 2 || got.Version != tc.selected || string(got.Manifest) != manifest || got.ManifestSHA256 != hash(manifest) {
				t.Fatal("branch selection failed", err)
			}
		})
	}
}

func TestNativeOSPublisherAccountTargetFloor(t *testing.T) {
	for _, tc := range []struct {
		version string
		allow   bool
	}{
		{"", false}, {"7.4.0", false}, {"7.4.1-rc.1", false}, {"07.4.1", false}, {"7.04.1", false}, {"7.4.01", false},
		{"7.4.1", true}, {"7.4.2-beta.1", true}, {"7.4.10", true}, {"9.0.0-rc.2", true}, {"7.4.1 <8.0.0", false},
	} {
		if validPublisherVersion(tc.version) != tc.allow {
			t.Errorf("unexpected target-floor decision for %q", tc.version)
		}
	}
}

func TestNativeOSPublisherConflictingReleaseInformation(t *testing.T) {
	for _, name := range []string{"duplicate-version", "escaped-duplicate-sha", "duplicate-plugin-url", "branch-field", "category-field", "mixed-callback-hosts", "manifest-category", "split-alias-tokens", "ineligible", "publisher-error"} {
		t.Run(name, func(t *testing.T) {
			n := osGUIReportFixture(t, "7.4.0")
			osPublisherTestIdentity(t, n)
			id, err := n.osPublisherIdentity()
			if err != nil {
				t.Fatal(err)
			}
			f := makePublisherFixture()
			doc := f.response()
			manifest, expectedRequests := f.manifest, 1
			var prefix string
			switch name {
			case "duplicate-version":
				prefix = `"version":"7.4.1",`
			case "escaped-duplicate-sha":
				prefix = `"\u0073ha256":"` + f.zip + `",`
			case "duplicate-plugin-url":
				prefix = `"plugin_url":"https://other.invalid",`
			case "branch-field":
				doc["branch"] = "next"
			case "category-field":
				doc["category"] = "next"
			case "mixed-callback-hosts":
				doc["url"] = strings.Replace(f.zipURL, "stable.dl", "next.dl", 1)
			case "manifest-category":
				manifest = strings.Replace(manifest, `category="stable"`, `category="next"`, 1)
				expectedRequests = 2
			case "split-alias-tokens":
				// One alias in each source is flat; their remaining explicit tokens must agree.
				doc["plugin_url"] = "https://stable.dl.unraid.net/unRAIDServer-7.4.1.plg"
				manifest = strings.NewReplacer(f.zipURL, "https://stable.dl.unraid.net/unRAIDServer-7.4.1-x86_64.zip", f.plgURL, strings.Replace(f.plgURL, strings.Repeat("4", 64), strings.Repeat("3", 64), 1)).Replace(manifest)
				expectedRequests = 2
			case "ineligible":
				prefix = `"isEligible":false,`
			case "publisher-error":
				prefix = `"error":"private upstream failure",`
			}
			doc["plugin_sha256"] = hash(manifest)
			raw, err := json.Marshal(doc)
			if err != nil {
				t.Fatal(err)
			}
			body := "{" + prefix + string(raw[1:])
			requests := 0
			transport := osPublisherRoundTrip(func(r *http.Request) (*http.Response, error) {
				requests++
				if requests > expectedRequests {
					t.Fatal("followed inconsistent release information")
				}
				response := body
				if requests == 2 {
					if r.Header.Get("X-Unraid-Keyfile") != "" {
						t.Fatal("forwarded credentials")
					}
					response = manifest
				}
				return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(response)), Request: r}, nil
			})
			got, err := n.resolvePublisherManifest(WithGrant(t.Context(), osPrepareAction, []string{"host"}), transport, id, f.version, f.zip)
			if !errors.Is(err, ErrNotApplied) || len(got.Manifest) > 0 || requests != expectedRequests {
				t.Fatal("ambiguous release accepted", err, requests)
			}
		})
	}
}

func TestNativeOSPublisherRejectsLocalSelectionBeforeNetwork(t *testing.T) {
	n := osGUIReportFixture(t, "7.4.1")
	osPublisherTestIdentity(t, n)
	identity, err := n.osPublisherIdentity()
	if err != nil {
		t.Fatal(err)
	}
	ctx := WithGrant(t.Context(), osPrepareAction, []string{"host"})
	transport := osPublisherRoundTrip(func(*http.Request) (*http.Response, error) {
		t.Fatal("local selection rejection contacted the publisher")
		return nil, nil
	})
	for _, version := range []string{"", "7.4.1", "7.4.1-rc.1", "7.4.0"} {
		result, err := n.resolvePublisherManifest(ctx, transport, identity, version, strings.Repeat("1", 64))
		if !errors.Is(err, ErrNotApplied) || len(result.Manifest) != 0 {
			t.Errorf("accepted unsupported selection %q", version)
		}
	}
	osFixtureWrite(t, n.path(guiReleasePLG), `<PLUGIN name="unRAIDServer" version="7.4.1" category="unrecognized"/>`)
	if id, err := n.osPublisherIdentity(); err == nil || id != "" {
		t.Fatal("unknown installed channel produced a usable binding")
	}
}
