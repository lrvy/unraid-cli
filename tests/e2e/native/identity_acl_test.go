//go:build linux && amd64 && integration

package native_test

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"regexp"
	"testing"
	"time"

	"github.com/lrvy/unraid-cli/internal/disk"
)

// Observe the named fixture's effective and saved ACL and hash all other user
// grants. Keep the ACL contents inside the guest process.
const guestACLProbe = `
[$script,$share,$user]=$argv;
if (!preg_match('/^ucli_acl_[a-z0-9_]{1,32}$/D',$share) ||
    !preg_match('/^ucli_[a-z2-7]{18}$/D',$user)) exit(2);
$state=@parse_ini_file('/var/local/emhttp/var.ini',false,INI_SCANNER_RAW);
if (($state['fsState']??'')!=='Started') exit(2);
$cfg=@parse_ini_file('/boot/config/shares/'.$share.'.cfg',false,INI_SCANNER_RAW);
$rows=@parse_ini_file('/var/local/emhttp/sec.ini',true,INI_SCANNER_RAW);
if (!is_array($cfg) || !is_array($rows)) exit(2);
$matches=[];
foreach ($rows as $key=>$row) if (trim($key,'"')===$share) $matches[]=$row;
if (count($matches)!==1) exit(2);
$sec=$matches[0];
if (($cfg['shareSecurity']??'')!=='private' || ($sec['security']??'')!=='private' ||
    in_array($sec['export']??'',['','-'],true)) exit(2);
function acl($r,$read,$write,$user) {
    $own='none'; $peers=[];
    foreach ([$read=>'read',$write=>'write'] as $key=>$mode) {
        $names=[];
        foreach (explode(',',$r[$key]??'') as $val) {
            $name=trim($val);
            if ($name==='') continue;
            if (in_array($name,$names,true)) exit(2);
            $names[]=$name;
            if ($name!==$user) continue;
            if ($own!=='none') exit(2);
            $own=$mode;
        }
        $names=array_values(array_diff($names,[$user]));
        sort($names,SORT_STRING);
        $peers[]=$names;
    }
    return [$own,$peers];
}
[$saved,$savedPeers]=acl($cfg,'shareReadList','shareWriteList',$user);
[$live,$livePeers]=acl($sec,'readList','writeList',$user);
echo json_encode(['saved'=>$saved,'live'=>$live,'peers'=>hash('sha256',json_encode([$savedPeers,$livePeers]))]);
`

func checkGuestUserACL(t *testing.T, ctx context.Context, cli func(...string) ([]byte, error), user string, shares []string, owned func(context.Context) bool) {
	t.Helper()
	validShare := regexp.MustCompile(`^ucli_acl_[a-z0-9_]{1,32}$`)
	if len(shares) != 2 || shares[0] == shares[1] || !validShare.MatchString(shares[0]) || !validShare.MatchString(shares[1]) {
		t.Fatal("two distinct dedicated private test shares are required")
	}
	type observation struct{ Saved, Live, Peers string }
	validHash := regexp.MustCompile(`^[a-f0-9]{64}$`)
	observe := func(readCtx context.Context) ([2]observation, bool) {
		var state [2]observation
		for i, share := range shares {
			out, err := exec.CommandContext(readCtx, "/usr/bin/php", "-n", "-d", "display_errors=0", "-d", "log_errors=0", "-r", guestACLProbe, "--", share, user).Output()
			if err != nil || json.Unmarshal(out, &state[i]) != nil || !validHash.MatchString(state[i].Peers) {
				return state, false
			}
		}
		return state, true
	}
	before, ok := observe(ctx)
	if !ok || !owned(ctx) {
		t.Fatal("cannot verify the fresh user and private shares")
	}
	for _, row := range before {
		if row.Saved != "none" || row.Live != "none" {
			t.Fatal("fixture user already has access to a test share")
		}
	}
	const action = "identity.share_access.update"
	apply := func(run func(...string) ([]byte, error), mode string) bool {
		request := disk.ID()
		input, _ := json.Marshal(map[string]any{"target": user, "shares": shares, "access": mode})
		raw, err := run("call", action, "--input", string(input), "--apply", "--request-id", request)
		var receipt keyRunReceipt
		if err != nil || json.Unmarshal(raw, &receipt) != nil {
			raw, err = run("run", "lookup", request)
			if err != nil || json.Unmarshal(raw, &receipt) != nil {
				return false
			}
		}
		_, ok := receipt.verifiedKeyResult(action, []string{"user:" + user, "share:" + shares[0], "share:" + shares[1]})
		return ok
	}
	defer func() {
		cleanupCtx, stop := context.WithTimeout(context.WithoutCancel(t.Context()), 35*time.Second)
		defer stop()
		state, ok := observe(cleanupCtx)
		if ok && state == before {
			return
		}
		if !ok || state[0].Peers != before[0].Peers || state[1].Peers != before[1].Peers || !owned(cleanupCtx) {
			t.Error("share or fixture ownership changed; could not confirm ACL restoration")
			return
		}
		if !apply(guestWorkflowCLI(t, cleanupCtx), "none") {
			t.Error("could not confirm ACL restoration receipt")
			return
		}
		if restored, ok := observe(cleanupCtx); !ok || restored != before {
			t.Error("could not confirm restored native share ACL")
		}
	}()
	restricted := guestWorkflowCLIWithToken(t, ctx, os.Getenv("UNRAID_NATIVE_ACL_DENIAL_TOKEN_FILE"))
	input, _ := json.Marshal(map[string]any{"target": user, "shares": shares, "access": "write"})
	_, err := restricted("call", action, "--input", string(input), "--apply", "--request-id", disk.ID())
	unchanged, ok := observe(ctx)
	if keyCLIHTTPStatus(err) != 403 || !ok || unchanged != before {
		t.Fatal("missing grant did not leave both private shares unchanged")
	}
	for _, mode := range []string{"read", "write", "none"} {
		if !owned(ctx) || !apply(cli, mode) {
			t.Fatalf("could not confirm the scoped %s ACL receipt", mode)
		}
		state, ok := observe(ctx)
		if !ok {
			t.Fatal("private share readback unavailable")
		}
		for i, row := range state {
			if row.Saved != mode || row.Live != mode || row.Peers != before[i].Peers {
				t.Fatalf("scoped %s ACL failed independent readback", mode)
			}
		}
	}
}
