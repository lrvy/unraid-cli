//go:build linux && amd64 && integration

package native_test

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// Only installed binaries and libraries are bound into a fresh tmpfs root.
// No host account, key directory, socket, device disk, or Agent state is bound.
func TestNativePrivateSSHKeys(t *testing.T) {
	if os.Getenv("UNRAID_NATIVE_SSH_KEYS_E2E") != "1" {
		t.Skip("requires the designated disposable QEMU guest")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	release, err := os.ReadFile("/etc/unraid-version")
	kernel, kernelErr := os.ReadFile("/proc/sys/kernel/osrelease")
	if os.Geteuid() != 0 || err != nil || kernelErr != nil ||
		!slices.Contains(strings.Split(string(release), "\n"), `version="7.4.1"`) ||
		!strings.HasSuffix(strings.TrimSpace(string(kernel)), "-Unraid") {
		t.Fatal("requires the root-operated Unraid 7.4.1 guest")
	}
	path := "PATH=/usr/sbin:/usr/bin:/sbin:/bin"
	serials := exec.CommandContext(ctx, "/bin/bash", "--noprofile", "--norc", "-c", "lsblk -nd -o SERIAL")
	serials.Dir, serials.Env = "/", []string{path, "HOME=/nonexistent", "LC_ALL=C"}
	b, err := serials.Output()
	disks := strings.Fields(string(b))
	if err != nil || !slices.Contains(disks, "DEVBOOT1") || !slices.Contains(disks, "DEVDATA1") {
		t.Fatal("requires the designated guest disk serials")
	}
	args := []string{"--mount", "--pid", "--net", "--fork", "--mount-proc", "--kill-child=KILL", "--propagation", "private",
		"--", "/bin/bash", "--noprofile", "--norc", "-c", sshPrivateRoot, "fixture"}
	for _, ns := range []string{"mnt", "pid", "net"} {
		id, err := os.Readlink("/proc/self/ns/" + ns)
		if err != nil {
			t.Fatal("cannot identify caller namespace")
		}
		args = append(args, id)
	}
	for _, env := range []string{"UNRAID_NATIVE_AGENT", "UNRAID_NATIVE_CLI"} {
		p := os.Getenv(env)
		if !strings.HasPrefix(p, "/tmp/") || filepath.Clean(p) != p {
			t.Fatal("place the fixture binaries under /tmp")
		}
		args = append(args, p)
	}
	cmd := exec.CommandContext(ctx, "/usr/bin/unshare", append(args, sshPrivateCheck)...)
	cmd.Dir, cmd.Env = "/", []string{path, "HOME=/nonexistent", "LC_ALL=C"}
	out, err := cmd.Output()
	if err != nil || !bytes.Equal(out, []byte("PASS private SSH key authorization and persistence\n")) {
		// Command output and diagnostics may contain a credential or key. Only
		// forward the fixed checkpoint with a numeric source line.
		stage := regexp.MustCompile(`(?m)^FAIL (mounts|fixtures|agent|denial|replace|clear) line [0-9]+$`).Find(out)
		t.Fatalf("private SSH acceptance failed (%s)", stage)
	}
}

const sshPrivateRoot = `
set -Eeuo pipefail
umask 077
trap 'printf "FAIL mounts line %s\n" "$LINENO"' ERR
[[ $$ == 1 && $1 != "$(readlink /proc/self/ns/mnt)" && $2 != "$(readlink /proc/self/ns/pid)" && $3 != "$(readlink /proc/self/ns/net)" ]]
[[ $(findmnt -n -o PROPAGATION -T /run) == private ]]
# Unraid kernels may instantiate unconfigured tunnel devices in every new
# netns. Only loopback may be UP, addressed or named in a route.
ip link set lo up
ip -j link show | jq -e '[.[]|select(.flags|index("UP"))|.ifname] == ["lo"]' >/dev/null
ip -j addr show | jq -e 'all(.[]; .ifname == "lo" or (.addr_info|length)==0)' >/dev/null
for family in -4 -6; do ip -j "$family" route show table all | jq -e 'all(.[]; (.dev // "lo") == "lo")' >/dev/null; done
mount -t tmpfs -o mode=0700,nosuid,nodev tmpfs /run
tree=/run/ssh-key-guest
mkdir -p "$tree"/{usr,bin,sbin,lib,lib64,boot,etc,var,root,fixture,run,dev,proc,tmp}
for dir in usr bin sbin lib lib64; do
    mount --bind "/$dir" "$tree/$dir"
    mount -o remount,bind,ro "$tree/$dir"
done
mount -t proc -o ro,nosuid,nodev,noexec proc "$tree/proc"
for node in null random urandom zero; do
    touch "$tree/dev/$node"
    mount --bind "/dev/$node" "$tree/dev/$node"
done
ln -s /proc/self/fd "$tree/dev/fd"
for binary in "$4" "$5"; do [[ -f $binary && -x $binary && $(realpath "$binary") == "$binary" ]]; done
install -m 0700 "$4" "$tree/fixture/agent"
install -m 0700 "$5" "$tree/fixture/cli"
exec chroot "$tree" /usr/bin/setpriv --bounding-set=-all --inh-caps=-all --ambient-caps=-all --no-new-privs \
    /bin/bash --noprofile --norc -c "$6"
`

const sshPrivateCheck = `
set -Eeuo pipefail
umask 077
stage=fixtures
trap 'printf "FAIL %s line %s\n" "$stage" "$LINENO"' ERR
[[ $$ == 1 && $(stat -fc %T /) == tmpfs && $(stat -c %d /) == "$(stat -c %d /root)" && $(stat -c %d /) == "$(stat -c %d /boot)" ]]
grep -Eq '^CapEff:[[:space:]]+0+$' /proc/1/status
grep -Eq '^CapBnd:[[:space:]]+0+$' /proc/1/status
grep -Eq '^NoNewPrivs:[[:space:]]+1$' /proc/1/status
export HOME=/root SSL_CERT_FILE=/fixture/server.crt
cd /fixture
mkdir -p /boot/config/ssh/root /root/.ssh /var/local/emhttp /var/lib/samba/private
ln -s /boot/config/ssh/root/authorized_keys /root/.ssh/authorized_keys
ln -s /run /var/run
echo 'version="7.4.1"' > /etc/unraid-version
echo 'root:x:0:0:fixture:/root:/bin/bash' > /etc/passwd
echo 'root:x:0:' > /etc/group
echo 'root:!:20000:0:99999:7:::' > /etc/shadow
cp /etc/{passwd,shadow} /boot/config/
touch /var/lib/samba/private/smbpasswd /boot/config/smbpasswd
printf '["root"]\nname="root"\ndesc="fixture"\n' > /var/local/emhttp/users.ini
ssh-keygen -q -t ed25519 -N '' -C fixture -f ephemeral
rm ephemeral
chmod 0600 ephemeral.pub
printf '# cleared by the private fixture\n' > cleared
fingerprint=$(ssh-keygen -E sha256 -lf ephemeral.pub | awk '{print $2}')
[[ $fingerprint == SHA256:* ]]
digest() { sha256sum "$1" | cut -d ' ' -f1; }
added=$(digest ephemeral.pub)
empty=$(digest cleared)
read_action=identity.ssh_keys.get
write_action=identity.ssh_keys.update
stage=agent
admin() { ./agent --state-dir /fixture/state "$@"; }
admin policy set --only-write-domain identity >/dev/null
admin token issue --actions "$read_action,$write_action" --targets "user:root,ssh_keyset:$added,ssh_keyset:$empty" --out writer >/dev/null
admin token issue --actions "$read_action,$write_action" --targets user:root --out restricted >/dev/null
printf '[req]\ndistinguished_name=dn\n[dn]\n' > openssl.cnf
OPENSSL_CONF=/fixture/openssl.cnf openssl req -config /fixture/openssl.cnf -x509 -nodes -newkey rsa:2048 -days 1 \
    -subj /CN=private-ssh -addext subjectAltName=IP:127.0.0.1 -keyout tls.key -out "$SSL_CERT_FILE" >/dev/null 2>&1
endpoint=https://127.0.0.1:19443
./agent --adapters native --state-dir /fixture/state --listen 127.0.0.1:19443 --tls-cert "$SSL_CERT_FILE" --tls-key /fixture/tls.key >agent.log 2>&1 &
agent=$!
trap 'kill "$agent" 2>/dev/null || :; wait "$agent" 2>/dev/null || :' EXIT
code=0
for ((i=0; i<100; i++)); do
    kill -0 "$agent"
    code=$(curl --max-time 1 -s -o /dev/null -w '%{http_code}' --cacert "$SSL_CERT_FILE" "$endpoint/api/v2/openapi.json") || :
    [[ $code != 401 ]] || break
    sleep .1
done
[[ $code == 401 ]]
token=writer
cli() { ./cli --json --server "$endpoint" --token-file "$token" "$@"; }
read_keys() { cli call "$read_action" --input '{"target":"root"}' > read.json; }
stage=denial
persist=/boot/config/ssh/root/authorized_keys
[[ ! -e $persist ]]
read_keys
jq -e '. == {"items":[]}' read.json >/dev/null
make_input() {
    cli credential put --file "$1" --action "$write_action" --target user:root > upload.json
    jq -e -c --arg digest "$(digest "$1")" --argjson clear "$2" \
        'select(.ref | type == "string" and length > 0) | {target:"root", credential_ref:.ref, sha256:$digest, clear:$clear}' upload.json
}
token=restricted
input=$(make_input ephemeral.pub false)
if cli call "$write_action" --input "$input" --apply >denied.out 2>denied.err; then exit 1; fi
grep -Fq 'unknown or unauthorized action' denied.err
jq -cn --argjson in "$input" '{action:"update",input:$in}' >denied-plan.json
{ printf 'Authorization: Bearer '; cat restricted; } > restricted.header
code=$(curl --noproxy '*' --cacert "$SSL_CERT_FILE" -s -o denied-http.json -w '%{http_code}' \
    -H @restricted.header -H 'Content-Type: application/json' --data-binary @denied-plan.json "$endpoint/api/v2/workflows/identity.ssh_keys/plans")
rm -f restricted.header
[[ $code == 403 ]]
[[ ! -e $persist ]]
token=writer
change() {
    local file=$1 clear=$2 hash input req
    hash=$(digest "$file")
    input=$(make_input "$file" "$clear")
    req=$(cat /proc/sys/kernel/random/uuid)
    cli call "$write_action" --input "$input" --apply --request-id "$req" > receipt.json 2>request.log
    jq -e --arg d "$hash" --arg a "$write_action" --arg id "$req" '
        ["ssh_keyset:"+$d, "user:root"] as $targets |
        .request_id == $id and .action == $a and .status == "succeeded" and
        (.targets | sort) == $targets and ([.results[].target] | sort) == $targets and
        all(.results[]; .status == "succeeded" and .evidence.ref == ("persisted:"+$d))' receipt.json >/dev/null
    cli run lookup "$req" > lookup.json
    jq -es '.[0] == .[1]' receipt.json lookup.json >/dev/null
    cmp -s "$file" "$persist"
    cmp -s "$file" /root/.ssh/authorized_keys
    [[ $(stat -c '%a' "$persist") == 600 ]]
}
stage=replace
change ephemeral.pub false
read_keys
jq -e --arg fp "$fingerprint" '. == {"items":[$fp]}' read.json >/dev/null
stage=clear
change cleared true
read_keys
jq -e '. == {"items":[]}' read.json >/dev/null
printf 'PASS private SSH key authorization and persistence\n'
`
