package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

const unlicensedRegistration = "regCheck=ENOKEYFILE\nregFILE=\"\"\nflashGUID=test-guid\n"
const activeRegistration = "flashGUID=test-guid\nregCheck=\"\"\nregTy=Pro\nregFILE=/boot/config/Pro.key\n"
const registrationVarsFile = "/var/local/emhttp/var.ini"

func newRegistrationFixture(t *testing.T) *NativeIdentity {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	n := &NativeIdentity{root: root}
	writeRegistrationFixture(t, n, "/proc/sys/kernel/random/boot_id", "fixture-boot")
	writeRegistrationFixture(t, n, registrationVarsFile, unlicensedRegistration)
	if err := os.MkdirAll(n.path("/boot/config"), 0700); err != nil {
		t.Fatal(err)
	}
	return n
}

func writeRegistrationFixture(t *testing.T, n *NativeIdentity, path, value string) {
	t.Helper()
	path = n.path(path)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(value), 0600); err != nil {
		t.Fatal(err)
	}
}

func registrationInput(t *testing.T, name, contents string) string {
	t.Helper()
	b, err := json.Marshal(registrationKey{Name: name, Contents: []byte(contents)})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestRegistrationPreflightRecognizesNativeMissingKeyStates(t *testing.T) {
	n := newRegistrationFixture(t)
	for _, code := range []string{"ENOKEYFILE", "ENOKEYFILE1", "ENOKEYFILE2", "ENOFLASH", "EGUID1", "EBLACKLISTED", ""} {
		writeRegistrationFixture(t, n, registrationVarsFile, strings.Replace(unlicensedRegistration, "ENOKEYFILE", code, 1))
		_, err := n.RegistrationVersion(t.Context())
		if (err == nil) != strings.HasPrefix(code, "ENOKEYFILE") {
			t.Fatalf("unexpected first-install preflight for %q", code)
		}
	}
}

func TestRegistrationIsBoundToNewVerifiedKey(t *testing.T) {
	n := newRegistrationFixture(t)
	const data = "synthetic license fixture"
	input := registrationInput(t, "Pro.key", data)
	ctx := WithGrant(t.Context(), registrationAction, []string{"host"})
	for _, bad := range []string{`{"name":"../go","contents":"YQ=="}`, `{"name":"RegEdt32","contents":"YQ=="}`, `{"name":"Pro.key","contents":"!"}`} {
		if _, err := n.InstallRegistrationKey(ctx, bad); !errors.Is(err, ErrNotApplied) {
			t.Fatal("invalid payload accepted")
		}
	}
	noRefresh := func(context.Context, string, ...string) (string, error) {
		t.Fatal("unexpected native refresh")
		return "", nil
	}
	if _, err := n.installRegistration(t.Context(), input, noRefresh); err == nil {
		t.Fatal("unauthorized install accepted")
	}
	var ran bool
	ref, err := n.installRegistration(ctx, input, func(_ context.Context, path string, args ...string) (string, error) {
		ran = true
		if path != emcmd || len(args) != 1 || args[0] != "checkRegistration=Apply" {
			t.Fatal("incorrect native refresh")
		}
		onDisk, err := os.ReadFile(n.path("/boot/config/Pro.key"))
		if err != nil || string(onDisk) != data {
			t.Fatal("native key not staged correctly")
		}
		writeRegistrationFixture(t, n, registrationVarsFile, activeRegistration)
		return "", nil
	})
	if err != nil || !ran || ref.Ref != "Pro" || strings.Contains(ref.Ref, data) {
		t.Fatalf("wrong public registration outcome %v", err)
	}
	if _, err = n.RegistrationVersion(ctx); err != nil {
		t.Fatal("valid existing registration could not be bound")
	}
	if r, e := n.installRegistration(ctx, input, noRefresh); e != nil || r.Ref != "Pro" {
		t.Fatal("identical native registration not recognized")
	}
	for _, name := range []string{"Pro.key", "Lifetime.key"} {
		if _, err := n.installRegistration(ctx, registrationInput(t, name, "replacement fixture"), noRefresh); !errors.Is(err, ErrNotApplied) {
			t.Fatal("active key replacement accepted")
		}
		old, err := os.ReadFile(n.path("/boot/config/Pro.key"))
		if err != nil || string(old) != data {
			t.Fatal("active key modified")
		}
		entries, err := os.ReadDir(n.path("/boot/config"))
		if err != nil || len(entries) != 1 || entries[0].Name() != "Pro.key" {
			t.Fatal("replacement left an additional file on disk")
		}
	}
	writeRegistrationFixture(t, n, "/boot/config/other.KEY", "second file")
	if _, err := n.RegistrationVersion(ctx); err == nil {
		t.Fatal("ambiguous active registration was bound")
	}
	if _, err := n.installRegistration(ctx, input, noRefresh); !errors.Is(err, ErrNotApplied) {
		t.Fatal("duplicate case-insensitive key extension allowed a successful no-op")
	}
}

func TestRegistrationRejectsUncorrelatedRefresh(t *testing.T) {
	for _, tt := range []struct{ name, vars, path, value string }{
		{"stale", unlicensedRegistration, "", ""},
		{"wrong file", strings.ReplaceAll(activeRegistration, "Pro.key", "Plus.key"), "", ""},
		{"wrong tier", strings.Replace(activeRegistration, "regTy=Pro", "regTy=Plus", 1), "", ""},
		{"wrong boot medium", strings.Replace(activeRegistration, "test-guid", "another", 1), "", ""},
		{"restarted", activeRegistration, "/proc/sys/kernel/random/boot_id", "another-boot"},
		{"changed contents", activeRegistration, "/boot/config/Pro.key", "changed"},
		{"additional file", activeRegistration, "/boot/config/Legacy.KEY", "other fixture"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			n := newRegistrationFixture(t)
			ctx, cancel := context.WithCancel(WithGrant(t.Context(), registrationAction, []string{"host"}))
			defer cancel()
			var ran bool
			ref, err := n.installRegistration(ctx, registrationInput(t, "Pro.key", "candidate"), func(context.Context, string, ...string) (string, error) {
				ran = true
				writeRegistrationFixture(t, n, registrationVarsFile, tt.vars)
				if tt.path != "" {
					writeRegistrationFixture(t, n, tt.path, tt.value)
				}
				// Let the first observation run, then stop polling the fixture.
				time.AfterFunc(20*time.Millisecond, cancel)
				return "", nil
			})
			if !ran || err == nil || errors.Is(err, ErrNotApplied) || ref.Ref != "" {
				t.Fatal("partially applied install was reported with a definitive outcome")
			}
		})
	}
}

func TestRegistrationSerializesPublishers(t *testing.T) {
	n := newRegistrationFixture(t)
	f, err := os.Open(n.path("/boot/config"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	ctx := WithGrant(t.Context(), registrationAction, []string{"host"})
	if _, err = n.InstallRegistrationKey(ctx, registrationInput(t, "Pro.key", "candidate")); !errors.Is(err, ErrNotApplied) {
		t.Fatal("write proceeded while another installer held the lock")
	}
	entries, err := os.ReadDir(n.path("/boot/config"))
	if err != nil || len(entries) != 0 {
		t.Fatal("concurrent installation changed the boot directory")
	}
}

func TestRegistrationFakePreservesOnlyActiveFile(t *testing.T) {
	a, state := NewFake()
	ctx := WithGrant(t.Context(), registrationAction, []string{"host"})
	input := registrationInput(t, "Pro.key", "initial fixture")
	if _, err := a.Identity.InstallRegistrationKey(ctx, input); err != nil {
		t.Fatal(err)
	}
	before := state.Versions["registration"]
	for _, name := range []string{"Pro.key", "Lifetime.key"} {
		if _, err := a.Identity.InstallRegistrationKey(ctx, registrationInput(t, name, "other fixture")); !errors.Is(err, ErrNotApplied) {
			t.Fatal("fake allowed an active license replacement")
		}
	}
	if len(state.identity.licenseFiles) != 1 || state.Versions["registration"] != before {
		t.Fatal("fake changed the original registration")
	}
	if _, err := a.Identity.InstallRegistrationKey(ctx, input); err != nil {
		t.Fatal("fake rejected unchanged registration")
	}
}

// TestRegistrationKeyPermissions pins P1#11: the license private key must be
// published owner-only. A mount that answers chmod but stores 0666 (FAT /boot)
// must fail closed before the rename, leaving no key in /boot/config.
func TestRegistrationKeyPermissions(t *testing.T) {
	n := newRegistrationFixture(t)
	ctx := WithGrant(t.Context(), registrationAction, []string{"host"})
	input := registrationInput(t, "Pro.key", "synthetic license fixture")
	noRefresh := func(context.Context, string, ...string) (string, error) {
		t.Fatal("unexpected native refresh")
		return "", nil
	}
	root, err := os.OpenRoot(n.path("/boot/config"))
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	// Control: a normal 0600 stage passes the private-key check.
	stage := ".registration-fixture"
	f, err := root.OpenFile(stage, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("fixture"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := requirePrivateKey(root, stage); err != nil {
		t.Fatalf("owner-only stage rejected: %v", err)
	}
	if err := root.Remove(stage); err != nil {
		t.Fatal(err)
	}

	// FAT emulation: chmod succeeds but the inode stays world-readable.
	prev := privateKeyPermissions
	privateKeyPermissions = func(root *os.Root, name string) error {
		return root.Chmod(name, 0666)
	}
	t.Cleanup(func() { privateKeyPermissions = prev })

	_, err = n.installRegistration(ctx, input, noRefresh)
	if !errors.Is(err, ErrNotApplied) || !strings.Contains(err.Error(), "permissions") {
		t.Fatalf("non-private license key accepted: %v", err)
	}
	entries, readErr := os.ReadDir(n.path("/boot/config"))
	if readErr != nil || len(entries) != 0 {
		t.Fatalf("license key left behind: %v %v", entries, readErr)
	}
}
