package server

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/artifacts"
	"github.com/lrvy/unraid-cli/internal/disk"
	"github.com/lrvy/unraid-cli/internal/runs"
)

func (s *Server) version(ctx context.Context, op operation, key string, before map[string]adapters.Container) (string, error) {
	var v adapters.Versioner
	switch op.a.Domain() {
	case "docker":
		c, e := s.Docker.Inspect(ctx, key)
		if e != nil || c.ID != key {
			return "", errors.New("cannot identify container")
		}
		if before != nil {
			before[key] = c
		}
		return c.Version, nil
	case "storage":
		v = s.Storage
	case "shares":
		v = s.Shares
	case "vm":
		v = s.VMs
	case "identity":
		v = s.Identity
	case "software":
		v = s.Software
	case "network":
		v = s.Network
	case "system":
		v = s.System
	}
	if v == nil {
		return "", errors.New("no native version source")
	}
	version, e := v.Version(ctx, key)
	if e != nil || version == "" {
		return "", errors.New("missing target version")
	}
	return s.Backend + ":" + version, nil
}

// Do not trust collection adapters to enforce scope on their output. In
// particular a stale/misconfigured adapter must not leak a sibling's data.
func scopedList[T any](ctx context.Context, id string, load func(context.Context, string) (adapters.List[T], error), key func(T) string) (adapters.List[T], error) {
	list, e := load(ctx, id)
	if e == nil && id != "" {
		for _, row := range list.Items {
			if key(row) != id {
				return adapters.List[T]{}, errors.New("collection scope mismatch")
			}
		}
	}
	return list, e
}
func nameOf(s string) string { return s }
func (s *Server) domainRead(ctx context.Context, op operation) (any, error) {
	id, _ := op.input["target"].(string)
	switch op.a.ID {
	case "storage.array.status.get":
		return s.Storage.Array(ctx)
	case "storage.disk.list.get":
		return scopedList(ctx, id, s.Storage.Disks, func(d adapters.Disk) string { return d.ID })
	case "storage.parity.status":
		return s.Storage.Parity(ctx)
	case "shares.list.get":
		return scopedList(ctx, id, s.Shares.Names, nameOf)
	case "shares.config.get":
		return s.Shares.Config(ctx, id)
	case "shares.files.list":
		path, _ := op.input["path"].(string)
		if path == "" {
			path = "."
		}
		return s.Shares.Files(ctx, id, path)
	case "vm.list.get":
		return scopedList(ctx, id, s.VMs.Domains, nameOf)
	case "network.interfaces.get":
		return s.Network.Interfaces(ctx)
	case "network.settings.get":
		return s.Network.Settings(ctx)
	case "network.routes.get":
		return s.Network.Routes(ctx)
	case "identity.users.get":
		return scopedList(ctx, id, s.Identity.Users, nameOf)
	case "software.plugins.get":
		return scopedList(ctx, id, s.Software.Plugins, nameOf)
	case "software.os_update.check":
		return s.Software.OSUpdate(ctx)
	case "hardware.sensors.get":
		return s.Hardware.Sensors(ctx)
	case "hardware.usb.get":
		return s.Hardware.USB(ctx)
	case "hardware.ups.get":
		return s.Hardware.UPS(ctx)
	case "system.time.get":
		return s.System.Time(ctx)
	case "system.notifications.list":
		return s.System.Notifications(ctx)
	case "system.diagnostics.export":
		d, e := s.System.Diagnostics(ctx)
		if e != nil {
			return nil, e
		}
		m := artifacts.Meta{ID: disk.ID(), Owner: op.sub.ID, Action: op.a.ID, Target: "host", Filename: d.Filename, Expires: s.Now().Add(s.TTL)}
		return m, s.artifacts.Put(m, d.Bytes)
	default:
		return nil, errors.New("missing read handler")
	}
}
func (s *Server) change(ctx context.Context, op operation) (adapters.Reference, error) {
	id, _ := op.input["target"].(string)
	start := strings.HasSuffix(op.a.ID, ".start")
	switch op.a.ID {
	case "storage.pool.maintenance.start", "storage.pool.maintenance.stop":
		return s.Storage.Maintenance(ctx, id, start)
	case "storage.parity.start", "storage.parity.stop":
		return s.Storage.ChangeParity(ctx, start)
	case "shares.config.update":
		m := map[string]string{}
		for k, v := range op.input {
			if k != "target" {
				m[k] = v.(string)
			}
		}
		return s.Shares.Update(ctx, id, m)
	case "vm.lifecycle.start", "vm.lifecycle.stop":
		return s.VMs.Lifecycle(ctx, id, start)
	case "vm.snapshot.create":
		return s.VMs.Snapshot(ctx, id, op.input["name"].(string))
	case "network.settings.update":
		return s.Network.Hostname(ctx, op.input["hostname"].(string))
	case "identity.share_access.update":
		var shares []string
		for _, v := range op.input["shares"].([]any) {
			shares = append(shares, v.(string))
		}
		return s.Identity.ShareAccess(ctx, id, shares, op.input["access"].(string))
	case "identity.credential.set":
		secret, ok := s.vault.take(op.input["credential_ref"].(string), op.sub.ID, op.a.ID, op.targets[0], s.Now())
		if !ok {
			return adapters.Reference{}, adapters.ErrNotApplied
		}
		return s.Identity.Credential(ctx, id, secret, func(value string) adapters.Reference {
			now := s.Now()
			expires := now.Add(s.TTL)
			ref := s.vault.put(credential{op.sub.ID, op.a.ID, op.targets[0], value, expires}, now)
			return adapters.Reference{Ref: ref, ExpiresAt: &expires}
		})
	case "software.plugin.install", "software.plugin.remove":
		return s.Software.Plugin(ctx, id, strings.HasSuffix(op.a.ID, ".install"))
	case "system.time.set":
		t, e := time.Parse(time.RFC3339, op.input["time"].(string))
		if e != nil {
			return adapters.Reference{}, e
		}
		return s.System.SetTime(ctx, t)
	case "system.notifications.send":
		return s.System.Send(ctx, op.input["message"].(string))
	default:
		return adapters.Reference{}, errors.New("missing write handler")
	}
}

// Multi-resource changes are dispatched once, never in the per-container loop.
func (s *Server) executeDomain(w http.ResponseWriter, ctx context.Context, op operation, rec runs.Run) {
	ctx = adapters.WithGrant(ctx, op.a.ID, op.targets)
	ref, e := s.change(ctx, op)
	status := "unknown"
	var evidence any
	if e == nil && ref.Ref != "" {
		status = "succeeded"
		evidence = ref
	} else if errors.Is(e, adapters.ErrNotApplied) {
		status = "failed"
	}
	for _, key := range op.targets {
		rec.Results = append(rec.Results, runs.Result{Target: key, Status: status, Evidence: evidence})
	}
	rec.Status = status
	if s.runs.Save(rec) != nil {
		internal(w)
		return
	}
	actionReply(w, op.a, rec)
}
