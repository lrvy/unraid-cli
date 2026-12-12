package adapters

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/lrvy/unraid-cli/internal/disk"
)

const ruleMAC0 = "02:00:00:00:00:10"
const ruleMAC1 = "02:00:00:00:00:11"
const ruleBoot = "01234567-89ab-4cde-8123-456789abcdef"

func ruleFile(t *testing.T, n NativeNetwork, path, data string) {
	t.Helper()
	dst := n.path(path)
	if err := os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}
func rulesFixture(t *testing.T) (NativeNetwork, string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	n := NativeNetwork{root: root, run: func(_ context.Context, path string, args ...string) (string, error) {
		t.Fatalf("unexpected native call %s %v", path, args)
		return "", nil
	}}
	cfg := "# NIC one\r\n" + `SUBSYSTEM=="net", ACTION=="add", DRIVERS=="?*", ATTR{address}=="` + ruleMAC0 + `", ATTR{dev_id}=="0x0", ATTR{type}=="1", KERNEL=="eth*", NAME="eth0"` + "\r\n\r\n" +
		"# NIC two\r\n" + `SUBSYSTEM=="net", ACTION=="add", DRIVERS=="?*", ATTR{address}=="` + ruleMAC1 + `", ATTR{dev_id}=="0x0", ATTR{type}=="1", KERNEL=="eth*", NAME="eth1"` + "\r\n" +
		`SUBSYSTEM=="net", ATTR{address}=="02:00:00:00:00:1a", NAME="wlan0"` + "\r\n"
	ruleFile(t, n, networkRulesConfig, cfg)
	ruleFile(t, n, "/proc/sys/kernel/random/boot_id", ruleBoot+"\n")
	if err := os.Mkdir(n.path("/tmp"), 0700); err != nil {
		t.Fatal(err)
	}
	for name, mac := range map[string]string{"eth0": ruleMAC0, "eth1": ruleMAC1} {
		base := "/sys/class/net/" + name
		ruleFile(t, n, base+"/addr_assign_type", "0\n")
		ruleFile(t, n, base+"/address", mac+"\n")
		if err := os.Mkdir(n.path(base+"/device"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	return n, cfg
}

func TestNativeNetworkRulesSavedThenRebootReadback(t *testing.T) {
	n, cfg := rulesFixture(t)
	ctx := WithGrant(t.Context(), "network.interface_rules.update", []string{"host"})
	version, err := n.RuleVersion(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ref, err := n.UpdateRules(ctx, []string{"eth1", "eth0"}, []string{ruleMAC0, ruleMAC1})
	if err != nil {
		t.Fatal(err)
	}
	want := strings.NewReplacer(`NAME="eth0"`, `NAME="eth1"`, `NAME="eth1"`, `NAME="eth0"`).Replace(cfg)
	got, err := os.ReadFile(n.path(networkRulesConfig))
	if err != nil || string(got) != want || disk.Hash(got) != ref.Ref {
		t.Fatalf("saved rule content mismatch, err=%v", err)
	}
	now, err := n.RuleVersion(ctx)
	if err != nil || now == version {
		t.Fatal("rule version did not advance")
	}
	s, err := n.NetworkRuleStatus(ctx)
	if err != nil || s.Values["reboot_required"] != "true" || s.Values["running.eth0"] != ruleMAC0 || s.Values["saved.eth0"] != ruleMAC1 || s.Values["boot_id"] != ruleBoot {
		t.Fatalf("before reboot: %+v err=%v", s, err)
	}
	// Simulate the kernel boot generation, /tmp and sysfs changing together.
	if err := os.Remove(n.path(networkRulesMarker)); err != nil {
		t.Fatal(err)
	}
	ruleFile(t, n, "/proc/sys/kernel/random/boot_id", "11234567-89ab-4cde-8123-456789abcdef")
	ruleFile(t, n, "/sys/class/net/eth0/address", ruleMAC1)
	ruleFile(t, n, "/sys/class/net/eth1/address", ruleMAC0)
	s, err = n.NetworkRuleStatus(ctx)
	if err != nil || s.Values["reboot_required"] != "false" || s.Values["running.eth0"] != ruleMAC1 || s.Values["boot_id"] == ruleBoot {
		t.Fatalf("after reboot: %+v err=%v", s, err)
	}
}

func TestNativeNetworkRulesRejectInvalid(t *testing.T) {
	for _, tc := range []struct {
		name        string
		names, macs []string
		target      string
	}{
		{"scope", []string{"eth0", "eth1"}, []string{ruleMAC1, ruleMAC0}, "interface:eth0"},
		{"partial", []string{"eth0"}, []string{ruleMAC1}, "host"},
		{"length", []string{"eth0", "eth1"}, []string{ruleMAC1}, "host"},
		{"duplicate MAC", []string{"eth0", "eth1"}, []string{ruleMAC1, ruleMAC1}, "host"},
		{"duplicate name", []string{"eth0", "eth0"}, []string{ruleMAC1, ruleMAC0}, "host"},
		{"unknown address", []string{"eth0", "eth1"}, []string{"02:00:00:00:00:42", ruleMAC0}, "host"},
		{"unknown name", []string{"wlan0", "eth1"}, []string{ruleMAC1, ruleMAC0}, "host"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, cfg := rulesFixture(t)
			ctx := WithGrant(t.Context(), "network.interface_rules.update", []string{tc.target})
			if _, err := n.UpdateRules(ctx, tc.names, tc.macs); err == nil {
				t.Fatal("unexpected success")
			}
			got, _ := os.ReadFile(n.path(networkRulesConfig))
			if string(got) != cfg {
				t.Fatal("rules changed")
			}
			if _, err := os.Lstat(n.path(networkRulesMarker)); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("unexpected marker")
			}
		})
	}
}

func TestNativeNetworkRulesUsePermanentHardwareMAC(t *testing.T) {
	n, _ := rulesFixture(t)
	ruleFile(t, n, "/sys/class/net/eth0/addr_assign_type", "3")
	ruleFile(t, n, "/sys/class/net/eth0/address", ruleMAC1)
	n.run = func(_ context.Context, path string, args ...string) (string, error) {
		if path != "/usr/sbin/ethtool" || !slices.Equal(args, []string{"-P", "eth0"}) {
			t.Fatalf("unexpected tool %s %v", path, args)
		}
		return "Permanent address: " + ruleMAC0, nil
	}
	s, err := n.NetworkRuleStatus(t.Context())
	if err != nil || s.Values["running.eth0"] != ruleMAC0 {
		t.Fatalf("permanent hardware MAC %+v %v", s, err)
	}
}

func TestNativeNetworkRulesRejectUnsafeMarkerAndAmbiguousRules(t *testing.T) {
	n, cfg := rulesFixture(t)
	ctx := WithGrant(t.Context(), "network.interface_rules.update", []string{"host"})
	if err := os.Symlink(n.path(networkRulesConfig), n.path(networkRulesMarker)); err != nil {
		t.Fatal(err)
	}
	if _, err := n.UpdateRules(ctx, []string{"eth0", "eth1"}, []string{ruleMAC1, ruleMAC0}); !errors.Is(err, ErrNotApplied) {
		t.Fatalf("unsafe marker: %v", err)
	}
	got, _ := os.ReadFile(n.path(networkRulesConfig))
	if string(got) != cfg {
		t.Fatal("unsafe marker caused write")
	}
	bad := strings.Replace(cfg, `NAME="eth0"`, `NAME="eth0", NAME="eth1"`, 1)
	if _, err := ethernetRules([]byte(bad)); err == nil {
		t.Fatal("ambiguous name attribute accepted")
	}
	if _, err := ethernetRules([]byte(strings.Replace(cfg, ruleMAC0, ruleMAC1, 1))); err == nil {
		t.Fatal("duplicate rule MAC accepted")
	}
}

func TestNativeNetworkRulesLocalRecovery(t *testing.T) {
	n, cfg := rulesFixture(t)
	path := n.path(networkRulesConfig)
	oldVersion, err := n.RuleVersion(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() == 0 {
		if err := os.Chown(path, 65534, 65534); err != nil {
			t.Fatal(err)
		}
	} else if groups, e := os.Getgroups(); e == nil {
		for _, g := range groups {
			if g != os.Getegid() && os.Chown(path, -1, g) == nil {
				break
			}
		}
	}
	if err := os.Chmod(path, 0640); err != nil {
		t.Fatal(err)
	}
	newVersion, err := n.RuleVersion(t.Context())
	if err != nil || newVersion == oldVersion {
		t.Fatal("native file metadata omitted from preflight")
	}
	original, err := readRulesFile(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := WithGrant(t.Context(), "network.interface_rules.update", []string{"host"})
	ref, err := n.UpdateRules(ctx, []string{"eth1", "eth0"}, []string{ruleMAC0, ruleMAC1})
	if err != nil {
		t.Fatal(err)
	}
	updated, err := readRulesFile(path)
	if err != nil || updated.Hash != ref.Ref || updated.Mode != 0640 || updated.UID != original.UID || updated.GID != original.GID {
		t.Fatalf("saved mode or owner changed: mode %v, err %v", updated.Mode, err)
	}
	// A console can restore the boot file even if udev assigned other names
	// and the Agent cannot contact the original client after restart.
	os.Remove(n.path(networkRulesMarker))
	if err := os.RemoveAll(n.path("/sys/class/net")); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		ref, err = n.RecoverInterfaceRules()
		if err != nil || ref.Ref != disk.Hash([]byte(cfg)) {
			t.Fatalf("restore: %+v, %v", ref, err)
		}
		got, err := readRulesFile(path)
		if err != nil || !original.matches(got) {
			t.Fatal("original bytes and ownership were not recovered")
		}
		if st, err := os.Stat(n.path(networkRulesMarker)); err != nil || !st.Mode().IsRegular() {
			t.Fatal("native pending marker missing")
		}
	}
}

func TestNativeNetworkRulesRecoveryHonorsExternalChange(t *testing.T) {
	for _, kind := range []string{"content", "permissions", "symlink", "deleted"} {
		t.Run(kind, func(t *testing.T) {
			n, _ := rulesFixture(t)
			ctx := WithGrant(t.Context(), "network.interface_rules.update", []string{"host"})
			if _, err := n.UpdateRules(ctx, []string{"eth1", "eth0"}, []string{ruleMAC0, ruleMAC1}); err != nil {
				t.Fatal(err)
			}
			path := n.path(networkRulesConfig)
			switch kind {
			case "deleted":
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if _, err := n.RecoverInterfaceRules(); err == nil {
					t.Fatal("restored externally deleted rules")
				}
				if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("external deletion lost")
				}
				return
			case "content":
				ruleFile(t, n, networkRulesConfig, "external writer\n")
			case "permissions":
				if err := os.Chmod(path, 0644); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				if err := os.Rename(path, path+".admin"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(path+".admin", path); err != nil {
					t.Fatal(err)
				}
			}
			want, _ := os.ReadFile(path)
			metadata, _ := os.Lstat(path)
			if _, err := n.RecoverInterfaceRules(); err == nil {
				t.Fatal("overwrote independently modified rules")
			}
			got, err := os.ReadFile(path)
			st, e := os.Lstat(path)
			if err != nil || e != nil || string(got) != string(want) || !os.SameFile(metadata, st) || st.Mode() != metadata.Mode() {
				t.Fatal("external file changed")
			}
		})
	}
}

func TestNativeNetworkRulesInterruptedPublication(t *testing.T) {
	for _, phase := range []string{"apply", "restore"} {
		t.Run(phase, func(t *testing.T) {
			n, cfg := rulesFixture(t)
			ctx := WithGrant(t.Context(), "network.interface_rules.update", []string{"host"})
			path := n.path(networkRulesConfig)
			if phase == "apply" {
				source, err := readRulesFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if _, _, err = n.rulesCheckpoint(source, []byte("candidate")); err != nil {
					t.Fatal(err)
				}
			} else if _, err := n.UpdateRules(ctx, []string{"eth1", "eth0"}, []string{ruleMAC0, ruleMAC1}); err != nil {
				t.Fatal(err)
			}
			base := n.path(rulesRecoveryDir)
			id, err := os.ReadFile(filepath.Join(base, "latest"))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(base, string(id), phase+".new"), []byte("in-flight staged file"), 0600); err != nil {
				t.Fatal(err)
			}
			parked := filepath.Join(base, string(id), phase+".previous")
			if err = moveRulesExclusive(path, parked); err != nil {
				t.Fatal(err)
			}
			if _, err = n.RecoverInterfaceRules(); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(path)
			if err != nil || string(got) != cfg {
				t.Fatal("failed to restore after interrupted exclusive rename")
			}
		})
	}
}

func TestNativeNetworkRulesExclusivePublication(t *testing.T) {
	n, _ := rulesFixture(t)
	src, dst := n.path("/tmp/staged"), n.path(networkRulesConfig)
	if err := os.WriteFile(src, []byte("candidate"), 0600); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(dst)
	if err != nil {
		t.Fatal(err)
	}
	if err = moveRulesExclusive(src, dst); !errors.Is(err, os.ErrExist) {
		t.Fatalf("concurrent publication: %v", err)
	}
	got, err := os.Stat(dst)
	if err != nil || !os.SameFile(st, got) {
		t.Fatal("replaced concurrent destination")
	}
	lock, err := n.lockRules()
	if err != nil {
		t.Fatal(err)
	}
	defer lock()
	ctx := WithGrant(t.Context(), "network.interface_rules.update", []string{"host"})
	if _, err = n.UpdateRules(ctx, []string{"eth1", "eth0"}, []string{ruleMAC0, ruleMAC1}); !errors.Is(err, ErrNotApplied) {
		t.Fatalf("overlapping update: %v", err)
	}
	if _, err = n.RecoverInterfaceRules(); err == nil {
		t.Fatal("overlapping console recovery")
	}
}

func TestNativeNetworkRulesRejectedPublishKeepsPreviousCheckpoint(t *testing.T) {
	n, _ := rulesFixture(t)
	ctx := WithGrant(t.Context(), "network.interface_rules.update", []string{"host"})
	if _, err := n.UpdateRules(ctx, []string{"eth1", "eth0"}, []string{ruleMAC0, ruleMAC1}); err != nil {
		t.Fatal(err)
	}
	latest := filepath.Join(n.path(rulesRecoveryDir), "latest")
	prior, err := regular(latest)
	if err != nil {
		t.Fatal(err)
	}
	current, err := readRulesFile(n.path(networkRulesConfig))
	if err != nil {
		t.Fatal(err)
	}
	candidate := []byte("new settings")
	dir, rewind, err := n.rulesCheckpoint(current, candidate)
	if err != nil {
		t.Fatal(err)
	}
	ruleFile(t, n, networkRulesConfig, "external native update")
	if err := n.replaceRules(dir, "apply", current, candidate); !errors.Is(err, ErrNotApplied) {
		t.Fatalf("stale update: %v", err)
	}
	if err := rewind(); err != nil {
		t.Fatal(err)
	}
	got, err := regular(latest)
	if err != nil || string(got) != string(prior) {
		t.Fatal("lost previous valid console recovery")
	}
}
