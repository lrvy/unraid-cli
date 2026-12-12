//go:build linux && amd64 && integration

package networkrules_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const (
	getAction    = "network.interface_rules.get"
	updateAction = "network.interface_rules.update"
	savedPath    = "/boot/config/network-rules.cfg"
	marker       = "/tmp/network-rules.tmp"
	journal      = persist + "/observations.json"
	macA         = "02:a0:c9:74:01:e1"
	macB         = "02:a0:c9:74:01:e2"
)

var uuid = regexp.MustCompile("^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$")
var runID = regexp.MustCompile("^[0-9a-f]{64}$")

func read(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
func text(t *testing.T, path string) string {
	t.Helper()
	return strings.TrimSpace(string(read(t, path)))
}
func digest(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }
func parseJSON(t *testing.T, b []byte, v any) {
	t.Helper()
	if err := json.Unmarshal(b, v); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
}

func guestPhase(t *testing.T) int {
	t.Helper()
	cmdline := strings.Fields(text(t, "/proc/cmdline"))
	if !slices.Contains(cmdline, "unraid_cli_network_rules_acceptance=1") {
		t.Skip("requires the marked disposable network rules guest")
	}
	phase, err := strconv.Atoi(os.Getenv("UNRAID_CLI_NETWORK_RULES_PHASE"))
	if err != nil || phase < 1 || phase > 3 {
		t.Fatal("PID 1 did not supply a valid network rules phase")
	}
	if os.Geteuid() != 0 || !strings.HasSuffix(text(t, "/proc/sys/kernel/osrelease"), "-Unraid") ||
		text(t, "/sys/class/block/vda/serial") != "netrules-e2e-cfg" || text(t, "/sys/class/block/vda/size") != "524288" {
		t.Fatal("incorrect guest, phase or dedicated boot disk")
	}
	mounted := false
	for _, line := range strings.Split(text(t, "/proc/self/mountinfo"), "\n") {
		left, right, ok := strings.Cut(line, " - ")
		a, b := strings.Fields(left), strings.Fields(right)
		if ok && len(a) > 5 && a[4] == "/boot" {
			if mounted || a[3] != "/" || len(b) < 3 || b[0] != "btrfs" || b[1] != "/dev/vda" {
				t.Fatalf("unexpected /boot mount: %s", line)
			}
			mounted = true
		}
	}
	if !mounted {
		t.Fatal("/boot is missing its dedicated mount")
	}
	return phase
}

type nic struct{ MAC, PCI string }

func physical(t *testing.T) [2]nic {
	t.Helper()
	nics, err := net.Interfaces()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, n := range nics {
		if n.Name != "lo" {
			path, err := filepath.EvalSymlinks(filepath.Join("/sys/class/net", n.Name))
			if err != nil {
				t.Fatal(err)
			}
			if strings.HasPrefix(path, "/sys/devices/virtual/net/") {
				addresses, err := n.Addrs()
				if err != nil || len(addresses) != 0 || n.Flags&net.FlagUp != 0 {
					t.Fatalf("unexpected active virtual device %s: %v", n.Name, addresses)
				}
				continue
			}
		}
		names = append(names, n.Name)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"eth0", "eth1", "lo"}) {
		t.Fatalf("unexpected guest interfaces: %v", names)
	}
	var live [2]nic
	for i := range live {
		name := "eth" + strconv.Itoa(i)
		n, err := net.InterfaceByName(name)
		if err != nil {
			t.Fatal(err)
		}
		addrs, err := n.Addrs()
		if err != nil || len(addrs) != 0 || n.Flags&net.FlagUp != 0 {
			t.Fatalf("isolated device %s addresses %v flags %v (%v)", name, addrs, n.Flags, err)
		}
		base := "/sys/class/net/" + name
		path, err := filepath.EvalSymlinks(base + "/device")
		if err != nil {
			t.Fatal(err)
		}
		driver, err := filepath.EvalSymlinks(base + "/device/driver")
		if err != nil {
			t.Fatal(err)
		}
		pci := filepath.Base(path)
		if filepath.Base(driver) != "e1000" || text(t, base+"/device/vendor") != "0x8086" || text(t, base+"/device/device") != "0x100e" ||
			!regexp.MustCompile("^[0-9a-f]{4}:[0-9a-f]{2}:[0-9a-f]{2}\\.[0-7]$").MatchString(pci) {
			t.Fatalf("unexpected physical device for %s: %s %s", name, path, driver)
		}
		mac := text(t, base+"/address")
		permanent, _ := command(t, nil, 0, "/usr/sbin/ethtool", "-P", name)
		if text(t, base+"/addr_assign_type") != "0" || strings.TrimSpace(string(permanent)) != "Permanent address: "+mac || n.HardwareAddr.String() != mac {
			t.Fatalf("permanent address for %s does not match kernel and ethtool: %s %q", name, mac, permanent)
		}
		live[i] = nic{mac, pci}
	}
	if live[0].PCI == live[1].PCI || !((live[0].MAC == macA && live[1].MAC == macB) || (live[0].MAC == macB && live[1].MAC == macA)) {
		t.Fatalf("unexpected NIC inventory: %+v", live)
	}
	return live
}

func swappedRules(t *testing.T, b []byte, initial [2]nic) []byte {
	t.Helper()
	// Keep native order, comments, CRLF and all hardware match attributes intact.
	lines := strings.Split(string(b), "\n")
	for i, n := range initial {
		from, to := fmt.Sprintf(`NAME="eth%d"`, i), fmt.Sprintf(`NAME="eth%d"`, 1-i)
		found := 0
		for j, line := range lines {
			if strings.HasPrefix(line, `SUBSYSTEM=="net",`) && strings.Contains(line, `ATTR{address}=="`+n.MAC+`"`) {
				if strings.Count(line, from) != 1 {
					t.Fatalf("unexpected initial rule for %s: %q", n.MAC, line)
				}
				lines[j] = strings.Replace(line, from, to, 1)
				found++
			}
		}
		if found != 1 {
			t.Fatalf("expected 1 native rule for %s, got %d", n.MAC, found)
		}
	}
	return []byte(strings.Join(lines, "\n"))
}

type history struct {
	Original []byte
	Initial  [2]nic
	Boots    []string
	Receipts []json.RawMessage
}

func verifyState(t *testing.T, c client, boot string, saved []byte, savedNICs, live [2]nic, pending bool) {
	t.Helper()
	actual := read(t, savedPath)
	if !bytes.Equal(actual, saved) {
		t.Fatalf("saved configuration hash %s, expected %s; actual:\n%s", digest(actual), digest(saved), actual)
	}
	if current := physical(t); current != live {
		t.Fatalf("current MAC/PCI bindings %+v, expected %+v", current, live)
	}
	m, err := os.Lstat(marker)
	if pending {
		if err != nil || !m.Mode().IsRegular() || m.Size() != 0 {
			t.Fatalf("invalid pending marker: %v (%v)", m, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("pending marker remains: %v (%v)", m, err)
	}
	body, _ := c.request(t, viewer, 0, "call", getAction)
	var out struct{ Values map[string]string }
	parseJSON(t, body, &out)
	want := map[string]string{"boot_id": boot, "saved.sha256": digest(saved), "reboot_required": strconv.FormatBool(pending)}
	for i := range live {
		want["saved.eth"+strconv.Itoa(i)] = savedNICs[i].MAC
		want["running.eth"+strconv.Itoa(i)] = live[i].MAC
	}
	if !reflect.DeepEqual(out.Values, want) {
		t.Fatalf("incorrect native rule observations: %+v, expected %+v", out.Values, want)
	}
	t.Logf("boot_id=%s saved=%s,%s running=eth0:%s@%s,eth1:%s@%s sha256=%s reboot_required=%t", boot, savedNICs[0].MAC, savedNICs[1].MAC, live[0].MAC, live[0].PCI, live[1].MAC, live[1].PCI, digest(saved), pending)
}

func payload(macs [2]nic) string {
	type rule struct {
		Interface string `json:"interface"`
		MAC       string `json:"mac"`
	}
	b, err := json.Marshal(map[string]any{"rules": []rule{{"eth0", macs[0].MAC}, {"eth1", macs[1].MAC}}})
	if err != nil {
		panic(err)
	}
	return string(b)
}

type receipt struct {
	ID, Action, Status string
	RequestID          string `json:"request_id"`
	Targets            []string
	Results            []struct {
		Target, Status string
		Evidence       struct{ Ref string }
	}
}

func lookup(t *testing.T, c client, expected json.RawMessage) {
	t.Helper()
	var r receipt
	parseJSON(t, expected, &r)
	var want any
	parseJSON(t, expected, &want)
	for _, id := range []string{r.ID, r.RequestID} {
		body, _ := c.request(t, operator, 0, "run", "lookup", id)
		var got any
		parseJSON(t, body, &got)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("stored receipt for %s differs from invocation", id)
		}
	}
}

func writeRules(t *testing.T, c client, nics [2]nic, status, ref string) json.RawMessage {
	t.Helper()
	request := text(t, "/proc/sys/kernel/random/uuid")
	body, stderr := c.request(t, operator, 0, "call", updateAction, "--input", payload(nics), "--request-id", request, "--apply")
	var r receipt
	parseJSON(t, body, &r)
	if !uuid.MatchString(request) || !runID.MatchString(r.ID) || r.RequestID != request || strings.TrimSpace(stderr) != request || r.Action != updateAction ||
		r.Status != status || !slices.Equal(r.Targets, []string{"host"}) || len(r.Results) != 1 || r.Results[0].Target != "host" || r.Results[0].Status != status ||
		status == "succeeded" && r.Results[0].Evidence.Ref != ref {
		t.Fatalf("invalid %s receipt: %s, stderr=%q", status, body, stderr)
	}
	lookup(t, c, body)
	t.Logf("update request=%s run=%s status=%s evidence=%s", request, r.ID, r.Status, r.Results[0].Evidence.Ref)
	return body
}

func denyReadOnly(t *testing.T, c client, nics [2]nic) {
	t.Helper()
	input := payload(nics)
	_, stderr := c.request(t, viewer, 2, "plan", updateAction, "--input", input)
	if strings.TrimSpace(stderr) != "unknown or unauthorized action" {
		t.Fatalf("read-only token plan denial: %q", stderr)
	}
	body, _ := c.request(t, operator, 0, "plan", updateAction, "--input", input)
	var plan struct {
		ID, Action string
		Targets    []string
	}
	parseJSON(t, body, &plan)
	if !uuid.MatchString(plan.ID) || plan.Action != updateAction || !slices.Equal(plan.Targets, []string{"host"}) {
		t.Fatalf("invalid operator plan %q", body)
	}
	req := text(t, "/proc/sys/kernel/random/uuid")
	_, stderr = c.request(t, viewer, 2, "call", updateAction, "--input", input, "--apply", "--plan", plan.ID, "--request-id", req)
	if strings.TrimSpace(stderr) != "unknown or unauthorized action" {
		t.Fatalf("read-only token apply denial: %q", stderr)
	}
	for _, endpoint := range []struct{ path, body string }{
		{"/plans", `{"action":"update","input":` + input + "}"},
		{"/actions/update", `{"plan":"` + plan.ID + `","input":` + input + "}"},
	} {
		request, err := http.NewRequestWithContext(t.Context(), "POST", c.url+"/api/v2/workflows/network.interface_rules"+endpoint.path, strings.NewReader(endpoint.body))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+text(t, viewer))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Idempotency-Key", req)
		resp, err := c.http.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("read-only %s response: HTTP %d", endpoint.path, resp.StatusCode)
		}
	}
	t.Log("read-only CLI discovery excluded update; direct TLS plan and apply returned HTTP 403")

}

func TestNetworkRulesRebootTLS(t *testing.T) {
	phase := guestPhase(t)
	live := physical(t)
	t.Logf("physical e1000 inventory: sysfs NET_ADDR_PERM and ethtool -P agree; eth0=%s@%s eth1=%s@%s", live[0].MAC, live[0].PCI, live[1].MAC, live[1].PCI)
	boot := text(t, "/proc/sys/kernel/random/boot_id")
	if !uuid.MatchString(boot) {
		t.Fatalf("invalid kernel boot ID %q", boot)
	}
	var h history
	if phase == 1 {
		if err := os.Mkdir(persist, 0700); err != nil {
			t.Fatal(err)
		}
		h.Original, h.Initial = read(t, savedPath), live
	} else {
		parseJSON(t, read(t, journal), &h)
	}
	if len(h.Boots) != phase-1 || slices.Contains(h.Boots, boot) || len(h.Receipts) != []int{0, 2, 3}[phase-1] {
		t.Fatalf("unexpected prior boots/receipts for phase %d: %v, %d receipts", phase, h.Boots, len(h.Receipts))
	}
	baseline := h.Initial
	swapped := [2]nic{baseline[1], baseline[0]}
	swappedBytes := swappedRules(t, h.Original, baseline)
	c := startAgent(t, phase)
	for _, prior := range h.Receipts {
		lookup(t, c, prior)
	}
	switch phase {
	case 1:
		verifyState(t, c, boot, h.Original, baseline, baseline, false)
		denyReadOnly(t, c, swapped)
		verifyState(t, c, boot, h.Original, baseline, baseline, false)
		foreign := swapped
		foreign[0].MAC = "02:a0:c9:74:01:ff"
		h.Receipts = append(h.Receipts, writeRules(t, c, foreign, "failed", ""))
		verifyState(t, c, boot, h.Original, baseline, baseline, false)
		h.Receipts = append(h.Receipts, writeRules(t, c, swapped, "succeeded", digest(swappedBytes)))
		verifyState(t, c, boot, swappedBytes, swapped, baseline, true)
	case 2:
		verifyState(t, c, boot, swappedBytes, swapped, swapped, false)
		h.Receipts = append(h.Receipts, writeRules(t, c, baseline, "succeeded", digest(h.Original)))
		verifyState(t, c, boot, h.Original, baseline, swapped, true)
	case 3:
		verifyState(t, c, boot, h.Original, baseline, baseline, false)
	}
	h.Boots = append(h.Boots, boot)
	b, err := json.MarshalIndent(h, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(journal+".new", b, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(journal+".new", journal); err != nil {
		t.Fatal(err)
	}
	t.Logf("NETWORK_RULES_PHASE_%d_VERIFIED boots=%v prior_receipts=%d", phase, h.Boots, []int{0, 2, 3}[phase-1])
}
