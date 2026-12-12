package adapters

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/lrvy/unraid-cli/internal/disk"
)

type driverTransfer struct{ generation, destination, lease, id, nonce, checksum, folder string }

const maxDriverISO int64 = 2 << 30

// An advisory lock ties a transfer to its live owner across agent processes.
// A private nonce identifies that particular transfer when requesting cancellation.
func driverOwner(path string) (string, string, error) {
	info, e := os.Lstat(filepath.Dir(path))
	if errors.Is(e, os.ErrNotExist) {
		return "", "", nil
	}
	if e != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 || int(info.Sys().(*syscall.Stat_t).Uid) != os.Geteuid() {
		return "", "", errTarget
	}
	info, e = os.Lstat(path)
	if errors.Is(e, os.ErrNotExist) {
		return "", "", nil
	}
	if e != nil || !info.Mode().IsRegular() || info.Size() > 100 || info.Mode().Perm()&0077 != 0 || int(info.Sys().(*syscall.Stat_t).Uid) != os.Geteuid() {
		return "", "", errTarget
	}
	f, e := os.OpenFile(path, os.O_RDWR, 0600)
	if errors.Is(e, os.ErrNotExist) {
		return "", "", nil
	}
	if e != nil {
		return "", "", e
	}
	defer f.Close()
	if e = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); e == nil {
		return "", "", nil
	}
	if !errors.Is(e, syscall.EWOULDBLOCK) {
		return "", "", e
	}
	b, e := io.ReadAll(io.LimitReader(f, 100))
	if e != nil {
		return "", "", e
	}
	id, nonce, ok := strings.Cut(string(b), " ")
	if !ok || len(id) != 36 || len(nonce) != 36 || !safe(id) || !safe(nonce) {
		return "", "", errTarget
	}
	return id, nonce, nil
}
func (n NativeVMs) driverPlan(action, name string, in map[string]any) (driverTransfer, error) {
	p := driverTransfer{id: in["transfer_id"].(string)}
	if !virtioISOName.MatchString(name) {
		return p, errTarget
	}
	b, e := regular(n.vmPath("/boot/config/domain.cfg"))
	if e != nil {
		return p, e
	}
	root := strings.TrimSuffix(parseINI(string(b))[""]["MEDIADIR"], "/")
	if !strings.HasPrefix(root, "/mnt/") || filepath.Clean(root) != root {
		return p, errTarget
	}
	dir := n.vmPath(root)
	real, e := filepath.EvalSymlinks(dir)
	if e != nil || real != dir {
		return p, errTarget
	}
	p.destination = filepath.Join(dir, name)
	if _, e = os.Lstat(p.destination); !errors.Is(e, os.ErrNotExist) {
		return p, errTarget
	}
	p.folder = n.vmPath("/run/unraid-cli-virtio")
	p.lease = filepath.Join(p.folder, name+".lock")
	active, nonce, e := driverOwner(p.lease)
	if e != nil {
		return p, e
	}
	if action == "vm.virtio.cancel" {
		if active != p.id {
			return p, errTarget
		}
		p.nonce = nonce
	} else {
		if active != "" {
			return p, errTarget
		}
		p.checksum = in["sha256"].(string)
	}
	p.generation = hash(string(b) + "\x00" + p.destination + "\x00" + p.id + "\x00" + p.nonce + "\x00" + p.checksum)
	return p, nil
}
func (n NativeVMs) transferDriver(ctx context.Context, action, name string, in map[string]any, expected string) (receipt Reference, resultErr error) {
	p, e := n.driverPlan(action, name, in)
	if e != nil || p.generation != expected {
		return Reference{}, ErrNotApplied
	}
	if action == "vm.virtio.cancel" {
		marker := filepath.Join(p.folder, p.nonce+".cancel")
		if e = os.WriteFile(marker, []byte(p.id), 0600); e != nil {
			return Reference{}, e
		}
		ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		for {
			id, nonce, e := driverOwner(p.lease)
			if e != nil {
				return Reference{}, e
			}
			if id != p.id || nonce != p.nonce {
				if _, e = os.Lstat(p.destination); !errors.Is(e, os.ErrNotExist) {
					return Reference{}, errTarget
				}
				return vmReceipt(name, map[string]string{"transfer_id": p.id, "status": "canceled"}), nil
			}
			select {
			case <-ctx.Done():
				return Reference{}, ctx.Err()
			case <-time.After(100 * time.Millisecond):
			}
		}
	}
	if e = os.MkdirAll(p.folder, 0700); e != nil {
		return Reference{}, ErrNotApplied
	}
	real, e := filepath.EvalSymlinks(p.folder)
	if e != nil || real != p.folder {
		return Reference{}, ErrNotApplied
	}
	f, e := os.OpenFile(p.lease, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	defer f.Close()
	if e = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); e != nil {
		return Reference{}, ErrNotApplied
	}
	// An agent process can terminate before deleting its nonce-bound staging
	// file. Only the new holder of this exact ISO's lock can retire that file.
	old, err := io.ReadAll(io.LimitReader(f, 101))
	if err != nil || len(old) > 100 {
		return Reference{}, ErrNotApplied
	}
	if len(old) > 0 {
		_, previous, _ := strings.Cut(string(old), " ")
		if len(previous) != 36 || !safe(previous) {
			return Reference{}, ErrNotApplied
		}
		for _, stale := range []string{filepath.Join(filepath.Dir(p.destination), ".unraid-virtio-"+previous+".part"), filepath.Join(p.folder, previous+".cancel")} {
			info, err := os.Lstat(stale)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
				return Reference{}, ErrNotApplied
			}
			if err := os.Remove(stale); err != nil {
				return Reference{}, ErrNotApplied
			}
		}
	}
	p.nonce = disk.ID()
	if e = f.Truncate(0); e != nil {
		return Reference{}, ErrNotApplied
	}
	if _, e = f.WriteAt([]byte(p.id+" "+p.nonce), 0); e != nil {
		return Reference{}, ErrNotApplied
	}
	marker := filepath.Join(p.folder, p.nonce+".cancel")
	defer func() {
		// Cancel can certify that this download had no published effect even
		// if the HTTP body read terminated with a transport error.
		if resultErr != nil {
			request, _ := os.ReadFile(marker)
			if _, err := os.Lstat(p.destination); errors.Is(err, os.ErrNotExist) && string(request) == p.id {
				resultErr = ErrNotApplied
			}
		}
		os.Remove(marker)
	}()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	go func() {
		timer := time.NewTicker(150 * time.Millisecond)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
				if _, e := os.Lstat(marker); e == nil {
					cancel()
					return
				}
			}
		}
	}()
	filename := strings.TrimSuffix(name, ".iso")
	parts := strings.Split(filename, "-")
	archiveName := filename
	if len(parts) == 4 {
		archiveName = strings.Join(parts[:3], "-")
	}
	url := "https://fedorapeople.org/groups/virt/virtio-win/direct-downloads/archive-virtio/" + filename + "/" + archiveName + ".iso"
	request, e := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if e != nil {
		return Reference{}, e
	}
	client := http.Client{Transport: n.driverTransport, CheckRedirect: func(req *http.Request, via []*http.Request) error { return http.ErrUseLastResponse }}
	res, e := client.Do(request)
	if e != nil {
		return Reference{}, e
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK || res.ContentLength > maxDriverISO {
		return Reference{}, errTarget
	}
	out, e := os.OpenFile(filepath.Join(filepath.Dir(p.destination), ".unraid-virtio-"+p.nonce+".part"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if e != nil {
		return Reference{}, e
	}
	defer os.Remove(out.Name())
	defer out.Close()
	h := sha256.New()
	size, e := io.Copy(io.MultiWriter(out, h), io.LimitReader(res.Body, maxDriverISO+1))
	if e != nil || size > maxDriverISO || res.ContentLength >= 0 && res.ContentLength != size || hex.EncodeToString(h.Sum(nil)) != p.checksum || !validDriverISO(out) {
		return Reference{}, errTarget
	}
	if e = out.Sync(); e != nil {
		return Reference{}, e
	}
	if ctx.Err() != nil {
		return Reference{}, ctx.Err()
	}
	if _, e = os.Lstat(marker); !errors.Is(e, os.ErrNotExist) {
		return Reference{}, errTarget
	}
	// Verify that the temporary pathname still identifies the bytes checked above.
	written, err := out.Stat()
	pathInfo, pathErr := os.Lstat(out.Name())
	if err != nil || pathErr != nil || !os.SameFile(written, pathInfo) {
		return Reference{}, errTarget
	}
	// Never replace an ISO installed by another process during the transfer.
	if e = os.Link(out.Name(), p.destination); e != nil {
		return Reference{}, e
	}
	if dir, e := os.Open(filepath.Dir(p.destination)); e != nil {
		return Reference{}, e
	} else {
		e = dir.Sync()
		dir.Close()
		if e != nil {
			return Reference{}, e
		}
	}
	image, e := n.driverImage(name)
	if e != nil || image.digest != p.checksum {
		return Reference{}, errTarget
	}
	return vmReceipt(name, map[string]string{"status": "downloaded", "transfer_id": p.id, "sha256": image.digest}), nil
}
