package adapters

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPreparedArchiveProtectedCache(t *testing.T) {
	f := makePublisherFixture()
	const archive = "cached archive fixture"
	selected := PreparedOSRelease{Version: f.version, PluginSHA256: hash(f.manifest), ReleaseSHA256: hash(archive)}
	for _, tc := range []string{"matching", "wrong archive", "writable", "symlink", "absent", "changed manifest"} {
		t.Run(tc, func(t *testing.T) {
			n := NativeSoftware{Root: t.TempDir()}
			cache := n.path("/tmp/unRAIDServer.zip")
			osFixtureWrite(t, cache, archive)
			manifest := f.manifest
			switch tc {
			case "wrong archive":
				osFixtureWrite(t, cache, "old artifact")
			case "writable":
				if err := os.Chmod(cache, 0666); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				if err := os.Rename(cache, cache+".source"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(cache+".source", cache); err != nil {
					t.Fatal(err)
				}
			case "absent":
				if err := os.Remove(cache); err != nil {
					t.Fatal(err)
				}
			case "changed manifest":
				manifest += " "
			}
			dir := t.TempDir()
			err := n.freezePreparedOSArchive(t.Context(), dir, []byte(manifest), selected)
			if tc != "matching" {
				if !errors.Is(err, ErrNotApplied) {
					t.Fatalf("accepted invalid cache: %v", err)
				}
				expectNoFrozenArchive(t, dir)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			osFixtureWrite(t, cache, "concurrent replacement")
			checkFrozenArchive(t, dir, archive)
		})
	}
}

func checkFrozenArchive(t *testing.T, dir, archive string) {
	t.Helper()
	sum := md5.Sum([]byte(archive))
	for name, data := range map[string]string{"selected.zip": archive, "selected.md5": hex.EncodeToString(sum[:]) + "  unRAIDServer.zip\n"} {
		path := filepath.Join(dir, name)
		b, err := os.ReadFile(path)
		if err != nil || string(b) != data {
			t.Fatalf("incorrect private %s", name)
		}
		s, err := os.Lstat(path)
		if err != nil || !s.Mode().IsRegular() || s.Mode().Perm() != 0400 {
			t.Fatalf("incorrect mode for %s", name)
		}
	}
}

func expectNoFrozenArchive(t *testing.T, dir string) {
	t.Helper()
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 0 {
		t.Fatal("invalid download left a private output", err)
	}
}

func TestPreparedArchiveOfficialTransport(t *testing.T) {
	const archive = "downloaded release fixture"
	f := makePublisherFixture()
	for _, tc := range []string{"stable", "next", "replace stale cache", "redirect", "forbidden", "wrong digest", "too large header", "too large stream", "wrong zip host", "wrong directory", "duplicate zip", "invalid manifest digest", "canceled"} {
		t.Run(tc, func(t *testing.T) {
			n := NativeSoftware{Root: t.TempDir()}
			manifest := f.manifest
			selected := PreparedOSRelease{Version: f.version, ReleaseSHA256: hash(archive)}
			wantCalls := 1
			endpoint := f.zipURL
			switch tc {
			case "next":
				manifest = strings.ReplaceAll(manifest, "stable", "next")
				endpoint = strings.ReplaceAll(endpoint, "stable", "next")
			case "replace stale cache":
				osFixtureWrite(t, n.path("/tmp/unRAIDServer.zip"), "stale")
			case "wrong zip host":
				manifest = strings.Replace(manifest, f.zipURL, strings.Replace(f.zipURL, "stable.dl.unraid.net", "download.invalid", 1), 1)
				wantCalls = 0
			case "wrong directory":
				manifest = strings.Replace(manifest, f.zipURL, strings.Replace(f.zipURL, strings.Repeat("4", 64), strings.Repeat("3", 64), 1), 1)
				wantCalls = 0
			case "duplicate zip":
				manifest = strings.Replace(manifest, "]>", "<!ENTITY zip '"+endpoint+"'>]>", 1)
				wantCalls = 0
			case "wrong digest":
				selected.ReleaseSHA256 = hash("other release bytes")
			}
			selected.PluginSHA256 = hash(manifest)
			if tc == "invalid manifest digest" {
				selected.PluginSHA256 = hash("other PLG")
				wantCalls = 0
			}
			ctx := t.Context()
			if tc == "canceled" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
				wantCalls = 0
			}
			calls := 0
			transport := osPublisherRoundTrip(func(req *http.Request) (*http.Response, error) {
				calls++
				if req.Method != http.MethodGet || req.URL.String() != endpoint || req.Header.Get("X-Unraid-Keyfile") != "" || req.Header.Get("Authorization") != "" || req.Header.Get("Cookie") != "" || req.Header.Get("Proxy-Authorization") != "" || req.Body != nil {
					t.Fatal("unexpected zip request or credentials")
				}
				if _, ok := req.Context().Deadline(); !ok {
					t.Fatal("request has no deadline")
				}
				resp := &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), ContentLength: -1, Body: io.NopCloser(strings.NewReader(archive))}
				switch tc {
				case "redirect":
					resp.StatusCode = http.StatusFound
					resp.Header.Set("Location", "https://elsewhere.invalid/zip")
				case "forbidden":
					resp.StatusCode = http.StatusForbidden
				case "too large header":
					resp.ContentLength = int64(len(archive) + 1)
				case "too large stream":
					resp.Body = io.NopCloser(strings.NewReader(archive + "!"))
				}
				return resp, nil
			})
			dir := t.TempDir()
			err := n.freezeOSArchive(ctx, dir, []byte(manifest), selected, transport, int64(len(archive)))
			if calls != wantCalls {
				t.Fatalf("sent %d requests, expected %d", calls, wantCalls)
			}
			switch tc {
			case "stable", "next", "replace stale cache":
				if err != nil {
					t.Fatal(err)
				}
				checkFrozenArchive(t, dir, archive)
			default:
				if !errors.Is(err, ErrNotApplied) {
					t.Fatalf("unsafe archive response: %v", err)
				}
				expectNoFrozenArchive(t, dir)
			}
		})
	}
}
