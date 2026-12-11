//go:build linux && amd64

// PID 1 for the diskless system-clock.py guest.
package main

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

const (
	address = "127.0.0.1:19445"
	action  = "system.time.set"
	varINI  = "/var/local/emhttp/var.ini"
	ptpCFG  = "/boot/config/plugins/dynamix/dynamix.cfg"
)

func check(err error) {
	if err != nil {
		panic(err)
	}
}
func must[T any](v T, err error) T { check(err); return v }
func require(condition bool, format string, args ...any) {
	if !condition {
		panic(fmt.Sprintf(format, args...))
	}
}
func contents(path string) string {
	return strings.TrimSpace(string(must(os.ReadFile(path))))
}

func guard() {
	require(os.Getpid() == 1 && os.Geteuid() == 0, "requires guest root PID 1")
	check(syscall.Mount("proc", "/proc", "proc", 0, ""))
	check(syscall.Mount("sysfs", "/sys", "sysfs", 0, ""))
	owner := contents("/clock-owner")
	require(regexp.MustCompile("^[0-9a-f]{32}$").MatchString(owner) &&
		slices.Contains(strings.Fields(contents("/proc/cmdline")), "unraid_cli_clock_acceptance="+owner),
		"initramfs owner differs from the kernel boot marker")
	require(must(os.Readlink("/proc/1/exe")) == "/init" &&
		contents("/proc/sys/kernel/osrelease") == "6.18.64-Unraid" &&
		slices.Contains(strings.Fields(contents("/etc/unraid-version")), "version=\"7.4.1\""), "unexpected init or release")
	require(contents("/sys/class/dmi/id/sys_vendor") == "QEMU" &&
		contents("/sys/class/dmi/id/product_name") == "UnraidClockAcceptance", "unexpected QEMU machine")
	var root syscall.Statfs_t
	check(syscall.Statfs("/", &root))
	require(root.Type == 0x01021994 || root.Type == 0x858458f6, "expected initramfs root, got %#x", root.Type)
	for _, class := range []string{"block", "net"} {
		for _, dev := range must(os.ReadDir("/sys/class/" + class)) {
			path := must(filepath.EvalSymlinks(filepath.Join("/sys/class", class, dev.Name())))
			require(strings.HasPrefix(path, "/sys/devices/virtual/"), "unexpected device %s", path)
		}
	}
	fmt.Println("guard=guest-root-pid1 own-initramfs boot-marker QEMU 6.18.64-Unraid no-attached-block-or-network-device")
}

func loopback() {
	fd := must(syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM, 0))
	defer syscall.Close(fd)
	var ifreq [40]byte
	copy(ifreq[:], "lo")
	for _, op := range []uintptr{syscall.SIOCGIFFLAGS, syscall.SIOCSIFFLAGS} {
		if op == syscall.SIOCSIFFLAGS {
			ifreq[16] |= syscall.IFF_UP
		}
		_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), op, uintptr(unsafe.Pointer(&ifreq[0])))
		if errno != 0 {
			panic(errno)
		}
	}
}

// Compare the realtime clock independently with Linux CLOCK_MONOTONIC.
// Compare Unix nanoseconds from date so the command's own elapsed time is bounded.
func clock(id uintptr) time.Duration {
	var ts syscall.Timespec
	_, _, errno := syscall.Syscall(syscall.SYS_CLOCK_GETTIME, id, uintptr(unsafe.Pointer(&ts)), 0)
	if errno != 0 {
		panic(errno)
	}
	return time.Duration(ts.Nano())
}

func sample() time.Duration {
	start := clock(0)
	d := must(exec.Command("/bin/date", "+%s%N").Output())
	native := time.Duration(must(strconv.ParseInt(strings.TrimSpace(string(d)), 10, 64)))
	end := clock(0)
	require(start <= native && native <= end, "date outside CLOCK_REALTIME samples")
	return end - clock(1)
}

func stamp(ns time.Duration) string { return time.Unix(0, int64(ns)).UTC().Format(time.RFC3339Nano) }

func cli(wantHTTP int, args ...string) ([]byte, string) {
	cmd := exec.Command("/unraid-cli", append([]string{"--server", "https://" + address,
		"--token-file", "/token", "--json"}, args...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	b, err := cmd.Output()
	message := strings.TrimSpace(stderr.String())
	if wantHTTP == 0 {
		require(err == nil, "cli %s failed: %v %s", args[0], err, message)
	} else {
		lines := strings.Split(message, "\n")
		exit, ok := err.(*exec.ExitError)
		require(ok && exit.ExitCode() == 3 && len(b) == 0 &&
			lines[len(lines)-1] == fmt.Sprintf("agent returned HTTP %d", wantHTTP),
			"expected HTTP %d, got %v %s", wantHTTP, err, message)
	}
	return b, message
}

func syncFixture(ntp, ptp string) {
	check(os.WriteFile(varINI, []byte(fmt.Sprintf("USE_NTP=%q\n", ntp)), 0600))
	check(os.WriteFile(ptpCFG, []byte(fmt.Sprintf("[PTP]\nSYNC=%q\n", ptp)), 0600))
}

func apply(target time.Duration) {
	body, request := cli(0, "call", action, "--input", fmt.Sprintf("{\"time\":%q}", stamp(target)), "--apply")
	var run struct {
		ID, Action, Status string
		Request            string `json:"request_id"`
		Targets            []string
		Results            []struct {
			Target, Status string
			Evidence       struct{ Ref string }
		}
	}
	check(json.Unmarshal(body, &run))
	require(run.ID != "" && run.Action == action && run.Status == "succeeded" && run.Request != "" &&
		run.Request == request && slices.Equal(run.Targets, []string{"host"}) && len(run.Results) == 1,
		"invalid clock receipt")
	row := run.Results[0]
	ref := must(time.Parse(time.RFC3339, row.Evidence.Ref))
	require(row.Target == "host" && row.Status == "succeeded" &&
		(time.Duration(ref.UnixNano())-target).Abs() <= 3*time.Second, "missing timestamp readback")
}

func readTime() {
	before := clock(0)
	b, _ := cli(0, "call", "system.time.get", "--input", "{}")
	var result struct{ Time time.Time }
	check(json.Unmarshal(b, &result))
	ns := time.Duration(result.Time.UnixNano())
	require(before <= ns && ns <= clock(0), "TLS system.time.get outside CLOCK_REALTIME samples")
}

func exercise() {
	check(syscall.Mount("devtmpfs", "/dev", "devtmpfs", 0, ""))
	loopback()
	for _, path := range []string{filepath.Dir(varINI), filepath.Dir(ptpCFG)} {
		check(os.MkdirAll(path, 0700))
	}
	syncFixture("no", "no")
	check(os.Setenv("SSL_CERT_FILE", "/tls/cert.pem"))
	for _, args := range [][]string{
		{"policy", "set", "--only-write-domain", "system"},
		{"token", "issue", "--actions", action + ",system.time.get", "--targets", "host", "--out", "/token"},
	} {
		check(exec.Command("/unraid-agent", append([]string{"--state-dir", "/state"}, args...)...).Run())
	}
	agent := exec.Command("/unraid-agent", "--adapters", "native", "--state-dir", "/state", "--listen", address,
		"--tls-cert", "/tls/cert.pem", "--tls-key", "/tls/key.pem")
	agent.Stderr = os.Stderr
	check(agent.Start())
	defer func() { agent.Process.Kill(); agent.Wait() }()
	roots := x509.NewCertPool()
	require(roots.AppendCertsFromPEM(must(os.ReadFile("/tls/cert.pem"))), "invalid guest TLS certificate")
	probe := &http.Client{
		Transport:     &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots}},
		Timeout:       time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	defer probe.CloseIdleConnections()
	for deadline := time.Now().Add(12 * time.Second); ; {
		resp, err := probe.Get("https://" + address + "/api/v2/info")
		if err == nil {
			resp.Body.Close()
			require(resp.StatusCode == http.StatusUnauthorized, "unexpected TLS readiness status %d", resp.StatusCode)
			fmt.Println("readiness=TLS GET /api/v2/info 401")
			break
		}
		require(time.Now().Before(deadline), "guest Agent TLS readiness timed out: %v", err)
		time.Sleep(100 * time.Millisecond)
	}
	readTime()
	baseline := sample()
	restored := false
	defer func() {
		// The reference is the original realtime plus elapsed guest monotonic time.
		if !restored {
			syncFixture("no", "no")
			check(exec.Command("/bin/date", "-s", stamp(baseline+clock(1))).Run())
			require((sample()-baseline).Abs() < time.Second, "fallback restoration failed")
		}
	}()
	target := clock(0) + 40*time.Second
	apply(target)
	shift := sample() - baseline
	require(shift >= 30*time.Second && shift <= 45*time.Second, "clock shift %s", shift)
	readTime()
	fmt.Printf("forward target=%s realtime_minus_monotonic_delta=%s native_date_and_TLS_readback=passed\n", stamp(target), shift)
	apply(baseline + clock(1))
	residual := sample() - baseline
	require(residual.Abs() < 2*time.Second, "restored clock drift %s", residual)
	readTime()
	fmt.Printf("restored realtime_minus_monotonic_delta=%s native_date_and_TLS_readback=passed\n", residual)
	restored = true

	for _, pair := range [][2]string{{"yes", "no"}, {"no", "yes"}} {
		before := sample()
		input := fmt.Sprintf("{\"time\":%q}", stamp(clock(0)+40*time.Second))
		b, _ := cli(0, "plan", action, "--input", input)
		var plan struct {
			ID, Action, Backend string
			Targets             []string
		}
		check(json.Unmarshal(b, &plan))
		require(plan.ID != "" && plan.Action == action && plan.Backend == "local" && slices.Equal(plan.Targets, []string{"host"}), "invalid local plan")
		syncFixture(pair[0], pair[1])
		cli(502, "plan", action, "--input", input)
		cli(409, "call", action, "--input", input, "--apply", "--plan", plan.ID)
		delta := sample() - before
		require(delta.Abs() < 250*time.Millisecond, "sync refusal changed clock by %s", delta)
		fmt.Printf("sync_fixture ntp=%s ptp=%s preflight=502 stale_apply=409 realtime_minus_monotonic_delta=%s\n", pair[0], pair[1], delta)
		syncFixture("no", "no")
	}
}

func main() {
	guard()
	defer func() {
		if err := recover(); err != nil {
			fmt.Println("CLOCK_ACCEPTANCE_FAIL", err)
		} else {
			fmt.Println("CLOCK_ACCEPTANCE_PASS")
		}
		syscall.Reboot(syscall.LINUX_REBOOT_CMD_POWER_OFF)
		select {}
	}()
	exercise()
}
