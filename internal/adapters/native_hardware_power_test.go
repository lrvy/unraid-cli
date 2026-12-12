package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const powerBootID = "f7c070bf-6fa8-452a-8648-11c91d898b1d"

type powerFixture struct {
	root string
	t    *testing.T
}

func newPowerFixture(t *testing.T) powerFixture {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := powerFixture{root, t}
	f.put("/proc/sys/kernel/random/boot_id", powerBootID)
	f.put("/sys/devices/system/cpu/online", "0-3")
	return f
}
func (f powerFixture) put(name, value string) {
	f.t.Helper()
	path := filepath.Join(f.root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(value), 0600); err != nil {
		f.t.Fatal(err)
	}
}
func (f powerFixture) get(name string) string {
	f.t.Helper()
	b, err := os.ReadFile(filepath.Join(f.root, name))
	if err != nil {
		f.t.Fatal(err)
	}
	return string(b)
}
func powerGrant(t *testing.T, action, target string) context.Context {
	return WithGrant(t.Context(), action, []string{target})
}
func TestNativePowerGrantAndButton(t *testing.T) {
	f := newPowerFixture(t)
	original := "[display]\npowerbutton=old\n[powermode]\nother=\"yes\"\n[extra]\nother=42\n"
	f.put(dynamixPowerConfig, original)
	n := NativeHardware{root: f.root}
	args := map[string]any{"behavior": "reboot"}
	for _, ctx := range []context.Context{t.Context(), powerGrant(t, hwGovernor, "host"), powerGrant(t, hwButton, "vm:other")} {
		if _, err := n.UpdatePower(ctx, hwButton, "host", args); err == nil || f.get(dynamixPowerConfig) != original {
			t.Fatal("unauthorized write")
		}
	}
	if _, err := n.PowerVersion(t.Context(), hwButton, "host", map[string]any{"behavior": "command"}); !errors.Is(err, ErrNotApplied) {
		t.Fatal("unexpected behavior accepted")
	}
	version, err := n.PowerVersion(t.Context(), hwButton, "host", args)
	if err != nil {
		t.Fatal(err)
	}
	evidence, err := n.UpdatePower(powerGrant(t, hwButton, "host"), hwButton, "host", args)
	if err != nil || evidence["saved"] != "reboot" {
		t.Fatalf("button: %v %v", evidence, err)
	}
	if got := f.get(dynamixPowerConfig); got != strings.Replace(original, "[extra]", "powerbutton=\"reboot\"\n[extra]", 1) {
		t.Fatal("unrelated section changed", got)
	}
	newVersion, err := n.PowerVersion(t.Context(), hwButton, "host", args)
	if err != nil || newVersion == version {
		t.Fatal("stale button version")
	}
	f.put(dynamixPowerConfig, "[powermode]\npowerbutton=a\npowerbutton=b\n")
	if _, err = n.UpdatePower(powerGrant(t, hwButton, "host"), hwButton, "host", args); !errors.Is(err, ErrNotApplied) {
		t.Fatal("duplicate key permitted")
	}
}
func TestNativePowerButtonPressTimeSelection(t *testing.T) {
	for _, tc := range []struct {
		name, original string
		valid          bool
	}{
		{"earlier_shutdown", "[other]\npowerbutton=\"shutdown\"\n[powermode]\npowerbutton=\"ignore\"\n", false},
		{"earlier_reboot_no_powermode", "[other]\npowerbutton=\"reboot\"\n", false},
		{"later_shutdown", "[powermode]\npowerbutton=\"reboot\"\n[other]\npowerbutton=\"shutdown\"\n", true},
		{"unquoted_then_empty", "[other]\npowerbutton=old\npowerbutton=\"\"\n", true},
		{"binary_configuration", "[other]\nk=\x00\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPowerFixture(t)
			f.put(dynamixPowerConfig, tc.original)
			n := NativeHardware{root: f.root}
			in := map[string]any{"behavior": "ignore"}
			_, planErr := n.PowerVersion(t.Context(), hwButton, "host", in)
			evidence, applyErr := n.UpdatePower(powerGrant(t, hwButton, "host"), hwButton, "host", in)
			if !tc.valid {
				if !errors.Is(planErr, ErrNotApplied) || !errors.Is(applyErr, ErrNotApplied) || evidence != nil || f.get(dynamixPowerConfig) != tc.original {
					t.Fatal("conflicting effective behavior accepted or file modified")
				}
				return
			}
			if planErr != nil || applyErr != nil || evidence["saved"] != "ignore" {
				t.Fatalf("effective setting was not saved: %v, %v", planErr, applyErr)
			}
		})
	}
}

func TestNativePowerGovernor(t *testing.T) {
	f := newPowerFixture(t)
	f.put(dynamixPowerConfig, "[display]\nlang=en\n")
	args := map[string]any{"governor": "powersave"}
	n := NativeHardware{root: f.root}
	if _, err := n.PowerVersion(t.Context(), hwGovernor, "host", args); !errors.Is(err, ErrNotApplied) {
		t.Fatal("unavailable CPU advertised")
	}
	paths := []string{}
	for i := 0; i < 2; i++ {
		p := "/sys/devices/system/cpu/cpu" + strconv.Itoa(i) + "/cpufreq/"
		f.put(p+"scaling_governor", "performance")
		f.put(p+"scaling_available_governors", "performance powersave")
		paths = append(paths, p+"scaling_governor")
	}
	applyBoth := false
	n.tool = func(_ context.Context, cmd string, a ...string) (string, error) {
		if cmd != "/usr/local/emhttp/webGui/scripts/powermode" || !slices.Equal(a, []string{"powersave"}) {
			t.Fatal("unexpected tool")
		}
		f.put(paths[0], "powersave")
		if applyBoth {
			f.put(paths[1], "powersave")
		}
		return "", nil
	}
	ctx := powerGrant(t, hwGovernor, "host")
	if _, err := n.UpdatePower(ctx, hwGovernor, "host", args); err == nil || errors.Is(err, ErrNotApplied) {
		t.Fatal("partial governor write reported as success or safe to retry")
	}
	applyBoth = true
	out, err := n.UpdatePower(ctx, hwGovernor, "host", args)
	if err != nil || len(out["live"].(map[string]string)) != 2 {
		t.Fatalf("%v %v", out, err)
	}
}
func TestNativePowerIsolation(t *testing.T) {
	for _, loader := range []string{"syslinux", "grub"} {
		t.Run(loader, func(t *testing.T) {
			f := newPowerFixture(t)
			n := NativeHardware{root: f.root}
			f.put("/proc/cmdline", "BOOT_IMAGE=/bzimage initrd=/bzroot")
			f.put("/var/local/emhttp/var.ini", "safeMode=\"no\"\n")
			f.put("/sys/devices/system/cpu/isolated", "\n")
			name := "/boot/syslinux/syslinux.cfg"
			cfg := "label Unraid OS\n  kernel /bzimage\n  append initrd=/bzroot\nlabel Unraid OS Safe Mode\n  kernel /bzimage\n  append unraidsafemode initrd=/bzroot\n"
			if loader == "grub" {
				name = "/boot/grub/grub.cfg"
				cfg = "menuentry 'Unraid OS' {\n  linux /bzimage mode=foo\n  initrd /bzroot\n}\nmenuentry 'Unraid OS (Safe Mode)' {\n  linux /bzimage unraidsafemode\n}\n"
			}
			f.put(name, cfg)
			if err := os.Chmod(filepath.Join(f.root, name), 0644); err != nil {
				t.Fatal(err)
			}
			ctx := powerGrant(t, hwIsolation, "host")
			for _, bad := range []string{"0-3", "3,3", "4", "1;cmd", "3-1"} {
				if _, err := n.UpdatePower(ctx, hwIsolation, "host", map[string]any{"cpus": bad}); !errors.Is(err, ErrNotApplied) {
					t.Fatalf("accepted invalid CPU set %q", bad)
				}
			}
			r, err := n.UpdatePower(ctx, hwIsolation, "host", map[string]any{"cpus": "2,1"})
			if err != nil || r["requested"] != "1-2" || r["live"] != "" || r["reboot_required"] != true || r["boot_id"] != powerBootID {
				t.Fatalf("invalid pending evidence %v %v", r, err)
			}
			if st, err := os.Stat(filepath.Join(f.root, name)); err != nil || st.Mode().Perm() != 0644 {
				t.Fatal("boot configuration permissions changed")
			}
			if s := f.get(name); strings.Count(s, "isolcpus=") != 1 || !strings.Contains(s, " isolcpus=1-2") {
				t.Fatal("unexpected boot policy", s)
			}
			f.put("/proc/cmdline", "BOOT_IMAGE=/bzimage isolcpus=1-2")
			if _, done, err := n.VerifyIsolationBoot(ctx, powerBootID, "1-2"); err != nil || done {
				t.Fatal("confirmed same boot")
			}
			f.put("/proc/sys/kernel/random/boot_id", "4396c522-4992-4d7c-87bf-4fe1246de3d0")
			if _, done, err := n.VerifyIsolationBoot(ctx, powerBootID, "1-2"); err != nil || done {
				t.Fatal("confirmed kernel command line without effective isolation")
			}
			f.put("/sys/devices/system/cpu/isolated", "1-2")
			if _, done, err := n.VerifyIsolationBoot(ctx, powerBootID, "1-2"); err != nil || !done {
				t.Fatal("did not observe later boot", err)
			}
			f.put("/proc/cmdline", "BOOT_IMAGE=/bzimage isolcpus=1")
			if _, done, err := n.VerifyIsolationBoot(ctx, powerBootID, "1-2"); err != nil || done {
				t.Fatal("accepted conflicting running isolation")
			}
			f.put("/var/local/emhttp/var.ini", "safeMode=\"yes\"")
			if _, err := n.UpdatePower(ctx, hwIsolation, "host", map[string]any{"cpus": ""}); !errors.Is(err, ErrNotApplied) {
				t.Fatal("modified safe-mode boot")
			}
		})
	}
}
func TestNativePowerUPS(t *testing.T) {
	f := newPowerFixture(t)
	defaults := "SERVICE=\"disable\"\nUPSCABLE=\"usb\"\nCUSTOMUPSCABLE=\"\"\nUPSTYPE=\"usb\"\nDEVICE=\"\"\nOVERRIDE_UPS_CAPACITY=\"\"\nBATTERYLEVEL=\"10\"\nMINUTES=\"10\"\nTIMEOUT=\"0\"\nKILLUPS=\"no\"\n"
	f.put(upsDir+"/default.cfg", defaults)
	f.put("/boot/config/plugins/.fixture", "")
	f.put("/etc/rc.d/rc.6", "exec /sbin/poweroff")
	runtime := "NISIP 0.0.0.0\nUPSTYPE usb\nUPSCABLE usb\nBATTERYLEVEL 10\nMINUTES 10\nTIMEOUT 0\nDEVICE\n"
	f.put(upsRuntime, runtime)
	args := map[string]any{"service": "enable", "minutes": "5"}
	ctx := powerGrant(t, hwUPSConfig, "host")
	present := true
	reads, calls := 0, 0
	n := NativeHardware{root: f.root, tool: func(_ context.Context, cmd string, a ...string) (string, error) {
		switch cmd {
		case "/usr/bin/php":
			calls++
			var values map[string]string
			if len(a) != 6 || a[3] != upsApplyPHP || json.Unmarshal([]byte(a[5]), &values) != nil || values["MINUTES"] != "5" || values["SERVICE"] != "enable" {
				t.Fatal("unexpected native UPS request")
			}
			f.put(upsRuntime, strings.Replace(runtime, "MINUTES 10", "MINUTES 5", 1))
			f.put("/var/run/apcupsd.pid", "42")
			f.put("/proc/42/comm", "apcupsd")
			return "", nil
		case "/sbin/apcaccess":
			if !slices.Equal(a, []string{"status"}) {
				t.Fatal("unexpected arguments")
			}
			reads++
			if reads == 1 {
				return "", errors.New("fixture NIS socket is starting")
			}
			if reads == 2 || !present {
				return "STATUS   : COMMLOST", nil
			}
			return "STATUS   : ONLINE", nil
		default:
			t.Fatal("unexpected command", cmd)
			return "", nil
		}
	}}
	if _, err := n.PowerVersion(ctx, hwUPSConfig, "host", map[string]any{"battery_level": "101"}); !errors.Is(err, ErrNotApplied) {
		t.Fatal("invalid threshold accepted")
	}
	if _, err := n.UpdatePower(ctx, hwUPSConfig, "host", map[string]any{"type": "net", "device": "host;command"}); !errors.Is(err, ErrNotApplied) {
		t.Fatal("invalid device accepted")
	}
	out, err := n.UpdatePower(ctx, hwUPSConfig, "host", args)
	if err != nil || out["ups_status"] != "ONLINE" || out["running"] != true || reads != 3 || calls != 1 {
		t.Fatalf("UPS read-back: %v %v", out, err)
	}
	if _, err := n.UpdatePower(ctx, hwUPSConfig, "host", args); err != nil || calls != 1 {
		t.Fatal("healthy unchanged UPS service restarted", calls, err)
	}
	present = false
	deadline, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	if _, err := n.UpdatePower(deadline, hwUPSConfig, "host", args); !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrNotApplied) {
		t.Fatal("disconnected UPS reported success or no side effect")
	}
	f.put("/proc/42/comm", "other")
	if _, err := n.UpdatePower(ctx, hwUPSConfig, "host", args); !errors.Is(err, ErrNotApplied) || calls != 2 {
		t.Fatal("stale PID dispatched", calls)
	}
}
func TestAPCExitedDaemonWithoutPIDFile(t *testing.T) {
	f := newPowerFixture(t)
	n := NativeHardware{root: f.root}
	f.put("/proc/42/comm", "apcupsd")
	f.put("/proc/42/stat", "42 (apcupsd) Z 1 1 1")
	if pid, err := n.apcProcess(); err != nil || pid != "" {
		t.Fatalf("stopped daemon still considered active: %q, %v", pid, err)
	}
	f.put("/proc/42/stat", "42 (apcupsd) S 1 1 1")
	if _, err := n.apcProcess(); err == nil {
		t.Fatal("running daemon without PID file reported as stopped")
	}
}

func TestNativePowerContainerPin(t *testing.T) {
	id := strings.Repeat("a", 64)
	f := newPowerFixture(t)
	cfg := pinTemplateDir + "/example.xml"
	f.put(cfg, "<Container><Name>example</Name><Config Key='keep'/></Container>")
	actual := "0"
	calls := 0
	ack := true
	n := NativeHardware{root: f.root, tool: func(_ context.Context, cmd string, a ...string) (string, error) {
		if cmd != "/usr/bin/docker" || len(a) < 4 || !slices.Equal(a[:3], []string{"--host", "unix:///var/run/docker.sock", "container"}) {
			t.Fatal("unexpected docker tool")
		}
		switch a[3] {
		case "inspect":
			if !slices.Equal(a[4:], []string{"--format", dockerPinFormat, id}) {
				t.Fatal("inspect wrong container")
			}
			return id + "|/example|" + actual, nil
		case "update":
			calls++
			if !slices.Equal(a[4:], []string{"--cpuset-cpus", "1-2", id}) {
				t.Fatal("changed wrong container")
			}
			if ack {
				actual = "1-2"
			}
			return id, nil
		default:
			t.Fatal("unexpected command")
			return "", nil
		}
	}}
	args := map[string]any{"cpus": "2,1"}
	ctx := powerGrant(t, hwPin, id)
	if _, err := n.UpdatePower(powerGrant(t, hwPin, "host"), hwPin, id, args); err == nil || calls != 0 {
		t.Fatal("wrong scope accepted")
	}
	out, err := n.UpdatePower(ctx, hwPin, id, args)
	if err != nil || out["live"] != "1-2" || out["template_managed"] != true {
		t.Fatalf("pinning: %v %v", out, err)
	}
	if data := f.get(cfg); !strings.Contains(data, "<CPUset>1-2</CPUset>") || !strings.Contains(data, "<Config Key='keep'/>") {
		t.Fatal("wrong saved template", data)
	}
	_, err = n.UpdatePower(ctx, hwPin, id, args)
	if err != nil || calls != 1 {
		t.Fatal("replayed mutation")
	}
	actual = "0"
	ack = false
	if _, err = n.UpdatePower(ctx, hwPin, id, args); err == nil || errors.Is(err, ErrNotApplied) {
		t.Fatal("unverified live binding accepted")
	}
}
func TestNativePowerVMPin(t *testing.T) {
	id := "9b043d07-1ec6-4784-adca-9bfe1647b092"
	target := "vm:" + id
	f := newPowerFixture(t)
	f.put("/var/tmp/.fixture", "")
	initial := "<domain><uuid>" + id + "</uuid><vcpu placement='static'>2</vcpu><cpu><topology sockets='1' cores='2' threads='1'/></cpu><cputune><emulatorpin cpuset='0'/><vcpupin vcpu='0' cpuset='0'/></cputune><metadata><extra foo='v'/></metadata></domain>"
	saved, live := initial, initial
	state := "running"
	pinned := map[string]string{}
	n := NativeHardware{root: f.root, tool: func(_ context.Context, cmd string, a ...string) (string, error) {
		if cmd != virsh {
			t.Fatal("unexpected command")
		}
		switch a[0] {
		case "domstate":
			if a[1] != id {
				t.Fatal("wrong UUID")
			}
			return state, nil
		case "dumpxml":
			if a[1] != id {
				t.Fatal("wrong UUID")
			}
			if len(a) == 3 && a[2] == "--inactive" {
				return saved, nil
			}
			return live, nil
		case "define":
			b, err := os.ReadFile(a[1])
			if err == nil {
				saved = string(b)
			}
			return "", err
		case "vcpupin":
			if a[1] != id || a[4] != "--live" {
				t.Fatal("wrong live target")
			}
			pinned[a[2]] = a[3]
			if len(pinned) == 2 {
				live = saved
			}
			return "", nil
		default:
			t.Fatal("unexpected virsh verb")
			return "", nil
		}
	}}
	args := map[string]any{"cpus": "2,3"}
	ctx := powerGrant(t, hwPin, target)
	if _, err := n.UpdatePower(powerGrant(t, hwPin, "host"), hwPin, target, args); err == nil {
		t.Fatal("wrong scope accepted")
	}
	if _, err := n.PowerVersion(ctx, hwPin, target, map[string]any{"cpus": "0"}); !errors.Is(err, ErrNotApplied) {
		t.Fatal("running VM resized")
	}
	out, err := n.UpdatePower(ctx, hwPin, target, args)
	if err != nil || out["live"] != "2-3" || pinned["0"] != "2" || pinned["1"] != "3" || !strings.Contains(saved, "<emulatorpin cpuset='0'/>") || !strings.Contains(saved, "<extra foo='v'/>") {
		t.Fatalf("VM CPU binding %#v %v", out, err)
	}
	state = "shut off"
	out, err = n.UpdatePower(ctx, hwPin, target, map[string]any{"cpus": "3"})
	if err != nil || out["vcpus"] != 1 || out["live"] != nil {
		t.Fatalf("stopped VM %#v %v", out, err)
	}
	saved = strings.Replace(saved, id, "wrong-uuid", 1)
	if _, err = n.PowerVersion(ctx, hwPin, target, args); !errors.Is(err, ErrNotApplied) {
		t.Fatal("mismatched guest accepted")
	}
}

func TestNativePowerFirstSaveAndParentSymlinks(t *testing.T) {
	f := newPowerFixture(t)
	n := NativeHardware{root: f.root}
	ctx := powerGrant(t, hwButton, "host")
	args := map[string]any{"behavior": "ignore"}
	if _, err := n.PowerVersion(ctx, hwButton, "host", args); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(f.root, "boot")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("preflight created directories")
	}
	if _, err := n.UpdatePower(ctx, hwButton, "host", args); err != nil {
		t.Fatal(err)
	}
	if val := parseINI(f.get(dynamixPowerConfig))["powermode"]["powerbutton"]; val != "ignore" {
		t.Fatal("first save missing", val)
	}
	for _, dangling := range []bool{false, true} {
		nf := newPowerFixture(t)
		native := NativeHardware{root: nf.root}
		redirection := filepath.Join(nf.root, "other")
		if !dangling {
			if err := os.Mkdir(redirection, 0700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Symlink(redirection, filepath.Join(nf.root, "boot")); err != nil {
			t.Fatal(err)
		}
		if _, err := native.UpdatePower(ctx, hwButton, "host", args); !errors.Is(err, ErrNotApplied) {
			t.Fatal("accepted symlink in missing parent chain", err)
		}
		if _, err := os.Stat(filepath.Join(redirection, "config")); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("wrote through ancestor symlink")
		}
	}
}
