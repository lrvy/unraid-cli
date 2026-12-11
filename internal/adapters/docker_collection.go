package adapters

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
)

func (d *Docker) dockerOrder() (map[string]int, error) {
	path := d.localPath("/boot/config/plugins/dockerMan/userprefs.cfg")
	if _, e := os.Lstat(path); errors.Is(e, os.ErrNotExist) {
		return nil, nil
	}
	b, ok, e := dockerFile(path)
	if e != nil || !ok {
		return nil, errTarget
	}
	prefs := map[string]int{}
	for key, name := range parseINI(string(b))[""] {
		order, e := strconv.Atoi(key)
		if e != nil || order < 0 || !dockerName.MatchString(name) {
			return nil, errTarget
		}
		prefs[name] = order
	}
	return prefs, nil
}

// LifecycleCollection mirrors the Docker page's state selection. It excludes
// the host-network Tailscale container from Start All, as DockerMan does.
func (d *Docker) LifecycleCollection(ctx context.Context, verb string) ([]Container, error) {
	if verb == "update" {
		return d.dockerUpdates(ctx)
	}
	wanted := map[string]string{"start": "exited", "stop": "running", "pause": "running", "unpause": "paused"}[verb]
	if wanted == "" {
		return nil, errTarget
	}
	r, e := d.engine(ctx, http.MethodGet, "/containers/json?all=true", nil)
	if e != nil {
		return nil, e
	}
	defer r.Body.Close()
	var items []struct {
		ID, State, Command string
		Names              []string
		HostConfig         struct{ NetworkMode string }
	}
	if e = json.NewDecoder(io.LimitReader(r.Body, 16<<20)).Decode(&items); e != nil {
		return nil, e
	}
	prefs, e := d.dockerOrder()
	if e != nil {
		return nil, e
	}
	names := map[string]string{}
	var list []Container
	seen := map[string]bool{}
	// Use immutable full IDs for both dispatch and receipts. Sorting makes set
	// membership changes detectable irrespective of the Engine listing order.
	for _, item := range items {
		if item.State != wanted || verb == "start" && item.HostConfig.NetworkMode == "host" && strings.TrimSpace(item.Command) == "/opt/unraid/tailscale" {
			continue
		}
		id := item.ID
		if !fullContainerID.MatchString(id) || seen[id] {
			return nil, errTarget
		}
		seen[id] = true
		for _, entry := range item.Names {
			n := strings.TrimPrefix(entry, "/")
			if dockerName.MatchString(n) {
				names[id] = n
				break
			}
		}
		c, e := d.Inspect(ctx, id)
		if e != nil || c.State != wanted {
			return nil, errTarget
		}
		list = append(list, c)
	}
	slices.SortFunc(list, func(a, b Container) int {
		ia, oka := prefs[names[a.ID]]
		ib, okb := prefs[names[b.ID]]
		if !oka {
			ia = 999
		}
		if !okb {
			ib = 999
		}
		order := cmp.Compare(ia, ib)
		if verb != "start" {
			order = -order
		}
		if order != 0 {
			return order
		}
		return cmp.Compare(a.ID, b.ID)
	})
	return list, nil
}
