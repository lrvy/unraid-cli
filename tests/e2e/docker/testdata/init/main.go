// PID 1 in the disposable Docker acceptance guest. All device, service and
// network setup in this program applies to the guest's private initramfs.
package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/lrvy/unraid-cli/tests/e2e/docker/internal/startproof"
)

const label = "com.unraid-cli.acceptance=docker"
const engineSocket = "/var/run/docker.sock"
const captureArg = "--capture-dual-stack-start"
const captureCase = "^TestDockerLiveProcessTLS$/^image_update_networks$/^dual_stack$"
const marker = "unraid_cli_docker_acceptance=1"

func mount(kind, path, opts string) error {
	if err := os.MkdirAll(path, 0755); err != nil {
		return err
	}
	return syscall.Mount(kind, path, kind, 0, opts)
}
func loopback() error {
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM, 0)
	if err != nil {
		return err
	}
	defer syscall.Close(fd)
	var ifreq [40]byte // Linux amd64 struct ifreq: name[16] followed by the flags union.
	copy(ifreq[:], "lo")
	for _, request := range []uintptr{syscall.SIOCGIFFLAGS, syscall.SIOCSIFFLAGS} {
		if request == syscall.SIOCSIFFLAGS {
			ifreq[16] |= syscall.IFF_UP
		}
		if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), request, uintptr(unsafe.Pointer(&ifreq[0]))); e != 0 {
			return e
		}
	}
	return nil
}

// The release ships its Linux bridge driver as modules in bzroot. The
// extractor checks the release and supplies the modules for this exact kernel.
func loadBridge() error {
	var params [1]byte
	for _, name := range []string{"llc", "stp", "bridge", "veth"} {
		module, err := os.ReadFile("/modules/" + name + ".ko")
		if err != nil {
			return err
		}
		if len(module) == 0 {
			return fmt.Errorf("empty %s module", name)
		}
		_, _, errno := syscall.Syscall(syscall.SYS_INIT_MODULE, uintptr(unsafe.Pointer(&module[0])), uintptr(len(module)), uintptr(unsafe.Pointer(&params[0])))
		if errno != 0 && errno != syscall.EEXIST {
			return fmt.Errorf("load %s: %w", name, errno)
		}
	}
	return nil
}

func initialize() error {
	if os.Getpid() != 1 {
		return errors.New("requires the acceptance guest init process")
	}
	for _, m := range [][3]string{{"proc", "/proc", ""}, {"devtmpfs", "/dev", ""}, {"devpts", "/dev/pts", "mode=0620,ptmxmode=0666"}, {"sysfs", "/sys", ""}, {"cgroup2", "/sys/fs/cgroup", ""}, {"tmpfs", "/tmp", "mode=1777"}, {"tmpfs", "/run", "mode=0755"}, {"tmpfs", "/dev/shm", "mode=1777"}} {
		if err := mount(m[0], m[1], m[2]); err != nil {
			return fmt.Errorf("mount %s: %w", m[1], err)
		}
	}
	cmdline, err := os.ReadFile("/proc/cmdline")
	if err != nil || !slices.Contains(strings.Fields(string(cmdline)), marker) {
		return errors.New("missing dedicated acceptance guest marker")
	}
	for _, path := range []string{"/var", "/etc/docker", "/usr/bin", "/root", "/boot/config/plugins/dockerMan/templates-user"} {
		if err := os.MkdirAll(path, 0755); err != nil {
			return err
		}
	}
	if err := os.Symlink("/bin/docker", "/usr/bin/docker"); err != nil {
		return err
	}
	if err := os.Symlink("/run", "/var/run"); err != nil {
		return err
	}
	if err := syscall.Sethostname([]byte("cli-docker-test")); err != nil {
		return err
	}
	for path, value := range map[string]string{
		"/etc/passwd":             "root:x:0:0:root:/root:/bin/sh\n",
		"/etc/group":              "root:x:0:\ndocker:x:999:\n",
		"/etc/hosts":              "127.0.0.1 localhost cli-docker-test\n",
		"/etc/resolv.conf":        "",
		"/etc/docker/daemon.json": `{"hosts":["unix://` + engineSocket + `","unix://` + startproof.EngineSocket + `"],"storage-driver":"vfs","features":{"containerd-snapshotter":false},"iptables":false,"ip6tables":false,"ip-forward":false,"ip-masq":false,"exec-opts":["native.cgroupdriver=cgroupfs"]}`,
	} {
		if err := os.WriteFile(path, []byte(value), 0644); err != nil {
			return err
		}
	}
	if err := loadBridge(); err != nil {
		return err
	}
	return loopback()
}
func docker(ctx context.Context, args ...string) (string, error) {
	b, err := exec.CommandContext(ctx, "/bin/docker", args...).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("docker %s: %w: %.1600s", args[0], err, b)
	}
	return strings.TrimSpace(string(b)), nil
}
func seed(ctx context.Context) error {
	if _, err := docker(ctx, "import", "/fixture-root.tar", "cli-test-image:local"); err != nil {
		return err
	}
	if _, err := docker(ctx, "volume", "create", "--label", label, "cli-fixture-keep"); err != nil {
		return err
	}
	for _, name := range []string{"codex-cli-target", "codex-cli-sibling"} {
		args := []string{"run", "--pull=never", "--network=none", "--label", label, "--name", name}
		if name == "codex-cli-target" {
			args = append(args, "--cpuset-cpus", "0-1", "--mount", "type=volume,source=cli-fixture-keep,target=/stored")
		}
		if _, err := docker(ctx, append(args, "-d", "cli-test-image:local", "/fixture")...); err != nil {
			return err
		}
	}
	return nil
}
func run() error {
	if err := initialize(); err != nil {
		return err
	}
	for k, v := range map[string]string{"PATH": "/bin:/usr/bin:/sbin:/usr/sbin", "HOME": "/root", "TMPDIR": "/tmp", "DOCKER_RAMDISK": "1", "GOMAXPROCS": "2"} {
		if err := os.Setenv(k, v); err != nil {
			return err
		}
	}
	logPath := filepath.Join("/tmp", "dockerd.log")
	f, err := os.Create(logPath)
	if err != nil {
		return err
	}
	defer f.Close()
	daemon := exec.Command("/bin/dockerd", "--config-file=/etc/docker/daemon.json")
	daemon.Stdout = f
	daemon.Stderr = f
	if err := daemon.Start(); err != nil {
		return err
	}
	done := make(chan struct{})
	var daemonErr error
	go func() { daemonErr = daemon.Wait(); close(done) }()
	defer func() {
		_ = daemon.Process.Signal(syscall.SIGTERM)
		select {
		case <-done:
		case <-time.After(3 * time.Second):
		}
	}()
	cmdline, err := os.ReadFile("/proc/cmdline")
	if err != nil {
		return err
	}
	waitExpiry := slices.Contains(strings.Fields(string(cmdline)), "unraid_cli_a3_wait_expiry=1")
	testTimeout := 600 * time.Second
	if waitExpiry {
		testTimeout += 6 * time.Minute
	}
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout+2*time.Minute)
	defer cancel()
	wait, stop := context.WithTimeout(ctx, 100*time.Second)
	defer stop()
	for {
		if conn, e := net.DialTimeout("unix", engineSocket, time.Second); e == nil {
			conn.Close()
			if version, e := docker(wait, "version", "--format", "{{.Server.Version}} API {{.Server.APIVersion}} min {{.Server.MinAPIVersion}}"); e == nil {
				fmt.Println("Engine:", version)
				break
			}
		}
		select {
		case <-done:
			return fmt.Errorf("dockerd exited before readiness: %v", daemonErr)
		case <-wait.Done():
			return errors.New("timed out waiting for Docker")
		case <-time.After(150 * time.Millisecond):
		}
	}
	kernel, err := os.ReadFile("/proc/sys/kernel/osrelease")
	if err != nil {
		return err
	}
	fmt.Printf("Kernel: %s", kernel)
	if err := seed(ctx); err != nil {
		return err
	}
	testCtx, stopTests := context.WithTimeout(ctx, testTimeout)
	defer stopTests()
	captureErr := runLiveTests(testCtx, true, false)
	suiteErr := runLiveTests(testCtx, false, waitExpiry)
	return errors.Join(captureErr, suiteErr)
}

func runLiveTests(ctx context.Context, capture, waitExpiry bool) error {
	deadline, _ := ctx.Deadline()
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return context.DeadlineExceeded
	}
	args := []string{"-test.v", "-test.timeout=" + remaining.String()}
	var cmd *exec.Cmd
	if capture {
		args = append(args, "-test.run", captureCase)
		cmd = exec.CommandContext(ctx, "/init", append([]string{captureArg}, args...)...)
		cmd.SysProcAttr = &syscall.SysProcAttr{Unshareflags: syscall.CLONE_NEWNS}
	} else {
		args = append(args, "-test.run", "^TestDockerLiveProcessTLS$", "-test.skip", captureCase)
		cmd = exec.CommandContext(ctx, "/tests/live.test", args...)
	}
	if waitExpiry {
		cmd.Env = append(os.Environ(), "UNRAID_CLI_A3_WAIT_EXPIRY=1")
	}
	out, err := cmd.CombinedOutput()
	text := string(out)
	fmt.Print(text)
	if err != nil {
		return err
	}
	if !strings.Contains(text, "--- PASS: TestDockerLiveProcessTLS (") || strings.Contains(text, "--- SKIP:") {
		return errors.New("missing full test verdict")
	}
	const capturedPass = "--- PASS: TestDockerLiveProcessTLS/image_update_networks/dual_stack ("
	if capture {
		if !strings.Contains(text, capturedPass) || !strings.Contains(text, "with missing /fixture OCI error; restored container ") {
			return errors.New("missing dual-stack test or native Engine start response")
		}
	} else if strings.Contains(text, capturedPass) || !strings.Contains(text, "--- PASS: TestDockerLiveProcessTLS/container_exec/nonzero_exit (") {
		return errors.New("missing direct Engine control or repeated capture test")
	}
	return nil
}

// This helper runs in a child mount namespace. The Agent and CLI processes
// started by live.test inherit the overlay. Other Engine clients keep the direct path.
func runCaptured(args []string) (result error) {
	cmdline, err := os.ReadFile("/proc/cmdline")
	if err != nil {
		return err
	}
	ours, err := os.Readlink("/proc/self/ns/mnt")
	if err != nil {
		return err
	}
	parent, err := os.Readlink("/proc/1/ns/mnt")
	if err != nil {
		return err
	}
	if os.Getppid() != 1 || ours == parent || !slices.Contains(strings.Fields(string(cmdline)), marker) {
		return errors.New("start capture requires a private mount namespace in the release guest")
	}
	stop, err := startproof.Listen()
	if err != nil {
		return err
	}
	defer stop()
	if err := syscall.Mount(startproof.CaptureSocket, engineSocket, "", syscall.MS_BIND, ""); err != nil {
		return err
	}
	defer func() { result = errors.Join(result, syscall.Unmount(engineSocket, 0)) }()
	cmd := exec.Command("/tests/live.test", args...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	return cmd.Run()
}
func main() {
	if len(os.Args) > 1 && os.Args[1] == captureArg {
		if err := runCaptured(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if os.Getpid() != 1 {
		fmt.Fprintln(os.Stderr, "requires disposable guest PID 1")
		os.Exit(2)
	}
	if err := run(); err != nil {
		fmt.Println("Docker acceptance error:", err)
		if b, e := os.ReadFile("/tmp/dockerd.log"); e == nil {
			if len(b) > 4096 {
				b = b[len(b)-4096:]
			}
			fmt.Printf("Docker log tail: %s\n", b)
		}
		fmt.Println("DOCKER_ACCEPTANCE_FAIL")
	} else {
		fmt.Println("DOCKER_ACCEPTANCE_PASS")
	}
	syscall.Sync()
	syscall.Reboot(syscall.LINUX_REBOOT_CMD_POWER_OFF)
	select {}
}
