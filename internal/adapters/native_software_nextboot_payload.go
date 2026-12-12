package adapters

import (
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Bound the combined private copies of URL and LOCAL files for one staging run.
const nextbootPayloadBudget int64 = 512 << 20

type nextbootPayloadFile struct {
	SHA256 string `json:"sha256"`
	MD5    string `json:"md5"`
	URL    string `json:"url"`
	Local  string `json:"local"` // Relative to /boot/config/plugins.
}

var nextbootComponent = regexp.MustCompile(`^[a-zA-Z0-9_+-][a-zA-Z0-9._+-]*$`)
var nextbootURL = regexp.MustCompile(`^https://(?:[a-zA-Z0-9.-]+|\[[0-9a-fA-F:.]+\])(?::[0-9]+)?/[a-zA-Z0-9./_%:~+-]+$`)

func nextbootPath(id, rel string) bool {
	rest, ok := strings.CutPrefix(rel, id+"/")
	if !ok {
		return false
	}
	for part := range strings.SplitSeq(rest, "/") {
		if !nextbootComponent.MatchString(part) {
			return false
		}
	}
	return true
}

func nextbootHashValid(s string, size int) bool {
	b, err := hex.DecodeString(s)
	return err == nil && len(b) == size && s == strings.ToLower(s)
}

func (p nextbootPayloadFile) valid(id string) bool {
	if p.SHA256 != "" && !nextbootHashValid(p.SHA256, sha256.Size) ||
		p.MD5 != "" && !nextbootHashValid(p.MD5, md5.Size) {
		return false
	}
	if p.Local != "" {
		return p.URL == "" && nextbootPath(id, p.Local)
	}
	if p.URL == "" {
		return p.SHA256 != "" // The native XML helper hashed the inline bytes.
	}
	return (p.SHA256 != "" || p.MD5 != "") && len(p.URL) <= 2048 && nextbootURL.MatchString(p.URL)
}

// Open one regular single-link file under the selected plugin's directory.
// Pin each directory while descending so a renamed or symlinked component
// cannot turn LOCAL into a read from a sibling plugin or the host.
func (n NativeSoftware) openNextbootLocal(rel string) (*os.File, error) {
	p := n.path(installed)
	if err := nextbootDirectory(p); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(p)
	if err != nil {
		return nil, err
	}
	defer func() { root.Close() }()
	for part := range strings.SplitSeq(filepath.Dir(rel), "/") {
		st, err := root.Lstat(part)
		if err != nil || !st.IsDir() {
			return nil, errTarget
		}
		child, err := root.OpenRoot(part)
		if err != nil {
			return nil, err
		}
		now, err := child.Stat(".")
		if err != nil || !os.SameFile(st, now) || sameShareMount(root, child) != nil {
			child.Close()
			return nil, errTarget
		}
		root.Close()
		root = child
	}
	src, _, err := (fileEndpoint{root, filepath.Base(rel)}).open(false)
	return src, err
}

func (n NativeSoftware) openNextbootURL(ctx context.Context, raw string, limit int64) (io.ReadCloser, error) {
	var client http.Client
	if n.client != nil {
		client = *n.client
	}
	client.Timeout = 45 * time.Second
	// Release asset URLs commonly redirect to a signed HTTPS location.
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 || req.URL.Scheme != "https" || req.URL.User != nil {
			return http.ErrUseLastResponse
		}
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Hostname() == "" {
		return nil, errTarget
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return nil, errTarget
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, errTarget
	}
	if resp.StatusCode != http.StatusOK || resp.TLS == nil || len(resp.TLS.VerifiedChains) == 0 ||
		resp.ContentLength > limit {
		resp.Body.Close()
		return nil, errTarget
	}
	return resp.Body, nil
}

func (n NativeSoftware) copyNextbootPayload(ctx context.Context, p nextbootPayloadFile, dst io.Writer, remaining *int64) (string, error) {
	var src io.ReadCloser
	var err error
	if p.Local != "" {
		src, err = n.openNextbootLocal(p.Local)
	} else {
		src, err = n.openNextbootURL(ctx, p.URL, *remaining)
	}
	if err != nil {
		return "", err
	}
	defer src.Close()
	strong := sha256.New()
	writer := io.MultiWriter(dst, strong)
	// MD5 is a legacy PLG compatibility check. Every published payload is
	// independently bound to SHA-256 in the plan and the native staging tree.
	legacy := md5.New()
	if p.MD5 != "" {
		writer = io.MultiWriter(writer, legacy)
	}
	size, err := io.Copy(writer, io.LimitReader(src, *remaining+1))
	if err != nil || ctx.Err() != nil || size > *remaining || p.URL != "" && size == 0 {
		return "", errTarget
	}
	got := hex.EncodeToString(strong.Sum(nil))
	if p.SHA256 != "" && got != p.SHA256 || p.MD5 != "" && hex.EncodeToString(legacy.Sum(nil)) != p.MD5 {
		return "", errTarget
	}
	*remaining -= size
	return got, nil
}

func (n NativeSoftware) bindNextbootPayload(ctx context.Context, id string, sources map[string]nextbootPayloadFile) (map[string]string, error) {
	payload := make(map[string]string, len(sources))
	budget := nextbootPayloadBudget
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	for rel, p := range sources {
		if !nextbootPath(id, rel) || !p.valid(id) {
			return nil, errTarget
		}
		// Inline and SHA256-pinned URLs already have a strong binding. A
		// LOCAL or MD5-only URL needs the digest of the actual input bytes.
		sum := p.SHA256
		if p.Local != "" || sum == "" {
			var err error
			sum, err = n.copyNextbootPayload(ctx, p, io.Discard, &budget)
			if err != nil {
				return nil, err
			}
		}
		payload[rel] = sum
	}
	return payload, nil
}

// Seed URL files with verified bytes in the private nextboot tree. The stock
// manager checks its declared digest there and applies its Mode as usual.
// LOCAL sources go in the private active tree for the manager itself to copy.
func (n NativeSoftware) stageNextbootInputs(ctx context.Context, active, out string, v nextbootInput) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	budget := nextbootPayloadBudget
	seeded := map[string]string{}
	for _, rel := range slices.Sorted(maps.Keys(v.sources)) {
		p := v.sources[rel]
		path := filepath.Join(out, rel)
		if p.Local != "" {
			path = filepath.Join(active, p.Local)
		} else if p.URL == "" {
			continue
		}
		if got, ok := seeded[path]; ok {
			if got != v.payload[rel] {
				return errTarget
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(path), 0770); err != nil {
			return err
		}
		dst, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0666)
		if err != nil {
			return err
		}
		sum, err := n.copyNextbootPayload(ctx, p, dst, &budget)
		closeErr := dst.Close()
		if err != nil || closeErr != nil || sum != v.payload[rel] {
			return errTarget
		}
		seeded[path] = sum
	}
	return nil
}
