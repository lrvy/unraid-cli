//go:build linux && amd64 && integration

package native_test

import (
	"context"
	"encoding/json/v2"
	"os"
	"os/exec"
	"testing"
	"time"
)

func TestNativeRegistrationStatus(t *testing.T) {
	if os.Getenv("UNRAID_NATIVE_REGISTRATION_E2E") != "1" {
		t.Skip("requires the isolated registration-status guest")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	run := guestWorkflowCLI(t, ctx)
	// Match the native 7.4.1 WebUI's PHP INI semantics. The local process
	// returns only an enumerated code and never opens the license key.
	const script = `$v=@parse_ini_file('/var/local/emhttp/var.ini',true,INI_SCANNER_RAW);
if (!is_array($v) || !array_key_exists('regCheck',$v)) exit(2);
$state=strtoupper($v['regCheck']!==''?$v['regCheck']:($v['regTy']??''));
$known=['TRIAL','BASIC','PLUS','PRO','STARTER','UNLEASHED','LIFETIME','UNREGISTERED','EEXPIRED','EGUID','EGUID1','ETRIAL','ENOKEYFILE','ENOKEYFILE1','ENOKEYFILE2','ENOFLASH','ENOFLASH1','ENOFLASH2','ENOFLASH3','ENOFLASH4','ENOFLASH5','ENOFLASH6','ENOFLASH7','EBLACKLISTED','EBLACKLISTED1','EBLACKLISTED2','ENOCONN'];
if(!in_array($state,$known,true))exit(2); echo $state;`
	native, err := exec.CommandContext(ctx, "/usr/bin/php", "-n", "-d", "display_errors=0", "-d", "log_errors=0", "-r", script).Output()
	if err != nil || len(native) == 0 {
		t.Fatal("native registration code unavailable")
	}
	b, err := run("call", "identity.registration.status", "--input", "{}")
	var result struct {
		State string `json:"state"`
	}
	if err != nil || json.Unmarshal(b, &result, json.RejectUnknownMembers(true)) != nil || result.State != string(native) {
		t.Fatal("agent registration projection did not match the native state")
	}
}
