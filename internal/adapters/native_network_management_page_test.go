package adapters

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestNativeNetworkManagementWebUIProofPage(t *testing.T) {
	php, err := exec.LookPath("php")
	if err != nil {
		t.Skip("the native WebUI PHP runtime is required")
	}
	dir := t.TempDir()
	id := strings.Repeat("1", 64)
	page := filepath.Join(dir, id+".php")
	state := filepath.Join(dir, "state.json")
	// Keep this fixture completely inside its own process and session directory.
	quoted, _ := json.Marshal(state)
	code := strings.Replace(managementPage, "'/run/unraid-cli-management-proof.json'", string(quoted), 1)
	if err := os.WriteFile(page, []byte(code), 0600); err != nil {
		t.Fatal(err)
	}
	const prelude = `
session_name('unraid_fixture');
session_save_path($argv[1]);
session_id('fixture');
session_start();
$_SESSION = [];
if ($argv[3] === 'authenticated') $_SESSION['unraid_login'] = time();
session_write_close();
$_COOKIE[session_name()] = 'fixture';
$_SERVER['REQUEST_METHOD'] = 'GET';
$_SERVER['HTTPS'] = $argv[4];
$_SERVER['SERVER_PORT'] = $argv[5];
$_SERVER['HTTP_HOST'] = $argv[6];
register_shutdown_function(function() {echo '|', (http_response_code() ?: 200);});
include $argv[2];`
	for _, tc := range []struct {
		auth, https, port, host string
		expired                 bool
		status                  int
	}{
		{"authenticated", "on", "443", "127.0.0.1:38443", false, 200},
		{"anonymous", "on", "443", "127.0.0.1:38443", false, 403},
		{"authenticated", "", "443", "127.0.0.1:38443", false, 404},
		{"authenticated", "on", "444", "127.0.0.1:38443", false, 404},
		{"authenticated", "on", "443", "elsewhere.test", false, 404},
		{"authenticated", "on", "443", "127.0.0.1:38443", true, 404},
	} {
		expires := time.Now().Add(time.Hour).Unix()
		if tc.expired {
			expires = 0
		}
		payload, _ := json.Marshal(map[string]any{"id": id, "scheme": "https", "host": "127.0.0.1:38443", "port": "443", "proof": "fixture-proof", "expires": expires})
		if err := os.WriteFile(state, payload, 0600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(php, "-d", "auto_prepend_file=", "-d", "auto_append_file=", "-r", prelude, dir, page, tc.auth, tc.https, tc.port, tc.host)
		out, err := cmd.Output()
		expect := "|" + strconv.Itoa(tc.status)
		if tc.status == 200 {
			expect = "fixture-proof" + expect
		}
		if err != nil || string(out) != expect {
			t.Fatalf("unexpected WebUI proof response for %s %s %s, expected %d", tc.auth, tc.port, tc.host, tc.status)
		}
	}
}
