package adapters

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"strconv"
	"strings"

	"github.com/lrvy/unraid-cli/internal/catalog"
	"github.com/lrvy/unraid-cli/internal/disk"
)

type templateField struct{ tag, kind, target, mode string }

func configField(kind, target, mode string) templateField {
	kind = strings.ToLower(kind)
	switch kind {
	case "port":
		if mode == "" {
			mode = "tcp"
		}
	case "path", "device":
		// DockerMan records the mount/device mode on the Config element;
		// it is part of the entry identity used for in-place upserts.
		mode = strings.ToLower(mode)
	default:
		mode = ""
	}
	return templateField{"Config", kind, target, strings.ToLower(mode)}
}

type templateValue struct {
	field       templateField
	value       string
	requireMask bool
}

type templateNode struct {
	body, closing, end int
	simple, masked     bool
}

type templateElement struct {
	XMLName xml.Name
	Attrs   []xml.Attr `xml:",any,attr"`
	Text    string     `xml:",chardata"`
}

func (v templateValue) element() ([]byte, error) {
	f := v.field
	el := templateElement{XMLName: xml.Name{Local: f.tag}, Text: v.value}
	if f.tag == "Config" {
		kind := map[string]string{"variable": "Variable", "label": "Label", "port": "Port", "path": "Path", "device": "Device"}[f.kind]
		attrs := [][2]string{
			{"Name", f.target}, {"Target", f.target}, {"Default", ""}, {"Mode", f.mode},
			{"Description", ""}, {"Type", kind}, {"Display", "always"}, {"Required", "false"},
			{"Mask", strconv.FormatBool(f.kind == "variable")},
		}
		if f.kind == "path" || f.kind == "device" {
			// DockerMan writes the selected value into the editable Value,
			// so an untouched template still materialises the mount.
			attrs[2][1] = v.value
		}
		for _, a := range attrs {
			el.Attrs = append(el.Attrs, xml.Attr{Name: xml.Name{Local: a[0]}, Value: a[1]})
		}
	}
	return xml.Marshal(el)
}

// The caller has passed the catalog schema and cross-field validation.
func templateValues(input map[string]any, secrets map[string]string) ([]templateValue, error) {
	var values []templateValue
	for _, pair := range [][2]string{
		{"repository", "Repository"}, {"network", "Network"}, {"cpuset", "CPUset"},
		{"memory", "Memory"}, {"webui", "WebUI"}, {"icon", "Icon"},
		{"extra_params", "ExtraParams"}, {"post_args", "PostArgs"},
	} {
		value, ok := input[pair[0]].(string)
		if !ok {
			continue
		}
		switch pair[0] {
		case "cpuset":
			if _, err := cpuList(value); err != nil {
				return nil, err
			}
		case "memory":
			if _, err := templateMemoryBytes(value); err != nil {
				return nil, err
			}
		}
		values = append(values, templateValue{field: templateField{tag: pair[1]}, value: value})
	}
	rows, _ := input["config"].([]any)
	for _, item := range rows {
		row := item.(map[string]any)
		mode, _ := row["mode"].(string)
		value, _ := row["value"].(string)
		ref, sensitive := row["credential_ref"].(string)
		if sensitive {
			var found bool
			value, found = secrets[ref]
			if !found || !catalog.ValidTemplateText(value) {
				return nil, errTarget
			}
		}
		values = append(values, templateValue{field: configField(row["type"].(string), row["target"].(string), mode), value: value, requireMask: sensitive})
	}
	return values, nil
}

// Locate direct children of a single unqualified Container. Keep byte offsets
// for selected text and ignore extension subtrees, comments and formatting.
func templateNodes(data []byte, name string, wanted map[templateField]bool) (map[templateField]templateNode, int, error) {
	nodes := map[templateField]templateNode{}
	dec := xml.NewDecoder(bytes.NewReader(data))
	rootEnd := -1
	var depth, names int
	var version string
	legacy := map[string]bool{}
	for f := range wanted {
		if f.tag != "Config" {
			continue
		}
		tag := map[string]string{"variable": "Environment", "label": "Labels", "port": "Networking"}[f.kind]
		legacy[tag] = true
	}
	var field templateField
	var node templateNode
	var nameText strings.Builder
	for {
		offset := int(dec.InputOffset())
		token, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, 0, errTarget
		}
		switch el := token.(type) {
		case xml.StartElement:
			depth++
			switch depth {
			case 1:
				if el.Name != (xml.Name{Local: "Container"}) || rootEnd >= 0 {
					return nil, 0, errTarget
				}
				for _, attr := range el.Attr {
					if attr.Name == (xml.Name{Local: "version"}) {
						version = attr.Value
					}
				}
			case 2:
				// xmlToVar appends legacy v1 entries after v2 Config entries.
				// An upsert must not leave two competing definitions.
				if el.Name.Space == "" && version != "2" && legacy[el.Name.Local] {
					return nil, 0, errTarget
				}
				field = templateField{tag: el.Name.Local}
				node = templateNode{body: int(dec.InputOffset()), simple: true}
				if field.tag == "Config" {
					attrs, err := templateAttributes(el.Attr)
					if err != nil {
						return nil, 0, err
					}
					field = configField(attrs["Type"], attrs["Target"], attrs["Mode"])
					node.masked = attrs["Mask"] == "true"
				}
				if el.Name.Space != "" && (wanted[field] || field.tag == "Name") {
					return nil, 0, errTarget
				}
				if field.tag == "Name" {
					nameText.Reset()
				}
			default:
				node.simple = false
			}
		case xml.EndElement:
			if depth == 2 {
				if field.tag == "Name" {
					names++
					if !node.simple || nameText.String() != name {
						return nil, 0, errTarget
					}
				}
				if wanted[field] {
					if _, dup := nodes[field]; dup || !node.simple {
						return nil, 0, errTarget
					}
					node.closing, node.end = offset, int(dec.InputOffset())
					nodes[field] = node
				}
			}
			if depth == 1 {
				rootEnd = offset
			}
			depth--
		case xml.CharData:
			if depth == 0 && len(bytes.TrimSpace(el)) > 0 {
				return nil, 0, errTarget
			}
			if depth == 2 && field.tag == "Name" {
				nameText.Write(el)
			}
		case xml.Directive:
			return nil, 0, errTarget
		case xml.Comment, xml.ProcInst:
			if depth >= 2 {
				node.simple = false
			}
		}
	}
	if rootEnd < 0 || names != 1 {
		return nil, 0, errTarget
	}
	return nodes, rootEnd, nil
}

func patchTemplate(data []byte, name string, values []templateValue) ([]byte, error) {
	wanted := map[templateField]bool{}
	for _, v := range values {
		wanted[v.field] = true
	}
	nodes, rootEnd, err := templateNodes(data, name, wanted)
	if err != nil {
		return nil, err
	}
	var edits []powerXMLEdit
	var additions bytes.Buffer
	for _, v := range values {
		n, exists := nodes[v.field]
		if !exists {
			b, err := v.element()
			if err != nil {
				return nil, err
			}
			additions.Write(b)
			continue
		}
		if v.requireMask && !n.masked {
			return nil, errTarget
		}
		var text bytes.Buffer
		if err := xml.EscapeText(&text, []byte(v.value)); err != nil {
			return nil, err
		}
		if n.closing == n.end { // synthetic EndElement for a self-closing tag
			if v.value != "" {
				edits = append(edits, powerXMLEdit{n.body - 2, n.body, ">" + text.String() + "</" + v.field.tag + ">"})
			}
		} else {
			edits = append(edits, powerXMLEdit{n.body, n.closing, text.String()})
		}
	}
	if additions.Len() > 0 {
		edits = append(edits, powerXMLEdit{rootEnd, rootEnd, additions.String()})
	}
	return powerXMLChanges(data, edits)
}

func templateGeneration(name string, exists bool, data []byte) string {
	return hash(name + ":" + strconv.FormatBool(exists) + ":" + string(data))
}

func (d *Docker) prepareTemplate(input map[string]any, secrets map[string]string) (string, []byte, error) {
	a, _ := catalog.Find("docker.template", "save")
	if _, err := a.Targets(input); err != nil {
		return "", nil, errTarget
	}
	values, err := templateValues(input, secrets)
	if err != nil {
		return "", nil, err
	}
	name := input["target"].(string)
	path, err := d.templateFile(name)
	if err != nil {
		return "", nil, err
	}
	exists, err := d.userTemplateDir(false)
	var data []byte
	if exists && err == nil {
		data, exists, err = dockerFile(path)
	}
	if err != nil {
		return "", nil, err
	}
	version := templateGeneration(name, exists, data)
	if !exists {
		if input["repository"] == nil || input["network"] == nil {
			return "", nil, errTarget
		}
		data = []byte("<Container version=\"2\"><Name>" + name + "</Name></Container>\n")
	}
	updated, err := patchTemplate(data, name, values)
	if err != nil || len(updated) > 4<<20 {
		return "", nil, errTarget
	}
	return version, updated, nil
}

func (d *Docker) TemplateSaveVersion(_ context.Context, input map[string]any, secrets map[string]string) (string, error) {
	v, _, err := d.prepareTemplate(input, secrets)
	return v, err
}

func (d *Docker) SaveTemplateFields(ctx context.Context, input map[string]any, secrets map[string]string, approved string) (Reference, error) {
	name, _ := input["target"].(string)
	if authorize(ctx, "docker.template.save", "template:"+name) != nil || approved == "" {
		return Reference{}, ErrNotApplied
	}
	version, data, err := d.prepareTemplate(input, secrets)
	if err != nil || version != approved {
		return Reference{}, ErrNotApplied
	}
	if _, err := d.userTemplateDir(true); err != nil {
		return Reference{}, ErrNotApplied
	}
	path, _ := d.templateFile(name)
	previous, exists, err := dockerFile(path)
	if err != nil || templateGeneration(name, exists, previous) != approved {
		return Reference{}, ErrNotApplied
	}
	if !bytes.Equal(previous, data) {
		if err = disk.Write(path, data); err != nil {
			return Reference{}, err
		}
	}
	actual, exists, err := dockerFile(path)
	if err != nil || !exists || !bytes.Equal(actual, data) {
		return Reference{}, errTarget
	}
	return Reference{Ref: disk.Hash(actual)}, nil
}

// SaveTemplate preserves the repository/network adapter entry point.
func (d *Docker) SaveTemplate(ctx context.Context, name, repo, network string) (Reference, error) {
	if authorize(ctx, "docker.template.save", "template:"+name) != nil {
		return Reference{}, ErrNotApplied
	}
	in := map[string]any{"target": name, "repository": repo, "network": network}
	v, err := d.TemplateSaveVersion(ctx, in, nil)
	if err != nil {
		return Reference{}, ErrNotApplied
	}
	return d.SaveTemplateFields(ctx, in, nil, v)
}
