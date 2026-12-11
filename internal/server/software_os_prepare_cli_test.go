package server

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/lrvy/unraid-cli/internal/catalog"
	"github.com/lrvy/unraid-cli/internal/cli"
	"github.com/lrvy/unraid-cli/internal/disk"
)

// Exercise the README command sequence over the normal CLI JSON API. The
// server uses a release fixture, and the native transport tests independently
// verify the two publisher requests, credentials and downloaded PLG.
func TestOSPreparePublicCLI(t *testing.T) {
	f, sha, manifestSHA := prepareReleaseFixture(t)
	f.model.Configs["os-publisher-report"] = map[string]string{"version": "7.4.2", "newer": "true", "eligible": "true", "sha256": sha}
	f.state.Tokens[0].Actions = []string{"software.os_update.refresh", "software.os_update.check", catalog.OSPrepare, "software.os_update.apply"}
	f.state.Tokens[0].Targets = []string{"host"}
	f.save()
	srv := httptest.NewServer(f.s)
	defer srv.Close()
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte(f.admin), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(want int, args ...string) M {
		t.Helper()
		var out, stderr bytes.Buffer
		code := cli.Main(append([]string{"--server", srv.URL, "--token-file", file, "--json"}, args...), &out, &stderr, "test")
		if code != want {
			t.Fatalf("%s returned exit %d, expected %d: %s", args[0], code, want, stderr.String())
		}
		if want != 0 {
			return nil
		}
		var body M
		if err := json.Unmarshal(out.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		return body
	}
	refreshed := run(0, "call", "software.os_update.refresh", "--apply")
	if refreshed["status"] != "succeeded" {
		t.Fatal(refreshed)
	}
	current := run(0, "call", "software.os_update.check")["values"].(M)
	if current["report_status"] != "update_available" || current["report_sha256"] != sha {
		t.Fatal("missing eligible publisher digest", current)
	}
	selection := `{"sha256":"` + sha + `"}`
	plan := run(0, "plan", catalog.OSPrepare, "--input", selection)["id"].(string)
	key := disk.ID()
	run(2, "call", catalog.OSPrepare, "--plan", plan, "--input", selection)
	if f.model.Calls["prepareOS"] != 0 {
		t.Fatal("unconfirmed prepare contacted release resolver")
	}
	args := []string{"call", catalog.OSPrepare, "--plan", plan, "--input", selection, "--apply", "--request-id", key}
	receipt := run(0, args...)
	row := receipt["results"].([]any)[0].(M)
	expected := M{"version": "7.4.2", "release_sha256": sha, "plugin_sha256": manifestSHA}
	if receipt["status"] != "succeeded" || !reflect.DeepEqual(row["evidence"].(M)["values"], expected) || f.model.Calls["osChange"] != 0 {
		t.Fatal(receipt)
	}
	if !reflect.DeepEqual(run(0, "run", "lookup", key), receipt) || !reflect.DeepEqual(run(0, args...), receipt) || f.model.Calls["prepareOS"] != 1 {
		t.Fatal("lookup or replay changed the prepared release")
	}
	if run(0, "plan", "software.os_update.apply")["id"] == "" {
		t.Fatal("prepared release missing from native staging plan")
	}
	f.model.Configs["os-publisher-report"]["eligible"] = "false"
	run(0, "call", "software.os_update.refresh", "--apply")
	current = run(0, "call", "software.os_update.check")["values"].(M)
	if current["report_eligible"] != "false" || current["report_sha256"] != nil {
		t.Fatal("ineligible release exposed a preparation digest")
	}
	run(3, "plan", catalog.OSPrepare, "--input", selection)
	if f.model.Calls["prepareOS"] != 1 {
		t.Fatal("ineligible release contacted resolver")
	}
}

func TestOSPrepareExplicitAccountCLI(t *testing.T) {
	f, _, _ := prepareReleaseFixture(t)
	f.model.OS["installed"] = "7.4.9"
	sha := strings.Repeat("b", 64)
	f.model.Configs["os-release:"+sha] = map[string]string{"version": "7.4.1", "manifest": "official-release fixture"}
	f.state.Tokens[0].Actions = []string{catalog.OSPrepare}
	f.state.Tokens[0].Targets = []string{"host"}
	f.save()
	srv := httptest.NewServer(f.s)
	defer srv.Close()
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte(f.admin), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(want int, args ...string) M {
		t.Helper()
		var buf, errs bytes.Buffer
		code := cli.Main(append([]string{"--server", srv.URL, "--token-file", file, "--json"}, args...), &buf, &errs, "test")
		if code != want {
			t.Fatalf("%s exit %d want %d: %s", args[0], code, want, errs.String())
		}
		var out M
		if want == 0 {
			if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
		}
		return out
	}
	run(3, "plan", catalog.OSPrepare, "--input", `{"sha256":"`+sha+`"}`)
	run(3, "plan", catalog.OSPrepare, "--input", `{"version":"7.4.0","sha256":"`+sha+`"}`)
	selection := `{"version":"7.4.1","sha256":"` + sha + `"}`
	plan := run(0, "plan", catalog.OSPrepare, "--input", selection)["id"].(string)
	r := run(0, "call", catalog.OSPrepare, "--plan", plan, "--input", selection, "--apply")
	expected := M{"version": "7.4.1", "release_sha256": sha, "plugin_sha256": disk.Hash([]byte("official-release fixture"))}
	if r["status"] != "succeeded" || !reflect.DeepEqual(r["results"].([]any)[0].(M)["evidence"].(M)["values"], expected) || f.model.OS["installed"] != "7.4.9" {
		t.Fatal("unexpected account callback outcome")
	}
}
