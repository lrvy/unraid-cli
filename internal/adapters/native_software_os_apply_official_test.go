package adapters

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
)

// TEST_OS_ZIP is the same unmodified 7.4.1 release used by the native
// staging rehearsal. This test reads it on the host without running a PLG.
func TestPreparedOSOfficialArchive(t *testing.T) {
	path := os.Getenv("TEST_OS_ZIP")
	if path == "" {
		t.Skip("set TEST_OS_ZIP to the official Unraid 7.4.1 x86_64 release ZIP")
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.New()
	_, err = io.Copy(h, f)
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	const published = "3372cf69676d28c31e9e92e2d6f9ebfe51b8fdabfe23d965a059a090a516c3b7"
	if hex.EncodeToString(h.Sum(nil)) != published {
		t.Fatal("official 7.4.1 archive digest mismatch")
	}

	bundle, err := preparedOSImages(path, "7.4.1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := preparedOSImages(path, "7.4.2"); err == nil {
		t.Fatal("accepted a different release version")
	}
	z, err := zip.OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	digests := make([]string, len(osBootImages))
	for _, item := range z.File {
		idx := slices.Index(osBootImages, item.Name)
		if idx < 0 {
			continue
		}
		in, err := item.Open()
		if err != nil {
			t.Fatal(err)
		}
		h.Reset()
		_, err = io.Copy(h, in)
		in.Close()
		if err != nil {
			t.Fatal(err)
		}
		digests[idx] = hex.EncodeToString(h.Sum(nil))
	}
	if bundle != strings.Join(digests, ":") {
		t.Fatal("official boot image does not match its release sidecar")
	}
}
