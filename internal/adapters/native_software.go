package adapters

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/lrvy/unraid-cli/internal/catalog"
	"github.com/lrvy/unraid-cli/internal/disk"
)

// Each approval pins one explicitly named local file at agent startup.
type ApprovedPlugin struct{ Path, SHA256 string }
type NativeSoftware struct {
	Approved map[string]ApprovedPlugin
	Root     string
	Tool     nativeTool
	client   *http.Client
}

func (n NativeSoftware) path(abs string) string {
	if n.Root == "" {
		return abs
	}
	return filepath.Join(n.Root, abs)
}

const (
	installed   = "/boot/config/plugins"
	registered  = "/var/log/plugins"
	pluginTool  = "/usr/local/emhttp/plugins/dynamix.plugin.manager/scripts/plugin"
	maxManifest = 8 << 20
)

var pluginID = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,99}$`)
var pluginRelease = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.+-]{0,127}$`)
var plgEntity = regexp.MustCompile(`<!ENTITY\s+([A-Za-z0-9_]+)\s+(?:"([^"]*)"|'([^']*)')\s*>`)
var languageID = regexp.MustCompile(`^lang-[a-z]{2,3}_[A-Z]{2}$`)

func ApprovePlugins(paths []string) (map[string]ApprovedPlugin, error) {
	m := map[string]ApprovedPlugin{}
	for _, p := range paths {
		if !filepath.IsAbs(p) || filepath.Clean(p) != p {
			return nil, errTarget
		}
		ext := filepath.Ext(p)
		id := strings.TrimSuffix(filepath.Base(p), ext)
		if !pluginID.MatchString(id) || strings.HasPrefix(id, "unRAIDServer") {
			return nil, errTarget
		}
		switch ext {
		case ".plg":
		case ".xml", ".zip":
			if ext == ".xml" && !languageID.MatchString(id) {
				doc, e := regular(p)
				if e != nil {
					return nil, e
				}
				var c caContainer
				if xml.Unmarshal(doc, &c) != nil || !pluginID.MatchString(c.Name) || c.Repository == "" {
					return nil, errTarget
				}
				id = "template:" + c.Name
				break
			}
			if !languageID.MatchString(id) {
				return nil, errTarget
			}
			if ext == ".zip" {
				id += ext
			}
		default:
			return nil, errTarget
		}
		if _, ok := m[id]; ok {
			return nil, errTarget
		}
		b, e := regular(p)
		if e != nil {
			return nil, e
		}
		m[id] = ApprovedPlugin{p, disk.Hash(b)}
	}
	return m, nil
}

type pluginMetadata struct {
	XMLName  xml.Name
	Name     string `xml:"name,attr"`
	Version  string `xml:"version,attr"`
	Source   string `xml:"pluginURL,attr"`
	Category string `xml:"category,attr"`
}

// Unraid PLGs commonly use literal entities for name, version, and URL.
// Resolve only bounded internal literals; never open a DTD or external entity.
func parsePlugin(b []byte) (pluginMetadata, error) {
	var m pluginMetadata
	if len(b) > maxManifest {
		return m, errTarget
	}
	d := xml.NewDecoder(bytes.NewReader(b))
	d.Strict = false
	d.Entity = map[string]string{}
	for _, v := range plgEntity.FindAllSubmatch(b, 128) {
		val := string(v[2])
		if val == "" {
			val = string(v[3])
		}
		if len(val) > 2048 {
			return m, errTarget
		}
		for k, old := range d.Entity {
			if strings.Contains(val, "&"+k+";") {
				val = strings.ReplaceAll(val, "&"+k+";", old)
				if len(val) > 2048 {
					return m, errTarget
				}
			}
		}
		d.Entity[string(v[1])] = val
	}
	if d.Decode(&m) != nil || !strings.EqualFold(m.XMLName.Local, "PLUGIN") || !pluginID.MatchString(m.Name) || !pluginRelease.MatchString(m.Version) {
		return m, errTarget
	}
	return m, nil
}

func (n NativeSoftware) approved(id string) (string, []byte, error) {
	a, ok := n.Approved[id]
	if !ok {
		return "", nil, errTarget
	}
	b, e := regular(a.Path)
	if e != nil || disk.Hash(b) != a.SHA256 {
		return "", nil, errTarget
	}
	return a.Path, b, nil
}
func (n NativeSoftware) manifest(id string) (string, []byte, error) {
	p, b, e := n.approved(id)
	if e != nil {
		return "", nil, e
	}
	m, e := parsePlugin(b)
	if e != nil || m.Name != id || filepath.Base(p) != id+".plg" {
		return "", nil, errTarget
	}
	return p, b, nil
}
func (n NativeSoftware) registration(id string) ([]byte, error) {
	if !pluginID.MatchString(id) {
		return nil, errTarget
	}
	link := n.path(filepath.Join(registered, id+".plg"))
	to, e := os.Readlink(link)
	if e != nil {
		return nil, e
	}
	if to != n.path(filepath.Join(installed, id+".plg")) && to != n.path("/usr/local/emhttp/plugins/"+id+"/"+id+".plg") {
		return nil, errTarget
	}
	b, e := regular(to)
	if e != nil {
		return nil, e
	}
	m, e := parsePlugin(b)
	if e != nil || m.Name != id {
		return nil, errTarget
	}
	return b, nil
}

type PluginInventory struct {
	Items    []string          `json:"items"`
	Versions map[string]string `json:"versions"`
}

func (n NativeSoftware) PluginInventory(_ context.Context, id string) (PluginInventory, error) {
	out := PluginInventory{[]string{}, map[string]string{}}
	names := []string{id}
	if id == "" {
		entries, e := os.ReadDir(n.path(registered))
		if e != nil {
			return out, e
		}
		names = nil
		for _, entry := range entries {
			if name, ok := strings.CutSuffix(entry.Name(), ".plg"); ok {
				names = append(names, name)
			}
		}
	}
	for _, name := range names {
		b, e := n.registration(name)
		if id == "" && e != nil {
			// A stale or foreign registration is not an inventory error: the
			// list keeps the plugins it can verify.
			continue
		}
		if e != nil {
			return out, e
		}
		m, e := parsePlugin(b)
		if e != nil {
			if id == "" {
				continue
			}
			return out, e
		}
		out.Items = append(out.Items, name)
		out.Versions[name] = m.Version
	}
	return out, nil
}

func (n NativeSoftware) Version(ctx context.Context, key string) (string, error) {
	id, ok := strings.CutPrefix(key, "plugin:")
	if !ok {
		return "", errTarget
	}
	_, b, e := n.manifest(id)
	if e != nil {
		return "", e
	}
	reg, e := n.registration(id)
	if errors.Is(e, os.ErrNotExist) {
		// A flash manifest without a live registration is a failed or pending
		// installation. Preserve it for local repair.
		if _, statErr := os.Lstat(n.path(filepath.Join(installed, id+".plg"))); !errors.Is(statErr, os.ErrNotExist) {
			return "", errTarget
		}
		return hash("absent:" + disk.Hash(b)), nil
	}
	if e != nil {
		return "", e
	}
	return hash(disk.Hash(b) + disk.Hash(reg)), nil
}

// Supply only the already verified bytes to the native installer. It uses the
// basename of its argument for both the persistent file and registration.
func (n NativeSoftware) stageManifest(ctx context.Context, name string, b []byte, tool string, flags ...string) error {
	dir, e := os.MkdirTemp("", "unraid-cli-manifest-*")
	if e != nil {
		return e
	}
	defer os.RemoveAll(dir)
	p := filepath.Join(dir, name)
	if e = os.WriteFile(p, b, 0600); e != nil {
		return e
	}
	return n.runSoftwareChange(ctx, tool, append([]string{"install", p}, flags...)...)
}

func (n NativeSoftware) pluginSource(ctx context.Context, raw, id string, want []byte) error {
	m, e := parsePlugin(want)
	if e != nil || raw != m.Source || !catalog.ValidPluginSourceURL(raw, id) {
		return ErrNotApplied
	}
	return n.pinnedSoftwareSource(ctx, raw, want)
}

func (n NativeSoftware) pinnedSoftwareSource(ctx context.Context, raw string, want []byte) error {
	var client http.Client
	if n.client != nil {
		client = *n.client
	}
	client.Timeout = 45 * time.Second
	client.CheckRedirect = func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if e != nil {
		return ErrNotApplied
	}
	resp, e := client.Do(req)
	if e != nil {
		return ErrNotApplied
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return ErrNotApplied
	}
	digest := sha256.New()
	size, e := io.Copy(digest, io.LimitReader(resp.Body, int64(len(want))+1))
	expected := sha256.Sum256(want)
	if e != nil || size != int64(len(want)) || !bytes.Equal(digest.Sum(nil), expected[:]) {
		return ErrNotApplied
	}
	return nil
}

func (n NativeSoftware) checkCandidate(id string, want []byte) error {
	cur, e := n.registration(id)
	if e != nil {
		return errTarget
	}
	old, e := parsePlugin(cur)
	if e != nil {
		return e
	}
	next, e := parsePlugin(want)
	if e != nil || next.Version <= old.Version || old.Source != next.Source || !catalog.ValidPluginSourceURL(old.Source, id) {
		return errTarget
	}
	cache, e := regular(n.path("/tmp/plugins/" + id + ".plg"))
	if e != nil || !bytes.Equal(cache, want) {
		return errTarget
	}
	return nil
}

func (n NativeSoftware) PluginVersion(ctx context.Context, action, key, raw string) (string, error) {
	id, ok := strings.CutPrefix(key, "plugin:")
	if !ok {
		return "", errTarget
	}
	if catalog.SoftwareUpdateCheck(action) {
		return n.updateCheckVersion(action, id)
	}
	if action == localLanguageAdd || action == localLanguageRemove {
		view, err := n.localLanguageState(ctx, action, id)
		return view.generation, err
	}
	if action == nextbootAction {
		v, e := n.nextbootInputs(ctx, id, raw)
		return v.generation, e
	}
	if action == "software.plugin.install_language" {
		return n.languageVersion(id)
	}
	if action == "software.language.update" {
		u, err := n.languageUpdateInputs(id)
		return u.generation, err
	}
	if action == "software.language.remove" {
		return n.languageRemovalVersion(ctx, id)
	}
	v, e := n.Version(ctx, key)
	if e != nil {
		return "", e
	}
	_, b, e := n.manifest(id)
	if e != nil {
		return "", e
	}
	switch action {
	case "software.plugin.install_url":
		m, e := parsePlugin(b)
		if e != nil || !catalog.ValidPluginSourceURL(raw, id) || raw != m.Source {
			return "", errTarget
		}
	case "software.plugin.update", "software.plugins.update_all":
		if e = n.checkCandidate(id, b); e != nil {
			return "", e
		}
	case "software.plugin.reinstall":
		current, err := n.registration(id)
		if err != nil {
			return "", err
		}
		old, err := parsePlugin(current)
		next, ne := parsePlugin(b)
		if err != nil || ne != nil || next.Source != old.Source {
			return "", errTarget
		}
	case "software.plugin.remove", "software.plugins.remove_selected":
		if cur, e := n.registration(id); e != nil || !bytes.Equal(b, cur) {
			return "", errTarget
		}
	}
	return v, nil
}

func (n NativeSoftware) Plugin(ctx context.Context, id string, install bool) (Reference, error) {
	action := "software.plugin.remove"
	if install {
		action = "software.plugin.install"
	}
	return n.ChangePlugin(ctx, action, id, "")
}

func (n NativeSoftware) ChangePlugin(ctx context.Context, action, id, raw string) (Reference, error) {
	if e := authorize(ctx, action, "plugin:"+id); e != nil {
		return Reference{}, e
	}
	if action == nextbootAction {
		return Reference{}, ErrNotApplied
	}
	if _, e := n.PluginVersion(ctx, action, "plugin:"+id, raw); e != nil {
		return Reference{}, ErrNotApplied
	}
	if action == localLanguageAdd || action == localLanguageRemove {
		return n.changeLocalLanguage(ctx, action, id)
	}
	if action == "software.plugin.install_language" {
		return n.installLanguage(ctx, id)
	}
	if action == "software.language.update" {
		return n.updateLanguage(ctx, id)
	}
	if action == "software.language.remove" {
		return n.removeLanguage(ctx, id)
	}
	_, b, e := n.manifest(id)
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	if action == "software.plugin.remove" || action == "software.plugins.remove_selected" {
		if e = n.runSoftwareChange(ctx, pluginTool, "remove", id+".plg"); e != nil {
			return Reference{}, e
		}
		for _, dir := range []string{installed, registered} {
			if _, e = os.Lstat(n.path(filepath.Join(dir, id+".plg"))); !errors.Is(e, os.ErrNotExist) {
				return Reference{}, errTarget
			}
		}
		return Reference{Ref: "removed:" + id + ":" + disk.Hash(b)}, nil
	}
	var previous os.FileInfo
	var flags []string
	link := n.path(filepath.Join(registered, id+".plg"))
	switch action {
	case "software.plugin.reinstall":
		previous, e = os.Lstat(link)
		if e != nil || previous.Mode()&os.ModeSymlink == 0 {
			return Reference{}, ErrNotApplied
		}
		flags = []string{"force"}
	case "software.plugin.install_url":
		if e = n.pluginSource(ctx, raw, id, b); e != nil {
			return Reference{}, e
		}
	case "software.plugin.install", "software.plugin.update", "software.plugins.update_all":
	default:
		return Reference{}, ErrNotApplied
	}
	// A local install of a newer PLG uses the native re-install path. This
	// avoids re-opening a mutable download cache between verification and exec.
	if e = n.stageManifest(ctx, id+".plg", b, pluginTool, flags...); e != nil {
		return Reference{}, e
	}
	if previous != nil {
		// Identical manifest bytes alone cannot distinguish a forced reinstall
		// from a manager that returned success without touching the plugin.
		after, err := os.Lstat(link)
		if err != nil || os.SameFile(previous, after) && previous.ModTime().Equal(after.ModTime()) {
			return Reference{}, errTarget
		}
	}
	actual, e := n.registration(id)
	if e != nil || !bytes.Equal(actual, b) {
		return Reference{}, errTarget
	}
	m, e := parsePlugin(actual)
	if e != nil {
		return Reference{}, e
	}
	return Reference{Ref: id + ":" + m.Version + ":" + disk.Hash(actual)}, nil
}

// Unraid writes these fixed cache files as root. Only the owning account
// may change the directory, and an existing file must have exactly one name.
func protectedPluginCache(path string) error {
	parent := filepath.Dir(path)
	resolved, err := filepath.EvalSymlinks(parent)
	if err != nil || resolved != parent {
		return errTarget
	}
	dir, err := os.Lstat(parent)
	if err != nil || !dir.IsDir() || dir.Mode().Perm()&0022 != 0 || dir.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return errTarget
	}
	st, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0022 != 0 {
		return errTarget
	}
	owner := st.Sys().(*syscall.Stat_t)
	if owner.Uid != uint32(os.Geteuid()) || owner.Nlink != 1 {
		return errTarget
	}
	return nil
}

// Checks refresh a cache, not an approved installation. Bind the installed
// source and the files the manager can replace without running it in preflight.
func (n NativeSoftware) updateCheckVersion(action, id string) (string, error) {
	var source string
	var files []string
	var err error
	if action == "software.language.check_updates" {
		_, source, err = n.languageCheckSource(id)
		files = []string{id + ".xml"}
	} else {
		_, source, err = n.pluginCheckSource(id)
		files = []string{id + ".plg", id + ".plg.invalid"}
	}
	if err != nil {
		return "", err
	}
	for _, name := range files {
		cache, err := (softwareCacheEntry{n, "plugins", name}).read()
		if err != nil {
			return "", err
		}
		source += ":" + cache.generation
	}
	return hash(source), nil
}

func (n NativeSoftware) pluginCheckSource(id string) (pluginMetadata, string, error) {
	old, err := n.registration(id)
	if err != nil {
		return pluginMetadata{}, "", err
	}
	m, err := parsePlugin(old)
	if err != nil || !catalog.ValidPluginSourceURL(m.Source, id) {
		return pluginMetadata{}, "", errTarget
	}
	return m, disk.Hash(old), nil
}

func (n NativeSoftware) CheckPlugin(ctx context.Context, id string) (Fields, error) {
	if err := authorize(ctx, "software.plugin.check_updates", "plugin:"+id); err != nil {
		return Fields{}, err
	}
	m, _, e := n.pluginCheckSource(id)
	if e != nil {
		return Fields{}, ErrNotApplied
	}
	cache := n.path("/tmp/plugins/" + id + ".plg")
	marker := cache + ".invalid"
	if protectedPluginCache(cache) != nil || protectedPluginCache(marker) != nil {
		return Fields{}, ErrNotApplied
	}
	if e = n.runSoftwareChange(ctx, pluginTool, "check", id+".plg"); e != nil {
		return Fields{}, e
	}
	b, e := regular(cache)
	if e != nil {
		return Fields{}, e
	}
	latest, e := parsePlugin(b)
	if e != nil || latest.Name != id || latest.Source != m.Source {
		return Fields{}, errTarget
	}
	v := map[string]string{"id": id, "installed": m.Version, "available": latest.Version, "sha256": disk.Hash(b)}
	// On a failed payload validation the Unraid hook restores the previous
	// cached manifest and reports the rejected version separately.
	if _, statErr := os.Lstat(marker); statErr == nil {
		data, e := regular(marker)
		if e != nil {
			return Fields{}, e
		}
		var rejected struct {
			Version string `json:"version"`
		}
		if json.Unmarshal(data, &rejected) != nil || !pluginRelease.MatchString(rejected.Version) {
			return Fields{}, errTarget
		}
		if rejected.Version > m.Version {
			v["status"] = "validation_failed"
			v["rejected_version"] = rejected.Version
		}
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return Fields{}, statErr
	}
	return Fields{v}, nil
}

// The flash filesystem does not support hard links. Reserve the name
// exclusively and remove only our own partial output on I/O failure.
func publishSoftwareFile(path string, b []byte) error {
	parent := filepath.Dir(path)
	real, e := filepath.EvalSymlinks(parent)
	if e != nil || real != parent {
		return errTarget
	}
	f, e := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return e
	}
	info, statErr := f.Stat()
	_, e = f.Write(b)
	if e == nil {
		e = f.Sync()
	}
	e = errors.Join(e, f.Close(), statErr)
	if e != nil && info != nil {
		if now, statErr := os.Lstat(path); statErr == nil && os.SameFile(info, now) {
			_ = os.Remove(path)
		}
	}
	return e
}
