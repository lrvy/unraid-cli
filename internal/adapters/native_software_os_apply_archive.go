package adapters

import (
	"context"
	"crypto/md5" // The stock PLG expects an MD5 sidecar after SHA-256 verification.
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// The 7.4.1 archive is about 1.2 GiB. Bound both the network transfer and
// private temporary storage, including when a CDN omits the content length.
const maxPreparedOSArchive int64 = 4 << 30

func (n NativeSoftware) freezePreparedOSArchive(ctx context.Context, dir string, manifest []byte, selection PreparedOSRelease) error {
	var transport http.RoundTripper
	if n.Root == "" || n.Root == "/" {
		tr := &http.Transport{
			TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12}, TLSHandshakeTimeout: 15 * time.Second,
			ResponseHeaderTimeout: 30 * time.Second, DisableCompression: true,
		}
		defer tr.CloseIdleConnections()
		transport = tr
	}
	return n.freezeOSArchive(ctx, dir, manifest, selection, transport, maxPreparedOSArchive)
}

func (n NativeSoftware) freezeOSArchive(ctx context.Context, dir string, manifest []byte, selected PreparedOSRelease, transport http.RoundTripper, limit int64) error {
	if !validPublisherVersion(selected.Version) || !validPublisherSHA(selected.ReleaseSHA256) || len(manifest) == 0 || len(manifest) > maxManifest || hash(string(manifest)) != selected.PluginSHA256 {
		return ErrNotApplied
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Minute)
	defer cancel()
	cache, err := os.OpenFile(n.path("/tmp/unRAIDServer.zip"), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err == nil {
		st, err := cache.Stat()
		if err == nil && st.Mode().IsRegular() && st.Sys().(*syscall.Stat_t).Uid == uint32(os.Geteuid()) && st.Mode().Perm()&0022 == 0 && st.Size() > 0 && st.Size() <= limit {
			err = freezeVerifiedOSBytes(ctx, cache, dir, selected.ReleaseSHA256, limit)
			cache.Close()
			if err == nil {
				return nil
			}
		} else {
			cache.Close()
		}
	}
	if transport == nil || ctx.Err() != nil {
		return ErrNotApplied
	}
	endpoint, err := preparedOSArchiveURL(manifest, selected.Version)
	if err != nil {
		return ErrNotApplied
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return ErrNotApplied
	}
	// The archive GET carries no registration, cookie, proxy or redirect.
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return ErrNotApplied
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.ContentLength > limit {
		return ErrNotApplied
	}
	return freezeVerifiedOSBytes(ctx, resp.Body, dir, selected.ReleaseSHA256, limit)
}

func preparedOSArchiveURL(manifest []byte, version string) (string, error) {
	meta, err := parsePlugin(manifest)
	if err != nil || meta.Name != "unRAIDServer" || meta.Version != version || (meta.Category != "stable" && meta.Category != "next") {
		return "", ErrNotApplied
	}
	host := meta.Category + ".dl.unraid.net"
	if !publisherAsset(meta.Source, host, version, "plg") {
		return "", ErrNotApplied
	}
	var endpoint string
	entities := plgEntity.FindAllSubmatch(manifest, 129)
	if len(entities) > 128 {
		return "", ErrNotApplied
	}
	for _, entity := range entities {
		if string(entity[1]) != "zip" {
			continue
		}
		value := string(entity[2])
		if value == "" {
			value = string(entity[3])
		}
		if endpoint != "" || !publisherAsset(value, host, version, "zip") || !publisherSameDirectory(value, meta.Source) {
			return "", ErrNotApplied
		}
		endpoint = value
	}
	if endpoint == "" {
		return "", ErrNotApplied
	}
	return endpoint, nil
}

// Only a complete archive matching the publisher's SHA-256 gets a sidecar.
// The private copies are never reopened for writing by the agent.
func freezeVerifiedOSBytes(ctx context.Context, src io.Reader, dir, digest string, limit int64) error {
	archive := filepath.Join(dir, "selected.zip")
	f, err := os.OpenFile(archive, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0400)
	if err != nil {
		return ErrNotApplied
	}
	success := false
	defer func() {
		if !success {
			os.Remove(archive)
		}
	}()
	h, stock := sha256.New(), md5.New()
	n, err := io.Copy(io.MultiWriter(f, h, stock), io.LimitReader(src, limit+1))
	closeErr := f.Close()
	if err != nil || closeErr != nil || ctx.Err() != nil || n == 0 || n > limit || hex.EncodeToString(h.Sum(nil)) != digest {
		return ErrNotApplied
	}
	sidecar := filepath.Join(dir, "selected.md5")
	out, err := os.OpenFile(sidecar, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0400)
	if err != nil {
		return ErrNotApplied
	}
	_, err = io.WriteString(out, hex.EncodeToString(stock.Sum(nil))+"  unRAIDServer.zip\n")
	closeErr = out.Close()
	if err != nil || closeErr != nil {
		os.Remove(sidecar)
		return ErrNotApplied
	}
	success = true
	return nil
}
