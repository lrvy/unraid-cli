package adapters

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"

	"github.com/lrvy/unraid-cli/internal/disk"
)

const dockerTemplates = "/boot/config/plugins/dockerMan/templates-user"
const dockerAutostart = "/var/lib/docker/unraid-autostart"

var dockerName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,126}$`)

func (d *Docker) localPath(path string) string { return filepath.Join(d.root, path) }

// Preserve absence separately from an empty file and reject symlinks.
func dockerFile(path string) ([]byte, bool, error) {
	parent, e := filepath.EvalSymlinks(filepath.Dir(path))
	if e != nil || parent != filepath.Dir(path) {
		return nil, false, errTarget
	}
	f, e := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(e, os.ErrNotExist) {
		return nil, false, nil
	}
	if e != nil {
		return nil, false, e
	}
	defer f.Close()
	info, e := f.Stat()
	if e != nil || !info.Mode().IsRegular() || info.Size() > 4<<20 {
		return nil, false, errTarget
	}
	b, e := io.ReadAll(io.LimitReader(f, (4<<20)+1))
	if e != nil || len(b) > 4<<20 {
		return nil, false, errTarget
	}
	return b, true, nil
}
func (d *Docker) containerName(ctx context.Context, id string) (string, error) {
	var v struct{ ID, Name string }
	if e := d.getJSON(ctx, id, "json", &v); e != nil {
		return "", e
	}
	name := strings.TrimPrefix(v.Name, "/")
	if v.ID != id || !dockerName.MatchString(name) {
		return "", errTarget
	}
	return name, nil
}
func (d *Docker) AutostartVersion(ctx context.Context, id string) (string, error) {
	name, e := d.containerName(ctx, id)
	if e != nil {
		return "", e
	}
	b, present, e := dockerFile(d.localPath(dockerAutostart))
	if e != nil {
		return "", e
	}
	return hash(id + ":" + name + ":" + strconv.FormatBool(present) + ":" + string(b)), nil
}
func (d *Docker) SetAutostart(ctx context.Context, id string, enabled bool, wait int) (Reference, error) {
	if authorize(ctx, "docker.autostart.update", id) != nil || wait < 0 || wait > 86400 || (!enabled && wait != 0) {
		return Reference{}, ErrNotApplied
	}
	name, e := d.containerName(ctx, id)
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	path := d.localPath(dockerAutostart)
	b, present, e := dockerFile(path)
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	entry := name
	if wait != 0 {
		entry += " " + strconv.Itoa(wait)
	}
	var rows []string
	found := false
	for _, line := range strings.Split(strings.TrimSuffix(string(b), "\n"), "\n") {
		if line == "" {
			continue
		}
		v := strings.Fields(line)
		if len(v) == 0 || v[0] != name {
			rows = append(rows, line)
			continue
		}
		if found {
			return Reference{}, ErrNotApplied
		}
		found = true
		if enabled {
			rows = append(rows, entry)
		}
	}
	if !found && enabled {
		rows = append(rows, entry)
	}
	var written []byte
	if len(rows) > 0 {
		written = []byte(strings.Join(rows, "\n") + "\n")
		if !bytes.Equal(b, written) {
			e = disk.Write(path, written)
		}
	} else if present {
		e = os.Remove(path)
	}
	if e != nil {
		return Reference{}, e
	}
	actual, exists, e := dockerFile(path)
	if e != nil || exists != (len(rows) > 0) || !bytes.Equal(actual, written) {
		return Reference{}, errTarget
	}
	current, e := d.containerName(ctx, id)
	if e != nil || current != name {
		return Reference{}, errTarget
	}
	return Reference{Ref: hash(id + ":" + name + ":" + string(actual))}, nil
}

// The first user template may precede DockerMan's configuration directories.
// Require a real flash plugin directory and accept only missing fixed suffixes.
func (d *Docker) userTemplateDir(create bool) (bool, error) {
	base := d.localPath("/boot/config/plugins")
	real, err := filepath.EvalSymlinks(base)
	if err != nil || real != base {
		return false, errTarget
	}
	for _, part := range []string{"dockerMan", "templates-user"} {
		base = filepath.Join(base, part)
		info, err := os.Lstat(base)
		if errors.Is(err, os.ErrNotExist) {
			if !create {
				return false, nil
			}
			if err = os.Mkdir(base, 0700); err != nil && !errors.Is(err, os.ErrExist) {
				return false, err
			}
			info, err = os.Lstat(base)
		}
		if err != nil || !info.IsDir() {
			return false, errTarget
		}
	}
	return true, nil
}

func (d *Docker) templateFile(name string) (string, error) {
	if !dockerName.MatchString(name) {
		return "", errTarget
	}
	return filepath.Join(d.localPath(dockerTemplates), "my-"+name+".xml"), nil
}

type userTemplate struct {
	XMLName       xml.Name `xml:"Container"`
	Version       string   `xml:"version,attr"`
	Name          string
	Repository    string
	Network       string
	CPUset        *string          `xml:"CPUset,omitempty"`
	Memory        *string          `xml:"Memory,omitempty"`
	WebUI         *string          `xml:"WebUI,omitempty"`
	Icon          *string          `xml:"Icon,omitempty"`
	ExtraParams   *string          `xml:"ExtraParams,omitempty"`
	PostArgs      *string          `xml:"PostArgs,omitempty"`
	Configuration []templateConfig `xml:"Config,omitempty"`
}

func (d *Docker) Templates(_ context.Context, selector string) (List[string], error) {
	out := List[string]{Items: []string{}}
	present, e := d.userTemplateDir(false)
	if e != nil {
		return out, e
	}
	if !present {
		if selector != "" {
			return out, errTarget
		}
		return out, nil
	}
	if selector != "" {
		path, e := d.templateFile(selector)
		if e != nil {
			return out, e
		}
		_, present, e := dockerFile(path)
		if e != nil || !present {
			return out, errTarget
		}
		out.Items = append(out.Items, selector)
		return out, nil
	}
	entries, e := os.ReadDir(d.localPath(dockerTemplates))
	if e != nil {
		return out, e
	}
	for _, f := range entries {
		name, ok := strings.CutPrefix(f.Name(), "my-")
		if !ok {
			continue
		}
		name, ok = strings.CutSuffix(name, ".xml")
		if ok && f.Type().IsRegular() && dockerName.MatchString(name) {
			out.Items = append(out.Items, name)
		}
	}
	return out, nil
}
func (d *Docker) TemplateVersion(_ context.Context, name string) (string, error) {
	path, e := d.templateFile(name)
	if e != nil {
		return "", e
	}
	var b []byte
	exists, e := d.userTemplateDir(false)
	if e == nil && exists {
		b, exists, e = dockerFile(path)
	}
	if e != nil {
		return "", e
	}
	return templateGeneration(name, exists, b), nil
}

func (d *Docker) DeleteTemplate(ctx context.Context, name string) (Reference, error) {
	if authorize(ctx, "docker.template.delete", "template:"+name) != nil {
		return Reference{}, ErrNotApplied
	}
	path, e := d.templateFile(name)
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	b, present, e := dockerFile(path)
	if e != nil || !present {
		return Reference{}, ErrNotApplied
	}
	var tmpl userTemplate
	if xml.Unmarshal(b, &tmpl) != nil || tmpl.Name != name || !dockerName.MatchString(tmpl.Name) {
		return Reference{}, ErrNotApplied
	}
	r, e := d.engine(ctx, http.MethodGet, "/containers/"+url.PathEscape(tmpl.Name)+"/json", nil)
	if r != nil {
		r.Body.Close()
	}
	if !errors.Is(e, errEngineAbsent) {
		return Reference{}, ErrNotApplied
	}
	if e = os.Remove(path); e != nil {
		return Reference{}, e
	}
	_, present, e = dockerFile(path)
	if e != nil || present {
		return Reference{}, errTarget
	}
	return Reference{Ref: "absent:" + name}, nil
}
