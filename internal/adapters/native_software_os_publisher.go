package adapters

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/lrvy/unraid-cli/internal/disk"
)

// OSPublisherRelease contains only data needed to prepare a selected update.
// ZipSHA256 identifies the release archive; ManifestSHA256 covers the PLG bytes.
type OSPublisherRelease struct {
	Version, ZipSHA256, ManifestSHA256 string
	Manifest                           []byte
}

type publisherSubject struct {
	generation, installed, current string
	key                            []byte
}

func (n NativeSoftware) osPublisherSubject() (publisherSubject, error) {
	var s publisherSubject
	boot, installed, err := n.osBoot()
	if err != nil {
		return s, errTarget
	}
	current, branch, err := n.guiReleaseIdentity(installed)
	if err != nil || branch != "stable" && branch != "next" {
		return s, errTarget
	}
	// Registration health, active key selection, and the boot device GUID all
	// come from the same emhttp snapshot (the source used by the WebGUI).
	b, err := readReleaseFile(n.path("/var/local/emhttp/var.ini"))
	if err != nil {
		return s, errTarget
	}
	v := parseINI(string(b))[""]
	check, present := v["regCheck"]
	guid := v["flashGUID"]
	if !present || check != "" || guid == "" || len(guid) > 128 || !strings.EqualFold(v["regGUID"], guid) || v["version"] != installed {
		return s, errTarget
	}
	switch strings.ToLower(v["regTy"]) {
	case "basic", "plus", "pro", "starter", "unleashed", "lifetime":
	case "trial":
		end, err := strconv.ParseInt(v["regTm2"], 10, 64)
		if err != nil || time.Now().Unix() >= end {
			return s, errTarget
		}
	default:
		return s, errTarget
	}
	// The stock store expires update coverage after the local calendar day.
	if exp := v["regExp"]; exp != "" && exp != "0" {
		end, err := strconv.ParseInt(exp, 10, 64)
		if err != nil || end <= 0 || time.Now().Format(time.DateOnly) > time.Unix(end, 0).Format(time.DateOnly) {
			return s, errTarget
		}
	}
	name := filepath.Base(v["regFILE"])
	if !component.MatchString(name) || !strings.EqualFold(filepath.Ext(name), ".key") || v["regFILE"] != "/boot/config/"+name {
		return s, errTarget
	}
	keyFile := n.path(v["regFILE"])
	// emhttp reports EGUID1 for an ambiguous registration. When the state is
	// healthy, only its selected file may be opened or sent.
	st, err := os.Lstat(keyFile)
	if err != nil || !st.Mode().IsRegular() || st.Size() == 0 || st.Size() > 16<<10 {
		return s, errTarget
	}
	key, err := readReleaseFile(keyFile)
	if err != nil || len(key) == 0 || len(key) > 16<<10 {
		return s, errTarget
	}
	generation := hash(strings.Join([]string{
		boot, installed, current, branch, guid, v["regTy"], v["regFILE"], v["regExp"], v["regTm2"], disk.Hash(key),
	}, "\x00"))
	s = publisherSubject{generation: generation, installed: installed, current: current, key: key}
	return s, nil
}

func (n NativeSoftware) osPublisherIdentity() (string, error) {
	s, err := n.osPublisherSubject()
	clear(s.key)
	return s.generation, err
}

func validPublisherSHA(s string) bool {
	if len(s) != 64 || strings.ToLower(s) != s {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// Account selections and current-report selections share the supported target
// floor. A prerelease of 7.4.1 precedes the first supported stable release.
func validPublisherVersion(version string) bool {
	if len(version) > 64 || !osReleaseNumber.MatchString(version) {
		return false
	}
	core, _, prerelease := strings.Cut(version, "-")
	var numbers [3]uint64
	for i, part := range strings.Split(core, ".") {
		n, err := strconv.ParseUint(part, 10, 32)
		if err != nil || strconv.FormatUint(n, 10) != part {
			return false
		}
		numbers[i] = n
	}
	cmp := slices.Compare(numbers[:], []uint64{7, 4, 1})
	return cmp > 0 || cmp == 0 && !prerelease
}

// The production client has no proxy, cookie jar, redirect follow, tracing,
// system curl config or caller-controlled destination. The credential is set
// only on the initial request to the publisher, never on the PLG download.
func (n NativeSoftware) osPublisherManifest(ctx context.Context, identity, version, zipSHA256 string) (OSPublisherRelease, error) {
	if n.Root != "" && n.Root != "/" {
		// Alternate roots are filesystem fixtures, never a source of live credentials.
		return OSPublisherRelease{}, ErrNotApplied
	}
	transport := &http.Transport{
		TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12}, TLSHandshakeTimeout: 15 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
	}
	defer transport.CloseIdleConnections()
	return n.resolvePublisherManifest(ctx, transport, identity, version, zipSHA256)
}

func publisherBytes(ctx context.Context, client *http.Client, endpoint string, key []byte, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, errTarget
	}
	if len(key) > 0 {
		digest, ok := strings.CutPrefix(req.URL.Path, "/sha256/")
		if !ok || !validPublisherSHA(digest) || endpoint != "https://releases.unraid.net/sha256/"+digest {
			return nil, errTarget
		}
		req.Header.Set("X-Unraid-Keyfile", base64.RawURLEncoding.EncodeToString(key))
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, errTarget
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.ContentLength > limit {
		return nil, errTarget
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(b) == 0 || int64(len(b)) > limit {
		return nil, errTarget
	}
	return b, nil
}

// The version-specific aliases and version/token paths are used by official
// release PLGs. The token in the path is independent of either public digest.
func publisherAsset(raw, host, version, ext string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host != host || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawPath != "" || u.String() != raw || strings.ContainsAny(raw, "%?#") {
		return false
	}
	parts := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")
	flat := "unRAIDServer-" + version + "." + ext
	if ext == "zip" {
		flat = "unRAIDServer-" + version + "-x86_64.zip"
	}
	if len(parts) == 1 {
		return parts[0] == flat
	}
	return len(parts) == 3 && parts[0] == version && validPublisherSHA(parts[1]) && (parts[2] == flat || ext == "plg" && parts[2] == "unRAIDServer.plg")
}

func (n NativeSoftware) resolvePublisherManifest(ctx context.Context, transport http.RoundTripper, identity, version, zipSHA256 string) (OSPublisherRelease, error) {
	var result OSPublisherRelease
	if err := authorize(ctx, "software.os_update.prepare", "host"); err != nil {
		return result, err
	}
	if identity == "" || !validPublisherVersion(version) || !validPublisherSHA(zipSHA256) {
		return result, ErrNotApplied
	}
	subject, err := n.osPublisherSubject()
	if err != nil {
		return result, ErrNotApplied
	}
	defer clear(subject.key)
	if subject.generation != identity || version == subject.installed || version == subject.current {
		return result, ErrNotApplied
	}
	client := &http.Client{Transport: transport, Timeout: 45 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	data, err := publisherBytes(ctx, client, "https://releases.unraid.net/sha256/"+zipSHA256, subject.key, 128<<10)
	clear(subject.key)
	if err != nil {
		return result, ErrNotApplied
	}
	var release struct {
		Version      string       `json:"version"`
		Name         string       `json:"name"`
		Basefile     string       `json:"basefile"`
		URL          string       `json:"url"`
		SHA256       string       `json:"sha256"`
		PluginURL    string       `json:"plugin_url"`
		PluginSHA256 string       `json:"plugin_sha256"`
		Branch       *string      `json:"branch"`
		Category     *string      `json:"category"`
		Eligible     *bool        `json:"isEligible"`
		Error        releaseError `json:"error"`
	}
	// encoding/json/v2 rejects duplicate member names, including escaped spellings.
	if json.Unmarshal(data, &release) != nil || bool(release.Error) || release.Eligible != nil && !*release.Eligible ||
		release.Version != version || release.Name != "Unraid "+version || release.SHA256 != zipSHA256 || !validPublisherSHA(release.PluginSHA256) {
		return result, ErrNotApplied
	}
	// An Account callback can select a different release channel. Derive it
	// from the publisher's pinned PLG origin, never from an input URL.
	host, targetBranch := "stable.dl.unraid.net", "stable"
	if !publisherAsset(release.PluginURL, host, version, "plg") {
		host, targetBranch = "next.dl.unraid.net", "next"
		if !publisherAsset(release.PluginURL, host, version, "plg") {
			return result, ErrNotApplied
		}
	}
	if release.Branch != nil && *release.Branch != targetBranch || release.Category != nil && *release.Category != targetBranch ||
		!publisherAsset(release.URL, host, version, "zip") || release.Basefile != path.Base(release.URL) || !publisherSameDirectory(release.PluginURL, release.URL) {
		return result, ErrNotApplied
	}
	manifest, err := publisherBytes(ctx, client, release.PluginURL, nil, maxManifest)
	if err != nil || hash(string(manifest)) != release.PluginSHA256 {
		return result, ErrNotApplied
	}
	meta, err := parsePlugin(manifest)
	if err != nil || meta.Name != "unRAIDServer" || meta.Version != version || meta.Category != targetBranch || !publisherAsset(meta.Source, host, version, "plg") {
		return result, ErrNotApplied
	}
	var zip string
	for _, match := range plgEntity.FindAllSubmatch(manifest, 128) {
		if string(match[1]) == "zip" {
			if zip != "" {
				return result, ErrNotApplied
			}
			zip = string(match[2])
			if zip == "" {
				zip = string(match[3])
			}
		}
	}
	if !publisherAsset(zip, host, version, "zip") || !publisherSameDirectory(zip, meta.Source, release.PluginURL, release.URL) {
		return result, ErrNotApplied
	}
	after, err := n.osPublisherIdentity()
	if err != nil || after != identity {
		return result, ErrNotApplied
	}
	return OSPublisherRelease{Version: version, ZipSHA256: zipSHA256, ManifestSHA256: release.PluginSHA256, Manifest: manifest}, nil
}

// Flat release aliases identify no directory token. Every explicit
// version/token directory from either the response or the PLG must agree.
func publisherSameDirectory(urls ...string) bool {
	var selected string
	for _, raw := range urls {
		u, err := url.Parse(raw)
		if err != nil {
			return false
		}
		dir := path.Dir(u.Path)
		if dir == "/" {
			continue
		}
		if selected != "" && selected != dir {
			return false
		}
		selected = dir
	}
	return true
}
