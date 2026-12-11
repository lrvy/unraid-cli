//go:build linux && amd64 && integration

package native_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lrvy/unraid-cli/internal/disk"
)

// PHP emits only a small status or a verified numeric UID. The password for a
// check travels over stdin. Only a record with the generated username is used.
const guestAccountProbe = `
[$script,$op,$user,$first,$second,$uid] = $argv;
if (!preg_match('/^ucli_[a-z2-7]{18}$/D',$user) || $first==='' || $second==='') exit(2);
function record($path,$user,$optional) {
    if ($optional && !file_exists($path)) return null;
    $f = @fopen($path, 'rb');
    if (!$f) exit(2);
    $found = null;
    while (($line = fgets($f)) !== false) {
        if (!str_starts_with($line, $user.':')) continue;
        if ($found !== null) exit(2);
        $found = explode(':', rtrim($line,"\r\n"));
    }
    if (!feof($f)) exit(2);
    fclose($f);
    return $found;
}
$registry = @parse_ini_file('/var/local/emhttp/users.ini',true,INI_SCANNER_RAW);
if (!is_array($registry)) exit(2);
// INI_SCANNER_RAW preserves section quotes. The authoritative account name
// is the row's name field; check uniqueness before using it as a lookup.
$records=[];
foreach ($registry as $row) {
    $n=$row['name']??'';
    if ($n==='' || isset($records[$n])) exit(2);
    $records[$n]=$row;
}
$registry=$records;
if (!isset($registry['root'])) exit(2);
$live = record('/etc/passwd',$user,false);
$saved = record('/boot/config/passwd',$user,true);
$smb = record('/var/lib/samba/private/smbpasswd',$user,true);
$bootSmb = record('/boot/config/smbpasswd',$user,true);
$shadow = record('/etc/shadow',$user,false);
$bootShadow = record('/boot/config/shadow',$user,true);
if (!isset($registry[$user]) && $live===null && $saved===null && $smb===null && $bootSmb===null && $shadow===null && $bootShadow===null) {
    echo 'absent'; exit;
}
if (!$live || !$saved || count($live)!==7 || count($saved)!==7 || !preg_match('/^[0-9]+$/D',$live[2]) ||
    (int)$live[2]<1000 || $live[2]!==$saved[2] || ($uid!=='' && $uid!==$live[2]) ||
    !isset($registry[$user]['name'],$registry[$user]['desc']) || $registry[$user]['name']!==$user ||
    $live[4]!==$saved[4] || $live[4]!==$registry[$user]['desc'] || !in_array($live[4],[$first,$second],true)) {
    echo 'unverified'; exit;
}
if ($op==='owner') {echo $live[2]; exit;}
if ($op!=='match' && $op!=='reject') exit(2);
if (!$smb || !$bootSmb || count($smb)<5 || count($bootSmb)<5 || !preg_match('/^[0-9a-f]{32}$/iD',$smb[3]) ||
    !hash_equals(strtolower($smb[3]),strtolower($bootSmb[3])) ||
    str_contains($smb[4],'D') || str_contains($bootSmb[4],'D')) exit(2);
$password=stream_get_contents(STDIN);
if (!$password || !preg_match('/^[A-Za-z0-9]+$/D',$password)) exit(2);
$matches=hash_equals(strtolower($smb[3]),hash('md4',implode("\0",str_split($password))."\0"));
echo (($op==='match')===$matches) ? 'verified' : 'unverified';
`

func probeGuestAccount(ctx context.Context, op, user, first, second, uid, password string) (string, bool) {
	cmd := exec.CommandContext(ctx, "/usr/bin/php", "-n", "-d", "display_errors=0", "-d", "log_errors=0", "-r", guestAccountProbe, "--", op, user, first, second, uid)
	cmd.Stdin = strings.NewReader(password)
	b, err := cmd.Output()
	if err != nil {
		return "", false
	}
	got := string(b)
	switch got {
	case "absent", "unverified", "verified":
		return got, true
	}
	number, err := strconv.ParseUint(got, 10, 32)
	if err != nil || number < 1000 || strconv.FormatUint(number, 10) != got {
		return "", false
	}
	return got, true
}

func TestNativeLocalUserLifecycle(t *testing.T) {
	if os.Getenv("UNRAID_NATIVE_USERS_E2E") != "1" {
		t.Skip("requires the isolated local-user fixture")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	cli := guestWorkflowCLI(t, ctx)
	vendor, err := os.ReadFile("/sys/class/dmi/id/sys_vendor")
	if err != nil || strings.TrimSpace(string(vendor)) != "QEMU" || os.Geteuid() != 0 {
		t.Fatal("requires the root-operated isolated QEMU guest")
	}
	conn, err := net.DialTimeout("tcp4", "127.0.0.1:445", 3*time.Second)
	if err != nil {
		t.Fatal("guest SMB must be running on loopback before this fixture can create an account")
	}
	conn.Close()

	user := os.Getenv("UNRAID_NATIVE_TEST_USER")
	if user == "" {
		user = "ucli_" + strings.ToLower(rand.Text()[:18])
	}
	if !regexp.MustCompile(`^ucli_[a-z2-7]{18}$`).MatchString(user) {
		t.Fatal("expected a fresh fixture username")
	}
	scope := "user:" + user
	marker := rand.Text()
	first, second := "CLI fixture "+marker, "CLI updated "+marker
	pass1, pass2 := rand.Text(), rand.Text()
	uid := ""
	state := func(ctx context.Context, op, oldDesc, newDesc, password string) string {
		got, ok := probeGuestAccount(ctx, op, user, oldDesc, newDesc, uid, password)
		if !ok {
			return ""
		}
		return got
	}
	if state(ctx, "owner", first, second, "") != "absent" {
		t.Fatal("cannot prove the generated account is absent")
	}
	put := func(action, password string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "password")
		if err := os.WriteFile(path, []byte(password), 0600); err != nil {
			t.Fatal("could not create private credential file")
		}
		defer os.Remove(path)
		raw, err := cli("credential", "put", "--file", path, "--action", action, "--target", scope)
		var result struct{ Ref string }
		if err != nil || json.Unmarshal(raw, &result) != nil || result.Ref == "" {
			t.Fatal("scoped credential upload failed")
		}
		return result.Ref
	}
	write := func(run func(...string) ([]byte, error), action, request string, input map[string]any) bool {
		t.Helper()
		input["target"] = user
		raw, err := json.Marshal(input)
		if err != nil {
			t.Fatal("invalid fixture input")
		}
		resp, err := run("call", action, "--input", string(raw), "--apply", "--request-id", request)
		var result keyRunReceipt
		if err != nil || json.Unmarshal(resp, &result) != nil {
			resp, err = run("run", "lookup", request)
			result = keyRunReceipt{}
			if err != nil || json.Unmarshal(resp, &result) != nil {
				return false
			}
		}
		return result.Action == action && result.Status == "succeeded" && slices.Equal(result.Targets, []string{scope}) &&
			len(result.Results) == 1 && result.Results[0].Target == scope && result.Results[0].Status == "succeeded" && result.Results[0].Evidence.Ref != ""
	}
	const create = "identity.users.create"
	const update = "identity.users.update"
	const password = "identity.users.password.set"
	const remove = "identity.users.delete"
	deleteRequest := disk.ID()
	createInput := map[string]any{"description": first, "credential_ref": put(create, pass1)}
	// The nonce is in the native registry and both passwd files. On an unknown
	// outcome, clean up only after that independent ownership check succeeds.
	defer func() {
		cleanupCtx, stop := context.WithTimeout(context.WithoutCancel(t.Context()), 35*time.Second)
		defer stop()
		owner := state(cleanupCtx, "owner", first, second, "")
		if owner == "absent" {
			return
		}
		if _, err := strconv.ParseUint(owner, 10, 32); err != nil {
			t.Errorf("fixture ownership could not be verified for %s; review guest state", user)
			return
		}
		if uid == "" {
			uid = owner
		}
		cleanupCLI := guestWorkflowCLI(t, cleanupCtx)
		if !write(cleanupCLI, remove, deleteRequest, map[string]any{"confirm": true}) || state(cleanupCtx, "owner", first, second, "") != "absent" {
			t.Errorf("could not confirm cleanup of the verified fixture %s", user)
		}
	}()
	if !write(cli, create, disk.ID(), createInput) {
		t.Fatal("user creation was not confirmed")
	}
	owner := state(ctx, "owner", first, first, "")
	if _, err := strconv.ParseUint(owner, 10, 32); err != nil {
		t.Fatal("new account identity and persisted description did not match")
	}
	uid = owner
	if state(ctx, "match", first, first, pass1) != "verified" {
		t.Fatal("initial password failed independent verification")
	}
	readInput, _ := json.Marshal(map[string]string{"target": user})
	resp, err := cli("call", "identity.users.get", "--input", string(readInput))
	var users struct{ Items []string }
	if err != nil || json.Unmarshal(resp, &users) != nil || !slices.Equal(users.Items, []string{user}) {
		t.Fatal("scoped CLI read did not return the test user")
	}
	if !write(cli, update, disk.ID(), map[string]any{"description": second}) || state(ctx, "owner", second, second, "") != uid {
		t.Fatal("description change was not confirmed in native and persistent records")
	}
	if !write(cli, password, disk.ID(), map[string]any{"credential_ref": put(password, pass2)}) ||
		state(ctx, "match", second, second, pass2) != "verified" || state(ctx, "reject", second, second, pass1) != "verified" {
		t.Fatal("password rotation was not confirmed")
	}
	owned := func(checkCtx context.Context) bool { return state(checkCtx, "owner", second, second, "") == uid }
	checkUserAvatar(t, ctx, cli, user, owned, write)
	if os.Getenv("UNRAID_NATIVE_CREDENTIAL_E2E") == "1" {
		const seal = "identity.credential.set"
		checkUserCredential(t, cli, user, put(seal, rand.Text()))
	}
	if shares := os.Getenv("UNRAID_NATIVE_ACL_SHARES"); shares != "" {
		checkGuestUserACL(t, ctx, cli, user, strings.Split(shares, ","), owned)
	}
	if state(ctx, "owner", second, second, "") != uid {
		t.Fatal("fixture identity changed before deletion")
	}
	if !write(cli, remove, deleteRequest, map[string]any{"confirm": true}) || state(ctx, "owner", first, second, "") != "absent" {
		t.Fatal("fixture deletion was not confirmed")
	}
}

func checkUserAvatar(t *testing.T, ctx context.Context, cli func(...string) ([]byte, error), user string, owned func(context.Context) bool, write func(func(...string) ([]byte, error), string, string, map[string]any) bool) {
	t.Helper()
	const update = "identity.users.update"
	installed := filepath.Join("/boot/config/plugins/dynamix/users", user+".png")
	if _, err := os.Lstat(installed); !errors.Is(err, os.ErrNotExist) || !owned(ctx) {
		t.Fatal("cannot verify a fresh avatar target")
	}
	path := filepath.Join(t.TempDir(), "avatar.png")
	pic := image.NewRGBA(image.Rect(0, 0, 1, 1))
	pic.Set(0, 0, color.RGBA{R: 89, G: 136, B: 207, A: 255})
	var data bytes.Buffer
	if err := png.Encode(&data, pic); err != nil {
		t.Fatal("could not encode fixture avatar")
	}
	if err := os.WriteFile(path, data.Bytes(), 0600); err != nil {
		t.Fatal("could not stage fixture avatar")
	}
	raw, err := cli("artifact", "put", "--file", path, "--action", update, "--target", "user:"+user)
	var meta struct{ ID, Target, Action string }
	if err != nil || json.Unmarshal(raw, &meta) != nil || meta.ID == "" || meta.Target != "user:"+user || meta.Action != update {
		t.Fatal("scoped avatar upload failed")
	}
	resetRequest := disk.ID()
	defer func() {
		if _, err := os.Lstat(installed); errors.Is(err, os.ErrNotExist) {
			return
		}
		cleanupCtx, stop := context.WithTimeout(context.WithoutCancel(t.Context()), 35*time.Second)
		defer stop()
		got, err := os.ReadFile(installed)
		if err != nil || !bytes.Equal(got, data.Bytes()) || !owned(cleanupCtx) {
			t.Error("cannot verify the installed avatar for fixture cleanup")
			return
		}
		if !write(guestWorkflowCLI(t, cleanupCtx), update, resetRequest, map[string]any{"reset_avatar": true}) {
			t.Error("could not confirm the fixture avatar reset receipt")
		}
		if _, err := os.Lstat(installed); !errors.Is(err, os.ErrNotExist) {
			t.Error("fixture avatar still present")
		}
	}()
	if !write(cli, update, disk.ID(), map[string]any{"avatar_ref": meta.ID}) {
		t.Fatal("scoped avatar update failed")
	}
	got, err := os.ReadFile(installed)
	if err != nil || !bytes.Equal(got, data.Bytes()) {
		t.Fatal("native avatar bytes did not match")
	}
	if !owned(ctx) || !write(cli, update, resetRequest, map[string]any{"reset_avatar": true}) {
		t.Fatal("scoped avatar reset failed")
	}
	if _, err := os.Lstat(installed); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("native avatar reset was not confirmed")
	}
}

func checkUserCredential(t *testing.T, cli func(...string) ([]byte, error), user, initial string) {
	t.Helper()
	const action = "identity.credential.set"
	scope := "user:" + user
	apply := func(ref string) keyRunReceipt {
		request := disk.ID()
		input, _ := json.Marshal(map[string]string{"target": user, "credential_ref": ref})
		raw, err := cli("call", action, "--input", string(input), "--apply", "--request-id", request)
		var receipt keyRunReceipt
		if err != nil || json.Unmarshal(raw, &receipt) != nil {
			raw, err = cli("run", "lookup", request)
			if err != nil || json.Unmarshal(raw, &receipt) != nil {
				t.Fatal("credential receipt unavailable")
			}
		}
		if receipt.Action != action || !slices.Equal(receipt.Targets, []string{scope}) || len(receipt.Results) != 1 || receipt.Results[0].Target != scope {
			t.Fatal("credential receipt did not match scoped user")
		}
		return receipt
	}
	rotate := func(ref string) string {
		rec := apply(ref)
		e, ok := rec.verifiedKeyResult(action, []string{scope})
		deadline, err := time.Parse(time.RFC3339Nano, e.ExpiresAt)
		if !ok || e.Ref == ref || err != nil || !deadline.After(time.Now()) {
			t.Fatal("fresh credential reference or expiry was not confirmed")
		}
		return e.Ref
	}
	issued := rotate(initial)
	rotate(issued)
	used := apply(initial)
	if used.Status != "failed" || used.Results[0].Status != "failed" {
		t.Fatal("consumed credential reference was accepted again")
	}
}
