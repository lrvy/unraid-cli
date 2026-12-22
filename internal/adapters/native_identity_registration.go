package adapters

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/lrvy/unraid-cli/internal/disk"
)

const registrationAction = "identity.registration.install_key"

// privateKeyPermissions is a test-only hook that wraps the owner-only check;
// tests use it to emulate a mount that reports 0666 after chmod. Nil in
// production.
var privateKeyPermissions func(dir *os.Root, name string) error

// requirePrivateKey verifies that a published license key is still regular,
// owner-only (0600) and owned by this process, using the directory root so the
// check cannot follow a replacement symlink. FAT /boot cannot store those
// permissions, so the install fails closed there (P1#11).
func requirePrivateKey(dir *os.Root, name string) error {
	if privateKeyPermissions != nil {
		if err := privateKeyPermissions(dir, name); err != nil {
			return err
		}
	}
	f, err := dir.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return errTarget
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return errTarget
	}
	meta, ok := info.Sys().(*syscall.Stat_t)
	if !ok || info.Mode().Perm()&0077 != 0 || int(meta.Uid) != os.Geteuid() {
		return errors.New("license key permissions are not owner-only")
	}
	return nil
}

type registrationKey struct {
	Name     string `json:"name"`
	Contents []byte `json:"contents"`
}

func parseRegistrationKey(secret string) (registrationKey, error) {
	var key registrationKey
	if len(secret) > 32<<10 || json.Unmarshal([]byte(secret), &key, json.RejectUnknownMembers(true)) != nil || len(key.Contents) == 0 || len(key.Contents) > 16<<10 {
		return registrationKey{}, errTarget
	}
	switch key.Name {
	case "Basic.key", "Plus.key", "Pro.key", "Starter.key", "Unleashed.key", "Lifetime.key", "Trial.key":
		return key, nil
	default:
		return registrationKey{}, errTarget
	}
}

func (n *NativeIdentity) registrationState() (map[string]string, error) {
	b, err := regular(n.path("/var/local/emhttp/var.ini"))
	if err != nil {
		return nil, errTarget
	}
	return parseINI(string(b))[""], nil
}

// The native boot configuration supports one license file. Refuse ambiguous
// or special files even if emhttp still reports a previously selected license.
func (n *NativeIdentity) bootRegistrationKey() (registrationKey, error) {
	dir := n.path("/boot/config")
	real, err := filepath.EvalSymlinks(dir)
	if err != nil || real != dir {
		return registrationKey{}, errTarget
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return registrationKey{}, errTarget
	}
	var name string
	for _, entry := range entries {
		if !strings.EqualFold(filepath.Ext(entry.Name()), ".key") {
			continue
		}
		if name != "" || !entry.Type().IsRegular() {
			return registrationKey{}, errTarget
		}
		name = entry.Name()
	}
	if name == "" {
		return registrationKey{}, nil
	}
	f, err := os.OpenFile(filepath.Join(dir, name), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return registrationKey{}, errTarget
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return registrationKey{}, errTarget
	}
	b, err := io.ReadAll(io.LimitReader(f, (16<<10)+1))
	if err != nil || len(b) == 0 || len(b) > 16<<10 {
		return registrationKey{}, errTarget
	}
	return registrationKey{Name: name, Contents: b}, nil
}

type registrationSnapshot struct {
	boot string
	vars map[string]string
	key  registrationKey
}

func (n *NativeIdentity) registrationSnapshot() (registrationSnapshot, error) {
	var snap registrationSnapshot
	boot, err := file(n.path("/proc/sys/kernel/random/boot_id"))
	if err != nil || boot == "" {
		return snap, errTarget
	}
	s, err := n.registrationState()
	if err != nil || s["flashGUID"] == "" {
		return snap, errTarget
	}
	key, err := n.bootRegistrationKey()
	if err != nil {
		return snap, err
	}
	check, ok := s["regCheck"]
	if !ok {
		return snap, errTarget
	}
	if key.Name == "" {
		if s["regFILE"] != "" || !slices.Contains([]string{"ENOKEYFILE", "ENOKEYFILE1", "ENOKEYFILE2"}, strings.ToUpper(check)) {
			return snap, errTarget
		}
	} else if check != "" || s["regFILE"] != "/boot/config/"+key.Name || s["regTy"] == "" {
		return snap, errTarget
	}
	return registrationSnapshot{boot: boot, vars: s, key: key}, nil
}

func (s registrationSnapshot) version() string {
	v := s.vars
	return hash(strings.Join([]string{
		s.boot, v["flashGUID"], v["regGUID"], v["regCheck"], v["regFILE"],
		v["regTy"], v["regTm"], v["regTm2"], v["regExp"],
		s.key.Name, disk.Hash(s.key.Contents),
	}, "\x00"))
}

func (n *NativeIdentity) RegistrationVersion(context.Context) (string, error) {
	snap, err := n.registrationSnapshot()
	if err != nil {
		return "", err
	}
	return snap.version(), nil
}

func (n *NativeIdentity) InstallRegistrationKey(ctx context.Context, secret string) (Reference, error) {
	return n.installRegistration(ctx, secret, nil)
}

func (n *NativeIdentity) installRegistration(ctx context.Context, secret string, tool nativeTool) (Reference, error) {
	if err := authorize(ctx, registrationAction, "host"); err != nil {
		return Reference{}, err
	}
	key, err := parseRegistrationKey(secret)
	if err != nil {
		return Reference{}, errors.Join(ErrNotApplied, err)
	}
	dir, err := os.OpenRoot(n.path("/boot/config"))
	if err != nil {
		return Reference{}, errors.Join(ErrNotApplied, errTarget)
	}
	defer dir.Close()
	parent, err := dir.Open(".")
	if err != nil {
		return Reference{}, errors.Join(ErrNotApplied, errTarget)
	}
	defer parent.Close()
	// Serialize Agent publishers across processes, including different target
	// filenames. The WebGUI does not share this lock, so recheck the directory.
	if err := syscall.Flock(int(parent.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return Reference{}, errors.Join(ErrNotApplied, errTarget)
	}
	before, err := n.registrationSnapshot()
	if err != nil || ctx.Err() != nil {
		return Reference{}, errors.Join(ErrNotApplied, errTarget)
	}
	if before.key.Name != "" {
		if ref, ok := before.readback(key); ok {
			return ref, nil
		}
		// The official manual install requires exactly one .key. Changing
		// filenames would retire the active license before native validation.
		return Reference{}, errors.Join(ErrNotApplied, errors.New("an active registration key already exists"))
	}
	stage := fileEndpoint{dir: dir, name: ".registration-" + disk.ID()}
	target := fileEndpoint{dir: dir, name: key.Name}
	f, err := dir.OpenFile(stage.name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return Reference{}, errors.Join(ErrNotApplied, errTarget)
	}
	defer dir.Remove(stage.name)
	if _, err = f.Write(key.Contents); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	after, checkErr := n.RegistrationVersion(ctx)
	if err != nil || closeErr != nil || checkErr != nil || before.version() != after || ctx.Err() != nil {
		return Reference{}, errors.Join(ErrNotApplied, errTarget)
	}
	// The license private key must not be published on a filesystem that
	// cannot keep it owner-only (FAT /boot). Verify the staged inode before
	// the rename and fail closed on any mismatch (P1#11).
	if err = requirePrivateKey(dir, stage.name); err != nil {
		return Reference{}, errors.Join(ErrNotApplied, err)
	}
	if err = renameShareFile(stage, target, true); err != nil {
		return Reference{}, errors.Join(ErrNotApplied, errTarget)
	}
	// Failures from here are ambiguous. Never unlink another writer's key.
	if err := parent.Sync(); err != nil {
		return Reference{}, errTarget
	}
	if err = requirePrivateKey(dir, key.Name); err != nil {
		return Reference{}, err
	}
	published, err := n.bootRegistrationKey()
	if err != nil || published.Name != key.Name || !bytes.Equal(published.Contents, key.Contents) {
		return Reference{}, errors.New("registration file set changed before native refresh")
	}
	if _, err := tool.run(ctx, emcmd, "checkRegistration=Apply"); err != nil {
		return Reference{}, errors.New("registration verification unavailable")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		after, err := n.registrationSnapshot()
		if err == nil && after.boot == before.boot && after.vars["flashGUID"] == before.vars["flashGUID"] {
			if ref, ok := after.readback(key); ok {
				return ref, nil
			}
		}
		select {
		case <-ctx.Done():
			return Reference{}, errors.New("registration not confirmed")
		case <-ticker.C:
		}
	}
}

func (snap registrationSnapshot) readback(key registrationKey) (Reference, bool) {
	s := snap.vars
	tier := strings.TrimSuffix(key.Name, ".key")
	if snap.key.Name != key.Name || !bytes.Equal(snap.key.Contents, key.Contents) || !strings.EqualFold(s["regTy"], tier) {
		return Reference{}, false
	}
	ref := Reference{Ref: tier}
	if tier == "Trial" {
		until, err := strconv.ParseInt(s["regTm2"], 10, 64)
		if err != nil || until <= time.Now().Unix() {
			return Reference{}, false
		}
		expiry := time.Unix(until, 0).UTC()
		ref.ExpiresAt = &expiry
	}
	// Subscriptions have a separate OS update entitlement expiration; this
	// is not a license expiration and therefore has a separate label.
	if exp := s["regExp"]; exp != "" && exp != "0" {
		until, err := strconv.ParseUint(exp, 10, 63)
		if err != nil {
			return Reference{}, false
		}
		ref.Ref += " updates_expire_unix=" + strconv.FormatUint(until, 10)
	}
	return ref, true
}

func (f FakeIdentity) RegistrationVersion(context.Context) (string, error) {
	defer f.locked("version")()
	if f.Versions["host"] == "" {
		return "", errTarget
	}
	return hash(f.Versions["host"] + ":" + f.Versions["registration"]), nil
}

func (f FakeIdentity) InstallRegistrationKey(ctx context.Context, secret string) (Reference, error) {
	if err := authorize(ctx, registrationAction, "host"); err != nil {
		return Reference{}, err
	}
	key, err := parseRegistrationKey(secret)
	if err != nil {
		return Reference{}, errors.Join(ErrNotApplied, err)
	}
	defer f.locked("installRegistrationKey")()
	if f.identity.licenseFiles == nil {
		f.identity.licenseFiles = map[string]string{}
	}
	digest := disk.Hash(key.Contents)
	if old, ok := f.identity.licenseFiles[key.Name]; ok && len(f.identity.licenseFiles) == 1 && old == digest && f.Versions["registration"] == digest {
		return Reference{Ref: strings.TrimSuffix(key.Name, ".key")}, nil
	}
	if len(f.identity.licenseFiles) != 0 || f.Fail["host"] {
		return Reference{}, ErrNotApplied
	}
	f.identity.licenseFiles[key.Name] = digest
	f.Versions["registration"] = digest
	return Reference{Ref: strings.TrimSuffix(key.Name, ".key")}, nil
}
