package cli

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"time"
)

func (c client) getArtifact(id, path string) error {
	// The ordinary API deadline is too short for a multi-gigabyte flash ZIP.
	streamClient := *c.http
	streamClient.Timeout = 2 * time.Hour
	c.http = &streamClient
	resp, err := c.openRequest(http.MethodGet, "/artifacts/"+url.PathEscape(id), make(http.Header), nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return errors.New("agent returned an incomplete artifact response")
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".unraid-artifact-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	defer f.Close()
	var dst io.Writer = f
	digest := sha256.New()
	expected := resp.Header.Get("Content-Digest")
	if expected != "" {
		dst = io.MultiWriter(f, digest)
	}
	n, err := io.Copy(dst, resp.Body)
	if err != nil || (resp.ContentLength >= 0 && n != resp.ContentLength) {
		return errors.New("artifact download incomplete")
	}
	if expected != "" && expected != "sha-256=:"+base64.StdEncoding.EncodeToString(digest.Sum(nil))+":" {
		return errors.New("artifact digest mismatch")
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	parent, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer parent.Close()
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	// Rename commits the new artifact. Flush the directory on filesystems
	// that support it, without reporting a failed download after commit.
	_ = parent.Sync()
	return nil
}
