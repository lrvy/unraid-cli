package adapters

import (
	"bytes"
	"context"
	"errors"
	"github.com/lrvy/unraid-cli/internal/disk"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type driverRoundTrip func(*http.Request) (*http.Response, error)

func (fn driverRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }
func TestVMVirtIOTransferAndRemoval(t *testing.T) {
	const name = "virtio-win-0.1.208-1.iso"
	const id = "12345678-1111-2222-3333-444444444449"
	const cfg = "/boot/config/domain.cfg"
	n := vmFixture(t)
	vmWriteFile(t, n, cfg, "MEDIADIR=\"/mnt/user/isos/\"\n")
	if e := os.MkdirAll(n.vmPath("/mnt/user/isos"), 0700); e != nil {
		t.Fatal(e)
	}
	data := make([]byte, 18*2048)
	copy(data[16*2048:], []byte{1, 'C', 'D', '0', '0', '1', 1})
	sum := disk.Hash(data)
	scope := []string{"vm-media:" + name}
	in := map[string]any{"target": name, "sha256": sum, "transfer_id": id}
	download := "vm.virtio.download"
	cancel := "vm.virtio.cancel"
	remove := "vm.virtio.remove"
	ctx := WithGrant(t.Context(), download, scope)
	expectedURL := "https://fedorapeople.org/groups/virt/virtio-win/direct-downloads/archive-virtio/virtio-win-0.1.208-1/virtio-win-0.1.208.iso"
	response := func(body []byte) driverRoundTrip {
		return func(r *http.Request) (*http.Response, error) {
			if r.URL.String() != expectedURL {
				t.Error("unexpected archive URL")
			}
			return &http.Response{StatusCode: 200, ContentLength: int64(len(body)), Body: io.NopCloser(bytes.NewReader(body))}, nil
		}
	}
	n.driverTransport = response([]byte("invalid"))
	if _, e := n.Manage(ctx, download, in); e == nil {
		t.Fatal("published invalid content")
	}
	entered := make(chan struct{})
	n.driverTransport = driverRoundTrip(func(r *http.Request) (*http.Response, error) {
		close(entered)
		<-r.Context().Done()
		return nil, r.Context().Err()
	})
	finished := make(chan error, 1)
	go func() { _, e := n.Manage(ctx, download, in); finished <- e }()
	select {
	case <-entered:
	case e := <-finished:
		t.Fatal("transfer not started", e)
	case <-time.After(2 * time.Second):
		t.Fatal("transfer timeout")
	}
	status, e := n.VirtIOInfo(t.Context(), name)
	if e != nil || status.Values["transfer_id"] != id || status.Values["status"] != "downloading" {
		t.Fatal(status, e)
	}
	wrong := map[string]any{"target": name, "transfer_id": otherDomain}
	if _, e := n.Manage(WithGrant(t.Context(), cancel, scope), cancel, wrong); !errors.Is(e, ErrNotApplied) {
		t.Fatal("canceled wrong transfer")
	}
	capture := map[string]any{"target": name, "transfer_id": id}
	r, e := n.Manage(WithGrant(t.Context(), cancel, scope), cancel, capture)
	if e != nil || r.Values["status"] != "canceled" {
		t.Fatal(r, e)
	}
	if e = <-finished; !errors.Is(e, ErrNotApplied) {
		t.Fatal("canceled download must report that nothing was published", e)
	}
	// Simulate an interrupted writer. Only its own recorded staging file
	// should be retired after a new process acquires this ISO's lock.
	owner, e := os.ReadFile(n.vmPath("/run/unraid-cli-virtio/" + name + ".lock"))
	if e != nil {
		t.Fatal(e)
	}
	_, nonce, found := strings.Cut(string(owner), " ")
	if !found {
		t.Fatal("missing owner")
	}
	orphan := n.vmPath("/mnt/user/isos/.unraid-virtio-" + nonce + ".part")
	sibling := n.vmPath("/mnt/user/isos/.unraid-virtio-" + otherDomain + ".part")
	for _, f := range []string{orphan, sibling} {
		if e := os.WriteFile(f, []byte("staged"), 0600); e != nil {
			t.Fatal(e)
		}
	}
	n.driverTransport = response(data)
	r, e = n.Manage(ctx, download, in)
	if e != nil || r.Values["sha256"] != sum {
		t.Fatal(r, e)
	}
	if _, e = n.Manage(ctx, download, in); !errors.Is(e, ErrNotApplied) {
		t.Fatal("overwrote existing image")
	}
	if _, e = os.Stat(orphan); !errors.Is(e, os.ErrNotExist) {
		t.Fatal("stale own staging file retained", e)
	}
	if value, e := os.ReadFile(sibling); e != nil || string(value) != "staged" {
		t.Fatal("sibling staging file changed", e)
	}
	if e := os.Remove(sibling); e != nil {
		t.Fatal(e)
	}
	files, e := os.ReadDir(n.vmPath("/mnt/user/isos"))
	if e != nil || len(files) != 1 || files[0].Name() != name {
		t.Fatal("incomplete file leaked", e)
	}
	path := "/mnt/user/isos/" + name
	referenced := true
	n.tool = func(c context.Context, p string, a ...string) (string, error) {
		switch a[0] {
		case "list":
			return testDomain, nil
		case "domstate":
			return "running", nil
		case "dumpxml":
			raw := vmModelXML(testDomain, "dummy")
			if referenced && len(a) == 2 {
				raw = strings.Replace(raw, "<target dev='sda'/>", "<source file='"+path+"'/><target dev='sda'/>", 1)
			}
			return raw, nil
		}
		return "", errTarget
	}
	rm := map[string]any{"target": name, "sha256": sum, "confirm": true}
	ctx = WithGrant(t.Context(), remove, scope)
	if _, e = n.Manage(ctx, remove, rm); !errors.Is(e, ErrNotApplied) {
		t.Fatal("deleted mounted driver")
	}
	referenced = false
	r, e = n.Manage(ctx, remove, rm)
	if e != nil || r.Values["status"] != "removed" {
		t.Fatal(r, e)
	}
	if _, e = os.Stat(filepath.Join(n.vmPath("/mnt/user/isos"), name)); !errors.Is(e, os.ErrNotExist) {
		t.Fatal("ISO remained")
	}
}
