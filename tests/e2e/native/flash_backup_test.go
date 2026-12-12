//go:build linux && amd64 && integration

package native_test

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Run in the authorized guest with enough scratch space for the downloaded ZIP.
func TestNativeFlashBackup(t *testing.T) {
	if os.Getenv("UNRAID_NATIVE_FLASH_E2E") != "1" {
		t.Skip("requires the disposable guest")
	}
	base := os.Getenv("UNRAID_NATIVE_FLASH_TMP")
	if !filepath.IsAbs(base) {
		t.Fatal("supply the scratch directory and token file")
	}
	base, err := filepath.EvalSymlinks(base)
	if err != nil || base == "/boot" || strings.HasPrefix(base, "/boot/") {
		t.Fatal("scratch space must be outside the flash device")
	}
	dir, err := os.MkdirTemp(base, "flash-e2e-")
	if err != nil {
		t.Fatal("scratch space unavailable")
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error("cannot remove private download")
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Hour)
	defer cancel()
	runCLI := guestWorkflowCLI(t, ctx)
	command := func(args ...string) []byte {
		t.Helper()
		out, err := runCLI(args...)
		if err != nil {
			t.Fatalf("guest CLI %s failed", args[0])
		}
		return out
	}
	type receipt struct {
		ID, Status string
		Results    []struct {
			Target, Status string
			Evidence       struct {
				Ref    string
				Values map[string]string
			}
		}
	}
	var run receipt
	if json.Unmarshal(command("call", "storage.flash.backup.create", "--input", `{"target":"host","compression":0}`, "--apply"), &run) != nil || run.ID == "" {
		t.Fatal("invalid create receipt")
	}
	for run.Status == "running" || run.Status == "pending" {
		select {
		case <-ctx.Done():
			t.Fatal("backup did not finish")
		case <-time.After(2 * time.Second):
		}
		id := run.ID
		run = receipt{}
		if json.Unmarshal(command("run", "lookup", id), &run) != nil || run.ID != id {
			t.Fatal("invalid lookup receipt")
		}
	}
	if run.Status != "succeeded" || len(run.Results) != 1 || run.Results[0].Status != "succeeded" || run.Results[0].Target != "host" {
		t.Fatal("backup did not produce verified native evidence")
	}
	ev := run.Results[0].Evidence
	body, _ := json.Marshal(map[string]string{"backup_ref": ev.Ref})
	var meta struct {
		ID, SHA256 string
		Size       int64 `json:"size_bytes"`
	}
	if json.Unmarshal(command("call", "storage.flash.backup.download", "--input", string(body)), &meta) != nil || meta.ID != ev.Ref || meta.SHA256 == "" || meta.SHA256 != ev.Values["sha256"] || meta.Size <= 0 || strconv.FormatInt(meta.Size, 10) != ev.Values["size_bytes"] {
		t.Fatal("download reference differs from create evidence")
	}
	path := filepath.Join(dir, "result.zip")
	if len(command("artifact", "get", meta.ID, "--out", path)) != 0 {
		t.Fatal("artifact bytes appeared on stdout")
	}
	hash := func(r io.Reader) []byte {
		t.Helper()
		h := sha256.New()
		if _, e := io.Copy(h, r); e != nil {
			t.Fatal("cannot hash archive or member")
		}
		return h.Sum(nil)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal("download missing")
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.Mode().Perm() != 0600 || st.Size() != meta.Size || hex.EncodeToString(hash(f)) != meta.SHA256 {
		t.Fatal("incorrect download size, mode or digest")
	}
	z, err := zip.NewReader(f, st.Size())
	if err != nil {
		t.Fatal("invalid downloaded ZIP")
	}
	for _, name := range []string{"bzimage", "config/ident.cfg"} {
		original, err := os.Open(filepath.Join("/boot", name))
		if err != nil {
			t.Fatal("expected guest boot file unavailable")
		}
		sourceHash := hash(original)
		original.Close()
		member, err := z.Open(name)
		if err != nil {
			t.Fatal("missing member in backup")
		}
		archivedHash := hash(member)
		member.Close()
		if !bytes.Equal(sourceHash, archivedHash) {
			t.Fatal("downloaded member differs from the boot device")
		}
	}
	t.Logf("verified %d bytes against the receipt and two files on the boot device", meta.Size)
}
