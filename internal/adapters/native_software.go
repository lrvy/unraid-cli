package adapters

import (
	"bytes"
	"context"
	"encoding/xml"
	"github.com/lrvy/unraid-cli/internal/disk"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// The administrator approves individual local files at startup, not arbitrary
// caller-supplied paths or future files created under an approved directory.
type ApprovedPlugin struct{ Path, SHA256 string }
type NativeSoftware struct{ Approved map[string]ApprovedPlugin }

func ApprovePlugins(paths []string) (map[string]ApprovedPlugin, error) {
	m := map[string]ApprovedPlugin{}
	for _, p := range paths {
		if !filepath.IsAbs(p) || filepath.Clean(p) != p {
			return nil, errTarget
		}
		id, ok := strings.CutSuffix(filepath.Base(p), ".plg")
		if !ok || !safe(id) || m[id].Path != "" {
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

const installed = "/boot/config/plugins"

func (n NativeSoftware) Plugins(ctx context.Context, id string) (List[string], error) {
	return listNames(installed, ".plg", id)
}
func (n NativeSoftware) manifest(id string) (string, []byte, error) {
	approved, ok := n.Approved[id]
	if !ok || !safe(id) {
		return "", nil, errTarget
	}
	p := approved.Path
	b, e := regular(p)
	if e != nil || disk.Hash(b) != approved.SHA256 {
		return "", nil, errTarget
	}
	var manifest struct {
		XMLName xml.Name
		Name    string `xml:"name,attr"`
	}
	dec := xml.NewDecoder(bytes.NewReader(b))
	dec.Strict = false
	// Unraid PLGs commonly declare name="&name;" in their internal DTD.
	// Resolve only a literal name (never load external entities).
	dec.Entity = map[string]string{}
	re := regexp.MustCompile(`<!ENTITY\s+name\s+["']([A-Za-z0-9_.-]+)["']\s*>`)
	if match := re.FindSubmatch(b); match != nil {
		dec.Entity["name"] = string(match[1])
	}
	if dec.Decode(&manifest) != nil || !strings.EqualFold(manifest.XMLName.Local, "PLUGIN") || manifest.Name != id {
		return "", nil, errTarget
	}
	return p, b, nil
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
	p := filepath.Join(installed, id+".plg")
	if _, e = os.Lstat(p); os.IsNotExist(e) {
		return hash("absent:" + disk.Hash(b)), nil
	}
	i, e := regular(p)
	return hash(disk.Hash(b) + disk.Hash(i)), e
}
func (n NativeSoftware) Plugin(ctx context.Context, id string, install bool) (Reference, error) {
	if e := authorize(ctx, map[bool]string{true: "software.plugin.install", false: "software.plugin.remove"}[install], "plugin:"+id); e != nil {
		return Reference{}, e
	}
	p, b, e := n.manifest(id)
	if e != nil {
		return Reference{}, e
	}
	op := "install"
	reg := filepath.Join(installed, id+".plg")
	if !install {
		op = "remove"
		i, e := regular(reg)
		if e != nil || !bytes.Equal(i, b) {
			return Reference{}, errTarget
		}
		// Run only the explicitly approved path, including on removal.
	}
	if _, e = command(ctx, "/usr/local/sbin/plugin", op, p); e != nil {
		return Reference{}, e
	}
	if install {
		i, e := regular(reg)
		if e != nil || !bytes.Equal(i, b) {
			return Reference{}, errTarget
		}
	} else if _, e = os.Lstat(reg); !os.IsNotExist(e) {
		return Reference{}, errTarget
	}
	return Reference{Ref: op + ":" + disk.Hash(b)}, nil
}
func (NativeSoftware) OSUpdate(context.Context) (Fields, error) {
	s, e := file("/etc/unraid-version")
	if e != nil {
		return Fields{}, e
	}
	out := Fields{map[string]string{"installed": parseINI(s)[""]["version"], "status": "no cached update"}}
	if b, e := regular("/boot/config/plugins/unRAIDServer/unRAIDServer.plg"); e == nil {
		var p struct {
			Version string `xml:"version,attr"`
		}
		dec := xml.NewDecoder(bytes.NewReader(b))
		dec.Strict = false
		if e = dec.Decode(&p); e != nil {
			return Fields{}, e
		}
		out.Values["cached_version"] = p.Version
		out.Values["status"] = "cached manifest"
	}
	return out, nil
}
