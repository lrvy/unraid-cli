package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
)

func TestDockerVolumesNative(t *testing.T) {
	ctx := context.Background()
	var active *engineVolume
	calls := 0
	attached := false
	d := fixtureDocker(t, func(r *http.Request) (*http.Response, error) {
		calls++
		switch r.Method + " " + r.URL.Path {
		case "GET /volumes/sample":
			if active == nil {
				return dockerResponse(404, nil), nil
			}
			return dockerResponse(200, active), nil
		case "GET /volumes":
			return dockerResponse(200, map[string]any{"Volumes": []*engineVolume{active}}), nil
		case "POST /volumes/create":
			var v engineVolume
			if e := json.NewDecoder(r.Body).Decode(&v); e != nil {
				t.Fatal(e)
			}
			v.CreatedAt = "2026-01-01T00:00:00Z"
			v.Scope = "local"
			active = &v
			return dockerResponse(201, v), nil
		case "DELETE /volumes/sample":
			if r.URL.Query().Get("force") != "false" {
				t.Fatal("forced volume removal")
			}
			if attached {
				return dockerResponse(409, nil), nil
			}
			active = nil
			return dockerResponse(204, nil), nil
		}
		t.Fatal(r.Method, r.URL.Path)
		return nil, nil
	})
	act := func(verb, version string) (Reference, error) {
		op := "docker.volume." + verb
		return d.ChangeVolume(WithGrant(ctx, op, []string{"volume:sample"}), op, "sample", version)
	}
	if _, e := d.ChangeVolume(ctx, "docker.volume.create", "sample", "x"); !errors.Is(e, ErrNotApplied) || calls != 0 {
		t.Fatal("missing volume grant")
	}
	v, e := d.VolumeVersion(ctx, "sample", true)
	if e != nil {
		t.Fatal(e)
	}
	ref, e := act("create", v)
	if e != nil || ref.Ref == "" {
		t.Fatal(ref, e)
	}
	for _, target := range []string{"", "sample"} {
		result, e := d.Volumes(ctx, target)
		if e != nil || len(result.Items) != 1 || result.Items[0].Name != "sample" {
			t.Fatal(result, e)
		}
	}
	v, e = d.VolumeVersion(ctx, "sample", false)
	if e != nil {
		t.Fatal(e)
	}
	active.CreatedAt = "2026-01-02T00:00:00Z"
	if _, e = act("remove", v); !errors.Is(e, ErrNotApplied) || active == nil {
		t.Fatal("removed replacement")
	}
	v, e = d.VolumeVersion(ctx, "sample", false)
	if e != nil {
		t.Fatal(e)
	}
	attached = true
	if _, e = act("remove", v); e == nil || active == nil {
		t.Fatal("removed attached volume")
	}
	attached = false
	ref, e = act("remove", v)
	if e != nil || ref.Ref != "absent:sample" || active != nil {
		t.Fatal(ref, e)
	}
}
