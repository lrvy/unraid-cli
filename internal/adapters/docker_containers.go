package adapters

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strings"
)

var engineContainerID = regexp.MustCompile("^[0-9a-f]{64}$")

// DockerContainer is one row of the Engine container inventory.
type DockerContainer struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Image  string `json:"image"`
	State  string `json:"state"`
	Status string `json:"status"`
}

// Containers lists every container known to the Engine (running and stopped).
// The inventory is host-scoped: it ignores any target and always returns all.
func (d *Docker) Containers(ctx context.Context) (List[DockerContainer], error) {
	out := List[DockerContainer]{Items: []DockerContainer{}}
	r, e := d.engine(ctx, http.MethodGet, "/containers/json?all=true", nil)
	if e != nil {
		return out, e
	}
	defer r.Body.Close()
	var rows []struct {
		ID     string   `json:"Id"`
		Names  []string `json:"Names"`
		Image  string   `json:"Image"`
		State  string   `json:"State"`
		Status string   `json:"Status"`
	}
	if e = json.NewDecoder(io.LimitReader(r.Body, 16<<20)).Decode(&rows); e != nil {
		return out, e
	}
	for _, row := range rows {
		if !engineContainerID.MatchString(row.ID) {
			return List[DockerContainer]{}, errTarget
		}
		name := ""
		if len(row.Names) > 0 {
			name = strings.TrimPrefix(row.Names[0], "/")
		}
		out.Items = append(out.Items, DockerContainer{ID: row.ID, Name: name, Image: row.Image, State: row.State, Status: row.Status})
	}
	return out, nil
}
