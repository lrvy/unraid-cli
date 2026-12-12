package adapters

import (
	"crypto/md5"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestNextbootLegacyPayloadHTTPS(t *testing.T) {
	const data = "approved package"
	sum := fmt.Sprintf("%x", md5.Sum([]byte(data)))
	var insecureCalls atomic.Int32
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		insecureCalls.Add(1)
		io.WriteString(w, data)
	}))
	t.Cleanup(plain.Close)
	tls := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/release":
			http.Redirect(w, r, "/asset", http.StatusFound)
		case "/downgrade":
			http.Redirect(w, r, plain.URL, http.StatusFound)
		case "/asset":
			io.WriteString(w, data)
		case "/large":
			w.(http.Flusher).Flush()
			io.WriteString(w, data)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(tls.Close)
	n := softwareFixture(t)
	ctx := t.Context()
	key := "demo/pkg.txz"
	sources := map[string]nextbootPayloadFile{key: {URL: tls.URL + "/release", MD5: sum}}
	if _, err := n.bindNextbootPayload(ctx, "demo", sources); err == nil {
		t.Fatal("accepted unknown HTTPS certificate")
	}
	n.client = tls.Client()
	payload, err := n.bindNextbootPayload(ctx, "demo", sources)
	if err != nil || payload[key] != hash(data) {
		t.Fatal("verified legacy digest did not bind payload SHA-256", err, payload)
	}
	v := nextbootInput{payload: payload, sources: sources}
	active, out := t.TempDir(), t.TempDir()
	if err := n.stageNextbootInputs(ctx, active, out, v); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(out, key))
	if err != nil || string(got) != data {
		t.Fatal("wrong bytes in private native staging tree", err)
	}
	payload[key] = hash("different plan")
	if err := n.stageNextbootInputs(ctx, active, t.TempDir(), v); err == nil {
		t.Fatal("declared MD5 accepted against a different planned SHA-256")
	}
	for _, p := range []nextbootPayloadFile{
		{URL: tls.URL + "/asset", MD5: strings.Repeat("0", 32)},
		{URL: tls.URL + "/asset"},
		{URL: tls.URL + "/missing", MD5: sum},
		{URL: tls.URL + "/downgrade", MD5: sum},
		{URL: plain.URL, MD5: sum},
		{URL: tls.URL + "/asset", MD5: sum, Local: "demo/x"},
	} {
		if _, err := n.bindNextbootPayload(ctx, "demo", map[string]nextbootPayloadFile{key: p}); err == nil {
			t.Fatalf("accepted unexpected URL or checksum %v", p)
		}
	}
	if insecureCalls.Load() != 0 {
		t.Fatal("insecure origin was contacted")
	}
	// Exercise both Content-Length and chunked body bounds.
	for _, endpoint := range []string{"/asset", "/large"} {
		small := int64(4)
		if _, err := n.copyNextbootPayload(ctx, nextbootPayloadFile{URL: tls.URL + endpoint, MD5: sum}, io.Discard, &small); err == nil {
			t.Fatal("accepted response over budget", endpoint)
		}
	}
}

func TestNextbootLocalPayloadScope(t *testing.T) {
	n := softwareFixture(t)
	ctx := t.Context()
	path := n.path(installed + "/demo/input/pkg")
	osFixtureWrite(t, path, "approved local")
	osFixtureWrite(t, n.path(installed+"/sibling/private"), "other")
	p := nextbootPayloadFile{Local: "demo/input/pkg"}
	sources := map[string]nextbootPayloadFile{"demo/output": p, "demo/another": p}
	payload, err := n.bindNextbootPayload(ctx, "demo", sources)
	if err != nil || payload["demo/output"] != hash("approved local") || payload["demo/another"] != payload["demo/output"] {
		t.Fatal("LOCAL digest", err, payload)
	}
	active, out := t.TempDir(), t.TempDir()
	v := nextbootInput{payload: payload, sources: sources}
	if err := n.stageNextbootInputs(ctx, active, out, v); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(active, p.Local))
	if err != nil || string(b) != "approved local" {
		t.Fatal("selected source not copied into private active tree", err)
	}
	if entries, err := os.ReadDir(out); err != nil || len(entries) != 0 {
		t.Fatal("LOCAL destination should be produced by native manager", err)
	}
	osFixtureWrite(t, path, "changed local")
	if err := n.stageNextbootInputs(ctx, t.TempDir(), out, v); err == nil {
		t.Fatal("accepted local bytes changed since planning")
	}
	if err := os.Symlink(n.path(installed+"/sibling"), n.path(installed+"/demo/link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(n.path(installed+"/sibling/private"), n.path(installed+"/demo/hard")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"demo/link/private", "demo/hard", "sibling/private", "demo/../sibling/private", "demo//input/pkg", "demo/input"} {
		file := nextbootPayloadFile{Local: path}
		if _, err := n.bindNextbootPayload(ctx, "demo", map[string]nextbootPayloadFile{"demo/output": file}); err == nil {
			t.Fatal("accepted out-of-scope or nonregular LOCAL", path)
		}
	}
}

func TestNextbootPHPLayoutLegacy(t *testing.T) {
	php, err := exec.LookPath("php")
	if err != nil {
		t.Skip("requires PHP with the Unraid SimpleXML extension")
	}
	if err := exec.Command(php, "-r", "exit(function_exists('simplexml_load_file') ? 0 : 1);").Run(); err != nil {
		t.Skip("requires PHP SimpleXML")
	}
	// Method/version-ineligible entries, Run-only scripts and nonpersistent
	// URLs are not used by plugin download. Ignoring them also prevents I/O.
	const plg = `<PLUGIN name="demo" version="2">
<FILE Name="/tmp/tool"><URL>http://unused.example/file</URL></FILE>
<FILE Name="/boot/config/plugins/sibling/missing" Method="remove"><LOCAL>/bad</LOCAL></FILE>
<FILE Name="/boot/config/plugins/sibling/future" Min="8.0"><LOCAL>/bad</LOCAL></FILE>
<FILE Run="/bin/sh"><INLINE>unused</INLINE></FILE>
<FILE Name="/boot/config/plugins/demo/txt"><INLINE>  text  </INLINE></FILE>
<FILE Name="/boot/config/plugins/demo/bin" Type="base64"><INLINE>eA==</INLINE></FILE>
<FILE Name="/boot/config/plugins/demo/local"><LOCAL>/boot/config/plugins/demo/source</LOCAL><INLINE>ignored</INLINE></FILE>
<FILE Name="/boot/config/plugins/demo/remote"><URL>https://example.test/pkg</URL><MD5>9dd4e461268c8034f5c8564e155c67a6</MD5></FILE>
</PLUGIN>`
	p := filepath.Join(t.TempDir(), "demo.plg")
	osFixtureWrite(t, p, plg)
	raw, err := exec.Command(php, "-r", nextbootLayoutPHP, "--", p, "demo", "2", "7.4.1", "1", "", "7.4.1").Output()
	if err != nil {
		t.Fatal(err)
	}
	var files map[string]nextbootPayloadFile
	err = json.Unmarshal(raw, &files)
	if err != nil || len(files) != 4 || files["demo/txt"].SHA256 != hash("text\n") || files["demo/bin"].SHA256 != hash("x") ||
		files["demo/local"].Local != "demo/source" || files["demo/remote"].MD5 != "9dd4e461268c8034f5c8564e155c67a6" {
		t.Fatal("unexpected native layout", string(raw), err)
	}
}
