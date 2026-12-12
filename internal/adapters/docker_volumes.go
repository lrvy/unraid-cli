package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"
)

// Docker volumes have named, mutable handles. Bind the Engine's creation time,
// driver, labels and options to the plan. Never force removal of a used volume.
type engineVolume struct {
	Name, Driver, Scope, CreatedAt string
	Labels, Options                map[string]string
}
type DockerVolume struct {
	Name    string `json:"name"`
	Driver  string `json:"driver"`
	Scope   string `json:"scope"`
	Created string `json:"created_at"`
}

func (v engineVolume) output() (DockerVolume, error) {
	if !dockerName.MatchString(v.Name) || v.Driver == "" || v.Scope == "" {
		return DockerVolume{}, errTarget
	}
	if _, e := time.Parse(time.RFC3339Nano, v.CreatedAt); e != nil {
		return DockerVolume{}, errTarget
	}
	return DockerVolume{v.Name, v.Driver, v.Scope, v.CreatedAt}, nil
}
func (d *Docker) volume(ctx context.Context, name string) (engineVolume, error) {
	var v engineVolume
	if !dockerName.MatchString(name) {
		return v, errTarget
	}
	r, e := d.engine(ctx, http.MethodGet, "/volumes/"+name, nil)
	if e != nil {
		return v, e
	}
	defer r.Body.Close()
	if e = json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&v); e != nil {
		return v, e
	}
	if v.Name != name {
		return v, errTarget
	}
	_, e = v.output()
	return v, e
}
func (d *Docker) Volumes(ctx context.Context, selector string) (List[DockerVolume], error) {
	out := List[DockerVolume]{Items: []DockerVolume{}}
	if selector != "" {
		v, e := d.volume(ctx, selector)
		if e != nil {
			return out, e
		}
		row, e := v.output()
		if e == nil {
			out.Items = append(out.Items, row)
		}
		return out, e
	}
	r, e := d.engine(ctx, http.MethodGet, "/volumes", nil)
	if e != nil {
		return out, e
	}
	defer r.Body.Close()
	var list struct {
		Volumes  []engineVolume
		Warnings []string
	}
	if e = json.NewDecoder(io.LimitReader(r.Body, 16<<20)).Decode(&list); e != nil {
		return out, e
	}
	if len(list.Warnings) != 0 {
		return out, errors.New("volume inventory incomplete")
	}
	for _, v := range list.Volumes {
		row, e := v.output()
		if e != nil {
			return List[DockerVolume]{}, e
		}
		out.Items = append(out.Items, row)
	}
	return out, nil
}
func (d *Docker) VolumeVersion(ctx context.Context, name string, create bool) (string, error) {
	v, e := d.volume(ctx, name)
	if create && errors.Is(e, errEngineAbsent) {
		return hash("absent:" + name), nil
	}
	if e != nil || create {
		return "", errTarget
	}
	b, _ := json.Marshal(v)
	return hash(string(b)), nil
}
func (d *Docker) ChangeVolume(ctx context.Context, action, name, approved string) (Reference, error) {
	if !dockerName.MatchString(name) || authorize(ctx, action, "volume:"+name) != nil {
		return Reference{}, ErrNotApplied
	}
	version, e := d.VolumeVersion(ctx, name, action == "docker.volume.create")
	if e != nil || version == "" || version != approved {
		return Reference{}, ErrNotApplied
	}
	switch action {
	case "docker.volume.create":
		// A create on an existing name can silently return the old volume. Attach
		// a unique label and require it on readback to prove this creation.
		marker := hash(name + ":" + time.Now().UTC().Format(time.RFC3339Nano))
		const label = "io.github.lrvy.unraid-cli.volume"
		b, _ := json.Marshal(map[string]any{"Name": name, "Driver": "local", "Labels": map[string]string{label: marker}})
		r, e := d.engine(ctx, http.MethodPost, "/volumes/create", bytes.NewReader(b))
		if e != nil {
			return Reference{}, e
		}
		r.Body.Close()
		v, e := d.volume(ctx, name)
		if e != nil || v.Driver != "local" || v.Scope != "local" || v.Labels[label] != marker {
			return Reference{}, errTarget
		}
		return Reference{Ref: marker}, nil
	case "docker.volume.remove":
		r, e := d.engine(ctx, http.MethodDelete, "/volumes/"+name+"?force=false", nil)
		if e != nil {
			return Reference{}, e
		}
		r.Body.Close()
		if _, e = d.volume(ctx, name); !errors.Is(e, errEngineAbsent) {
			return Reference{}, errTarget
		}
		return Reference{Ref: "absent:" + name}, nil
	default:
		return Reference{}, ErrNotApplied
	}
}
