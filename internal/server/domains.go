package server

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/artifacts"
	"github.com/lrvy/unraid-cli/internal/backends/graphql"
	"github.com/lrvy/unraid-cli/internal/catalog"
	"github.com/lrvy/unraid-cli/internal/disk"
	"github.com/lrvy/unraid-cli/internal/runs"
)

func (s *Server) version(ctx context.Context, op operation, key string, before map[string]adapters.Container) (string, error) {
	if catalog.StorageTopologyAction(op.a.ID) {
		version, e := s.Storage.TopologyVersion(ctx, op.a.ID, op.input)
		if e != nil || version == "" {
			msg := "native storage participants changed or unavailable"
			if e != nil {
				msg += ": " + e.Error()
			}
			return "", errors.New(msg)
		}
		return s.Backend + ":" + version, nil
	}
	var v adapters.Versioner
	switch op.a.Domain() {
	case "hardware":
		version, err := s.Hardware.HardwareVersion(ctx, op.a.ID, key, op.input)
		if errors.Is(err, adapters.ErrPinReplacementRequired) {
			return "", errDockerState
		}
		if err != nil || version == "" {
			return "", errors.New("missing hardware target version")
		}
		return s.Backend + ":" + version, nil
	case "docker":
		if strings.HasPrefix(op.a.ID, "docker.containers.") {
			return s.dockerCollectionVersion(ctx, op, key, before)
		}
		if op.a.Target != "container" || op.a.ID == "docker.autostart.update" || op.a.ID == "docker.container.update" || op.a.ID == "docker.container.update_image" {
			return s.dockerVersion(ctx, op)
		}
		c, e := s.Docker.Inspect(ctx, key)
		if e != nil || c.ID != key {
			return "", errors.New("cannot identify container")
		}
		switch op.a.ID {
		case "docker.lifecycle.start":
			if c.BlockedStart {
				return "", errDockerState
			}
		case "docker.container.remove":
			if c.State != "exited" && c.State != "created" {
				return "", errDockerState
			}
		case "docker.container.exec", "docker.lifecycle.pause":
			if c.State != "running" {
				return "", errDockerState
			}
		case "docker.lifecycle.unpause":
			if c.State != "paused" {
				return "", errDockerState
			}
		}
		if before != nil {
			before[key] = c
		}
		return c.Version, nil
	case "storage":
		if catalog.StoragePoolAction(op.a.ID) {
			return s.poolVersion(ctx, op)
		}
		v = s.Storage
	case "shares":
		v = s.Shares
	case "vm":
		if catalog.ExtraVMAction(op.a.ID) {
			switch op.a.ID {
			case "vm.external_snapshot.create", "vm.external_snapshot.revert", "vm.external_snapshot.remove":
				if native, ok := s.VMs.(interface {
					ExternalSnapshotGeneration(context.Context, string, map[string]any) (string, error)
				}); ok {
					// createPlan and checkPlan each start a fresh generation map
					// after authorizing the full resource list.
					if version := op.versions[op.targets[0]]; key != op.targets[0] && version != "" {
						return version, nil
					}
					version, err := native.ExternalSnapshotGeneration(ctx, op.a.ID, op.input)
					if err != nil || version == "" {
						return "", errors.New("missing VM snapshot generation")
					}
					return s.Backend + ":" + version, nil
				}
			}
			version, err := s.VMs.ManageVersion(ctx, op.a.ID, key, op.input)
			if err != nil || version == "" {
				return "", errors.New("missing VM operation generation")
			}
			return s.Backend + ":" + version, nil
		}
		v = s.VMs
	case "identity":
		if isSSOSubject(op.a.ID) || catalog.SSOProviderWrite(op.a.ID) {
			return s.ssoVersion(ctx, op, key)
		}
		v = s.Identity
	case "software":
		v = s.Software
	case "network":
		v = s.Network
	case "system":
		if systemVersioned(op.a.ID) {
			version, e := s.System.SystemVersion(ctx, op.a.ID, key, systemValues(op.input))
			if e != nil || version == "" {
				return "", errors.New("missing system target version")
			}
			return s.Backend + ":" + version, nil
		}
		v = s.System
	}
	if v == nil {
		return "", errors.New("no native version source")
	}
	var version string
	var e error
	switch op.a.ID {
	case catalog.IgnoredReleaseAdd, catalog.IgnoredReleaseRemove, catalog.IgnoredReleaseClear:
		i := op.versions[op.targets[0]]
		if i != "" && key != op.targets[0] {
			return i, nil
		}
		version, e = s.Software.IgnoredVersion(adapters.WithGrant(ctx, op.a.ID, op.targets), op.a.ID, ignoredSelections(op))
	case "software.plugin.download":
		target, _ := op.input["target_version"].(string)
		version, e = s.Software.PluginVersion(ctx, op.a.ID, key, target)
	case "software.plugin.inactive.delete":
		version, e = s.Software.InactiveVersion(ctx, strings.TrimPrefix(key, "plugin:"), op.input["state"].(string), op.input["sha256"].(string))
	case "software.community_apps.install":
		version, e = s.Software.CommunityVersion(ctx, strings.TrimPrefix(key, "package:"))
	case catalog.OSCancel:
		version, e = s.Software.OSCancelVersion(adapters.WithGrant(ctx, op.a.ID, op.targets), op.input["from_version"].(string), op.input["to_version"].(string))
	case catalog.OSPrepare:
		version, e = s.Software.OSPrepareVersion(adapters.WithGrant(ctx, op.a.ID, op.targets), osSelection(op))
	case "software.os_update.refresh":
		version, e = s.Software.OSRefreshVersion(ctx)
	case "software.os_update.apply", "software.os_rollback":
		version, e = s.osApplyVersion(ctx, op)
	case "software.plugin.check_updates", "software.language.check_updates", "software.plugin.install", "software.plugin.remove", "software.plugin.update", "software.plugin.install_url", "software.plugin.install_language", "software.language.remove", "software.language.update", "software.language.local.add", "software.language.local.remove", "software.plugin.reinstall", "software.plugins.update_all", "software.plugins.remove_selected":
		raw, _ := op.input["url"].(string)
		version, e = s.Software.PluginVersion(ctx, op.a.ID, key, raw)
	case catalog.FSCheckStart, catalog.FSCheckCancel:
		mode, _ := op.input["mode"].(string)
		version, e = s.Storage.FSCheckVersion(adapters.WithGrant(ctx, op.a.ID, op.targets), op.a.ID, strings.TrimPrefix(key, "disk:"), mode)
	case "storage.disk.spinup", "storage.disk.spindown":
		version, e = s.Storage.SpinVersion(ctx, key)
	case "storage.array.start", "storage.array.stop", "storage.parity.start", "storage.parity.stop", "storage.parity.pause", "storage.parity.resume":
		version, e = s.Storage.HostStorageVersion(ctx, op.a.ID)
	case "vm.memory.update", "vm.vcpu.update":
		version, e = s.VMs.DefinitionVersion(ctx, key)
	case "identity.ssh_keys.update":
		if key != "user:root" {
			return "keyset:" + key, nil
		}
		version, e = s.Identity.SSHKeyVersion(ctx)
	case "storage.flash.backup.create":
		if e = s.artifacts.FlashDestination(); e == nil {
			version, e = s.Storage.FlashVersion(ctx)
		}
	case "identity.share_access.update":
		version, e = s.Identity.AccessVersion(ctx, key)
	case "identity.registration.install_key":
		version, e = s.Identity.RegistrationVersion(ctx)
	case "identity.apikeys.create", "identity.apikeys.update", "identity.apikeys.delete", "identity.onboarding.complete":
		return s.graphIdentityVersion(ctx, op, key)
	case "identity.users.update":
		version, e = s.userUpdateVersion(ctx, op, key)
	case "identity.users.create", "identity.users.delete", "identity.users.password.set":
		version, e = s.Identity.UserVersion(ctx, op.a.ID, key)
	case "storage.mover.run":
		version, e = s.Storage.MoverVersion(ctx)
	case "storage.disk.settings.update", "storage.disk.smart.test.start", "storage.disk.smart.test.abort", "storage.disk.smart.settings.update", "storage.disk.settings.global.update":
		version, e = s.Storage.DiskAdminVersion(ctx, op.a.ID, key, op.input)
	case "storage.parity.schedule.update", "storage.trim.settings.update":
		version, e = s.Storage.ScheduleVersion(ctx, op.a.ID, op.input)
	case "storage.trim.run":
		version, e = s.Storage.TrimVersion(ctx, op.input["target"].(string))
	case "storage.mover.settings.update":
		version, e = s.Storage.MoverSettingsVersion(ctx)
	case "storage.newperms.apply":
		version, e = s.Storage.NewPermsVersion(ctx, key)
	case "shares.config.update", "shares.create", "shares.delete", "shares.cleanup", "shares.smb.export.update", "shares.nfs.export.update", "shares.global.settings.update", "shares.usage.compute":
		version, e = s.Shares.ShareConfigVersion(ctx, op.a.ID, key, shareSettings(op))
	case "shares.rename":
		version, e = s.Shares.RenameVersion(ctx, key, op.input["target"].(string), op.input["new_name"].(string))
	case "shares.jobs.enqueue", "shares.jobs.start", "shares.jobs.undo":
		r := shareDispatch(op)
		if r.Operation == "mkdir" {
			ctx, r, e = s.mkdirRequest(ctx, op, runs.Run{})
			if e != nil {
				return "", e
			}
		}
		if op.a.ID == shareQueueUndo && r.Operation == "" {
			version, e = s.Shares.QueueVersion(ctx, op.a.ID, queueChange(op))
		} else {
			version, e = s.Shares.QueueDispatchVersion(ctx, op.a.ID, key, r)
		}
	case "shares.jobs.cancel":
		version, e = s.Shares.JobVersion(ctx, op.input["job"].(string))
	case "shares.directory.create":
		version, e = s.Shares.DirectoryVersion(ctx, op.input["target"].(string), op.input["path"].(string))
	case "shares.file.write", "shares.file.delete", "shares.file.copy", "shares.file.rename", "shares.file.permissions.update":
		version, e = s.shareFileVersion(ctx, op, key)
	case "vm.autostart.update":
		version, e = s.VMs.AutostartVersion(ctx, key)
	case "vm.snapshot.delete", "vm.snapshot.revert":
		version, e = s.VMs.SnapshotVersion(ctx, key)
	case "network.interface.update", "network.vlan.add", "network.vlan.remove":
		version, e = s.Network.EthernetVersion(ctx, key)
	case "network.bond.update", "network.bridge.update":
		// Every grant is covered by one snapshot of the complete interface set.
		if v := op.versions[op.targets[0]]; v != "" {
			return v, nil
		}
		version, e = s.Network.TopologyVersion(ctx, op.a.ID, op.input["target"].(string), catalog.NetworkStrings(op.input, "previous_members"), catalog.NetworkStrings(op.input, "members"))
	case "network.network_extra.update":
		version, e = s.Network.ExtraVersion(ctx)
	case "network.tls_certificate.provision":
		version, e = s.Network.ProvisionCertificateVersion(ctx)
	case "network.tls_certificate.update":
		version, e = s.Network.CertificateVersion(ctx)
	case "network.tailscale.install":
		version, e = s.Network.TailscaleVersion(ctx)
	case "network.wireguard.tunnel.import", "network.wireguard.tunnel.create", "network.wireguard.tunnel.update", "network.wireguard.tunnel.delete", "network.wireguard.peer.add", "network.wireguard.peer.delete":
		version, e = s.Network.WireGuardVersion(ctx, key)
	case "network.wireless.update":
		version, e = s.Network.WirelessVersion(ctx, key)
	case "network.smb.ad.join", "network.smb.ad.leave":
		version, e = s.Network.ADVersion(ctx, op.input["realm"].(string))
	case "network.ssh.update":
		version, e = s.Network.SSHVersion(ctx)
	case "network.outgoing_proxy.update":
		version, e = s.Network.ProxyVersion(ctx)
	case "network.management_access.update", "network.management_access.confirm":
		version, e = s.managementVersion(ctx, op)
	case "network.interface_rules.update":
		version, e = s.Network.RuleVersion(ctx)
	case "network.routing_rule.add", "network.routing_rule.delete":
		version, e = s.Network.RouteVersion(ctx, key)
	case "network.smb.service.update", "network.nfs.service.update", "network.ftp.service.update":
		version, e = s.Network.ServiceVersion(ctx, op.a.ID)
	default:
		version, e = v.Version(ctx, key)
	}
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
	if op.a.ID == "storage.pool.maintenance.status" {
		return s.poolStatus(ctx, op)
	}
	if op.a.Domain() == "docker" {
		return s.dockerManagementRead(ctx, op)
	}
	id, _ := op.input["target"].(string)
	switch op.a.ID {
	case "system.resources.get":
		return s.System.Resources(ctx)
	case "storage.array.status.get":
		f, e := s.Storage.Array(ctx)
		if e != nil {
			return nil, e
		}
		return arrayStatusBodyFrom(f)
	case "storage.disk.list.get":
		return scopedList(ctx, id, s.Storage.Disks, func(d adapters.Disk) string { return d.ID })
	case "storage.disk.list":
		return scopedList(ctx, "", s.Storage.Disks, func(d adapters.Disk) string { return d.ID })
	case "storage.usage.list":
		return s.Storage.Usage(ctx)
	case "storage.parity.history.get":
		return s.Storage.ParityHistory(ctx)
	case "storage.parity.status":
		f, e := s.Storage.Parity(ctx)
		if e != nil {
			return nil, e
		}
		return parityStatusBodyFrom(f)
	case "shares.list.get":
		return s.sharesList(ctx, id)
	case "shares.share.list":
		return s.sharesList(ctx, "")
	case "shares.config.get":
		return s.Shares.Config(ctx, id)
	case "shares.jobs.queue.get":
		return s.Shares.Queue(ctx)
	case "shares.jobs.active.get":
		return s.Shares.CurrentJob(ctx)
	case "shares.files.properties.get":
		var paths []string
		for _, raw := range op.input["paths"].([]any) {
			paths = append(paths, raw.(string))
		}
		return s.Shares.FileProperties(ctx, id, paths)
	case "shares.files.search":
		rel, ok := op.input["path"].(string)
		if !ok {
			rel = "."
		}
		limit := 100
		if n, ok := op.input["limit"].(float64); ok {
			limit = int(n)
		}
		return s.Shares.SearchFiles(ctx, id, rel, op.input["pattern"].(string), limit)
	case "shares.file.read":
		return s.readShareFile(ctx, op)
	case "shares.files.list":
		path, _ := op.input["path"].(string)
		if path == "" {
			path = "."
		}
		return s.Shares.Files(ctx, id, path)
	case "vm.external_snapshots.get":
		return s.VMs.ExternalSnapshots(ctx, id)
	case "vm.virtio.info":
		return s.VMs.VirtIOInfo(ctx, id)
	case "vm.disks.get":
		return s.VMs.DiskConfiguration(ctx, id)
	case "vm.config.get":
		return s.VMs.Configuration(ctx, id)
	case "vm.logs.get":
		tail := 100
		if v, ok := op.input["tail"].(float64); ok {
			tail = int(v)
		}
		return s.VMs.Log(ctx, id, tail)
	case "vm.usage.get":
		f, e := s.VMs.Usage(ctx, id)
		if e != nil {
			return nil, e
		}
		return usageBodyFrom(f)
	case "vm.list.get":
		return scopedList(ctx, id, s.VMs.Domains, nameOf)
	case "vm.vm.list":
		return scopedList(ctx, "", s.VMs.Domains, nameOf)
	case "vm.snapshot.list":
		return s.VMs.ListSnapshots(ctx, id)
	case "network.interface_rules.get":
		return s.Network.NetworkRuleStatus(ctx)
	case "network.interfaces.get":
		return s.Network.Interfaces(ctx)
	case "network.settings.get":
		return s.Network.Settings(ctx)
	case "network.routes.get":
		return s.Network.Routes(ctx)
	case "identity.sso.providers.list":
		return s.ssoProviders(ctx, op)
	case "identity.apikeys.list":
		g, e := s.identityGraph(ctx, op)
		if e != nil {
			return nil, e
		}
		return g.Keys(ctx, id)
	case "identity.registration.status":
		return s.Identity.RegistrationStatus(ctx)
	case "identity.account.status":
		return s.Identity.AccountStatus(ctx)
	case "identity.ssh_keys.get":
		return s.Identity.SSHKeys(ctx)
	case "identity.users.get":
		return scopedList(ctx, id, s.Identity.Users, nameOf)
	case "software.community_apps.search":
		q, _ := op.input["query"].(string)
		return scopedList(ctx, id, func(ctx context.Context, id string) (adapters.List[adapters.CommunityApp], error) {
			return s.Software.CommunitySearch(ctx, id, q)
		}, func(row adapters.CommunityApp) string { return row.ID })
	case catalog.IgnoredReleaseList:
		return scopedList(ctx, id, s.Software.IgnoredReleases, nameOf)
	case "software.plugins.nextboot.get":
		return scopedList(ctx, id, s.Software.NextbootPlugins, func(p adapters.NextbootPlugin) string { return p.ID })
	case "software.plugins.inactive.get":
		return scopedList(ctx, id, func(ctx context.Context, id string) (adapters.List[adapters.InactivePlugin], error) {
			return s.Software.InactivePlugins(ctx, id, op.input["state"].(string))
		}, func(p adapters.InactivePlugin) string { return p.ID })
	case "software.plugins.get":
		return s.softwareInventory(ctx, id)
	case "software.plugin.list":
		return s.softwareInventory(ctx, "")
	case "software.languages.get":
		return scopedList(ctx, id, s.Software.Languages, func(v adapters.LanguagePack) string { return v.ID })
	case "software.os_update.check":
		return s.Software.OSUpdate(ctx)
	case "hardware.pci.devices.get", "hardware.drivers.get", "hardware.processes.get", "hardware.hardware_profile.get":
		return s.Hardware.HardwareReport(ctx, op.a.ID)
	case "hardware.sensors.get":
		v, err := s.Hardware.Sensors(ctx)
		if err != nil {
			return nil, err
		}
		return sensorsBodyFrom(v)
	case "hardware.usb.get":
		v, err := s.Hardware.USB(ctx)
		return hwReadings(v, err, "no USB device identifiers present")
	case "hardware.ups.get":
		return s.Hardware.UPS(ctx)
	case "system.tasks.list":
		return scopedList(ctx, id, s.System.Tasks, func(t adapters.SystemTask) string { return t.ID })
	case "system.tasks.get":
		tasks, e := s.System.Tasks(ctx, id)
		if e != nil || len(tasks.Items) != 1 || tasks.Items[0].ID != id {
			return nil, errors.New("missing task")
		}
		return tasks.Items[0], nil
	case "system.tasks.log":
		log, e := s.System.TaskLog(ctx, id)
		if e != nil || log.File != id {
			return nil, errors.New("missing task log")
		}
		return log, nil
	case "system.time.get":
		return s.System.Time(ctx)
	case "system.notifications.list":
		if id == "host" {
			id = ""
		}
		state, _ := op.input["state"].(string)
		if state == "" {
			state = "unread"
		}
		list, e := s.System.NotificationRecords(ctx, id, state)
		if id != "" {
			for _, v := range list.Items {
				if v != id {
					return nil, errors.New("notification scope mismatch")
				}
			}
			for _, v := range list.Records {
				if v.ID != id {
					return nil, errors.New("notification scope mismatch")
				}
			}
		}
		return list, e
	case "system.logs.list":
		return s.System.Logs(ctx)
	case "system.logs.get":
		return s.System.Log(ctx, op.input["file"].(string))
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
	if catalog.StorageTopologyAction(op.a.ID) {
		generation, ok := strings.CutPrefix(op.versions[op.targets[0]], s.Backend+":")
		if !ok || generation == "" {
			return adapters.Reference{}, adapters.ErrNotApplied
		}
		return s.Storage.ChangeTopology(ctx, op.a.ID, op.input, generation)
	}
	if catalog.ExtraVMAction(op.a.ID) {
		expected, ok := strings.CutPrefix(op.versions[op.targets[0]], s.Backend+":")
		if !ok || expected == "" {
			return adapters.Reference{}, adapters.ErrNotApplied
		}
		return s.VMs.Manage(ctx, op.a.ID, op.input, expected)
	}
	if op.a.Domain() == "docker" {
		return s.dockerManagementChange(ctx, op)
	}
	id, _ := op.input["target"].(string)
	start := strings.HasSuffix(op.a.ID, ".start")
	switch op.a.ID {
	case "storage.disk.spinup", "storage.disk.spindown":
		return s.Storage.Spin(ctx, id, op.a.ID == "storage.disk.spindown")
	case "storage.array.start", "storage.array.stop":
		return s.Storage.ChangeArray(ctx, start)
	case "storage.parity.start", "storage.parity.stop", "storage.parity.pause", "storage.parity.resume":
		return s.Storage.ChangeParity(ctx, strings.TrimPrefix(op.a.ID, "storage.parity."))
	case "storage.disk.settings.update", "storage.disk.smart.test.start", "storage.disk.smart.test.abort", "storage.disk.smart.settings.update", "storage.disk.settings.global.update":
		key := op.targets[0]
		if op.a.ID == "storage.disk.settings.update" {
			key = "disk:" + id
		}
		version := strings.TrimPrefix(op.versions[key], s.Backend+":")
		return s.Storage.ChangeDiskAdmin(ctx, op.a.ID, key, op.input, version)
	case "storage.parity.schedule.update", "storage.trim.settings.update":
		return s.Storage.UpdateSchedule(ctx, op.a.ID, op.input, strings.TrimPrefix(op.versions["host"], s.Backend+":"))
	case "storage.mover.settings.update":
		return s.Storage.UpdateMoverSettings(ctx, systemValues(op.input))
	case "storage.newperms.apply":
		return s.Storage.ApplyNewPerms(ctx, id)
	case "shares.rename":
		return s.Shares.Rename(ctx, id, op.input["new_name"].(string))
	case "shares.jobs.enqueue", "shares.jobs.start":
		req := shareDispatch(op)
		req.ExpectedVersion = strings.TrimPrefix(op.versions["host"], s.Backend+":")
		return s.Shares.DispatchQueue(ctx, op.a.ID, req)
	case "shares.jobs.undo":
		return s.Shares.ChangeQueue(ctx, op.a.ID, queueChange(op))
	case "shares.jobs.cancel":
		return s.Shares.CancelJob(ctx, op.input["job"].(string))
	case "shares.directory.create":
		return s.Shares.CreateDirectory(ctx, id, op.input["path"].(string))
	case "shares.config.update":
		return s.Shares.Update(ctx, id, shareSettings(op))
	case "shares.create", "shares.delete", "shares.cleanup", "shares.smb.export.update", "shares.nfs.export.update":
		return s.Shares.ChangeShare(ctx, op.a.ID, id, shareSettings(op))
	case "shares.global.settings.update":
		return s.Shares.ChangeShare(ctx, op.a.ID, "", shareSettings(op))
	case "shares.usage.compute":
		rows, err := s.Shares.ComputeUsage(ctx, id)
		if err != nil {
			return adapters.Reference{}, err
		}
		return shareUsageReference(rows)
	case "shares.file.write", "shares.file.delete", "shares.file.copy", "shares.file.rename", "shares.file.permissions.update":
		req, err := s.shareFileRequest(op)
		if err != nil {
			return adapters.Reference{}, err
		}
		return s.Shares.ChangeFile(ctx, op.a.ID, req)
	case "vm.lifecycle.start", "vm.lifecycle.stop", "vm.lifecycle.pause", "vm.lifecycle.resume", "vm.lifecycle.force_stop":
		return s.VMs.Lifecycle(ctx, id, strings.TrimPrefix(op.a.ID, "vm.lifecycle."))

	case "vm.memory.update":
		return s.VMs.Resize(ctx, id, op.a.ID, int(op.input["memory_mib"].(float64)))
	case "vm.vcpu.update":
		return s.VMs.Resize(ctx, id, op.a.ID, int(op.input["vcpus"].(float64)))
	case "vm.autostart.update":
		return s.VMs.SetAutostart(ctx, id, op.input["enabled"].(bool))
	case "vm.snapshot.create":
		return s.VMs.Snapshot(ctx, id, op.input["name"].(string))
	case "vm.snapshot.revert":
		return s.VMs.RevertSnapshot(ctx, id, op.input["name"].(string))
	case "vm.snapshot.delete":
		return s.VMs.DeleteSnapshot(ctx, id, op.input["name"].(string))
	case "network.interface.update", "network.vlan.add", "network.vlan.remove":
		return s.Network.ChangeEthernet(ctx, op.a.ID, id, ethernetChange(op))
	case "network.bond.update", "network.bridge.update":
		mode, _ := op.input["mode"].(float64)
		return s.Network.UpdateTopology(ctx, op.a.ID, id, catalog.NetworkStrings(op.input, "previous_members"), catalog.NetworkStrings(op.input, "members"), int(mode))
	case "network.network_extra.update":
		return s.Network.UpdateExtra(ctx, catalog.NetworkStrings(op.input, "include"), catalog.NetworkStrings(op.input, "exclude"))
	case "network.tls_certificate.provision":
		return s.Network.ProvisionCertificate(ctx)
	case "network.tls_certificate.update":
		secret, ok := s.vault.take(op.input["credential_ref"].(string), op.sub.ID, op.a.ID, "host", s.Now())
		if !ok {
			return adapters.Reference{}, adapters.ErrNotApplied
		}
		return s.Network.UpdateCertificate(ctx, secret)
	case "network.tailscale.install":
		return s.Network.InstallTailscale(ctx)
	case "network.wireguard.tunnel.import", "network.wireguard.tunnel.create", "network.wireguard.tunnel.update", "network.wireguard.tunnel.delete", "network.wireguard.peer.add", "network.wireguard.peer.delete":
		return s.changeWireGuard(ctx, op, id)
	case "network.wireless.update":
		region, _ := op.input["region"].(string)
		ssid, _ := op.input["ssid"].(string)
		return s.Network.UpdateWireless(ctx, id, op.input["enabled"].(bool), region, ssid)
	case "network.smb.ad.join", "network.smb.ad.leave":
		secret, ok := s.vault.take(op.input["credential_ref"].(string), op.sub.ID, op.a.ID, "host", s.Now())
		if !ok {
			return adapters.Reference{}, adapters.ErrNotApplied
		}
		return s.Network.ChangeAD(ctx, op.a.ID, op.input["realm"].(string), op.input["account"].(string), secret)
	case "network.ssh.update":
		return s.Network.UpdateSSH(ctx, op.input["enabled"].(bool), int(op.input["port"].(float64)))
	case "network.outgoing_proxy.update":
		var secret string
		if ref, ok := op.input["credential_ref"].(string); ok {
			var found bool
			secret, found = s.vault.take(ref, op.sub.ID, op.a.ID, "host", s.Now())
			if !found {
				return adapters.Reference{}, adapters.ErrNotApplied
			}
		}
		fields := map[string]string{}
		for k, v := range op.input {
			if k != "slot" && k != "credential_ref" && k != "target" {
				fields[k] = v.(string)
			}
		}
		return s.Network.UpdateProxy(ctx, int(op.input["slot"].(float64)), fields, secret)
	case "network.interface_rules.update":
		var names, macs []string
		for _, entry := range op.input["rules"].([]any) {
			row := entry.(M)
			names = append(names, row["interface"].(string))
			macs = append(macs, row["mac"].(string))
		}
		return s.Network.UpdateRules(ctx, names, macs)
	case "network.routing_rule.add", "network.routing_rule.delete":
		gateway, _ := op.input["gateway"].(string)
		iface, _ := op.input["interface"].(string)
		return s.Network.ChangeRoute(ctx, id, gateway, iface, int(op.input["metric"].(float64)), op.a.ID == "network.routing_rule.add")
	case "network.smb.service.update", "network.nfs.service.update", "network.ftp.service.update":
		fields := map[string]string{}
		for k, v := range op.input {
			if k != "target" {
				fields[k] = v.(string)
			}
		}
		return s.Network.UpdateService(ctx, op.a.ID, fields)
	case "network.settings.update":
		return s.Network.Hostname(ctx, op.input["hostname"].(string))
	case "identity.users.update":
		return s.updateUser(ctx, op, id)
	case "identity.users.create", "identity.users.delete", "identity.users.password.set":
		var secret string
		if ref, ok := op.input["credential_ref"].(string); ok {
			secret, ok = s.vault.take(ref, op.sub.ID, op.a.ID, op.targets[0], s.Now())
			if !ok {
				return adapters.Reference{}, adapters.ErrNotApplied
			}
		}
		desc, _ := op.input["description"].(string)
		return s.Identity.ChangeUser(ctx, op.a.ID, id, desc, secret)
	case "identity.registration.install_key":
		secret, ok := s.vault.take(op.input["credential_ref"].(string), op.sub.ID, op.a.ID, "host", s.Now())
		if !ok {
			return adapters.Reference{}, adapters.ErrNotApplied
		}
		return s.Identity.InstallRegistrationKey(ctx, secret)
	case "identity.apikeys.create", "identity.apikeys.update", "identity.apikeys.delete", "identity.onboarding.complete":
		return s.changeGraphIdentity(ctx, op)
	case catalog.SSOAllow, catalog.SSORevoke, catalog.SSOProviderAdd, catalog.SSOProviderUpdate, catalog.SSOProviderRemove:
		return s.ssoChange(ctx, op)
	case "identity.ssh_keys.update":
		input, ok := s.vault.take(op.input["credential_ref"].(string), op.sub.ID, op.a.ID, "user:root", s.Now())
		if !ok {
			return adapters.Reference{}, adapters.ErrNotApplied
		}
		return s.Identity.SetSSHKeys(ctx, op.input["sha256"].(string), input, op.input["clear"].(bool))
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
	case catalog.OSPrepare:
		return s.prepareOS(ctx, op)
	case "software.os_update.refresh":
		expected, ok := strings.CutPrefix(op.versions["host"], s.Backend+":")
		if !ok || expected == "" {
			return adapters.Reference{}, adapters.ErrNotApplied
		}
		return s.Software.RefreshOS(ctx, expected)
	case catalog.IgnoredReleaseAdd, catalog.IgnoredReleaseRemove, catalog.IgnoredReleaseClear:
		expected, ok := strings.CutPrefix(op.versions[op.targets[0]], s.Backend+":")
		if !ok || expected == "" {
			return adapters.Reference{}, adapters.ErrNotApplied
		}
		return s.Software.ChangeIgnored(ctx, op.a.ID, ignoredSelections(op), expected)
	case "software.plugin.download":
		target, _ := op.input["target_version"].(string)
		expected, ok := strings.CutPrefix(op.versions["plugin:"+id], s.Backend+":")
		if !ok || expected == "" {
			return adapters.Reference{}, adapters.ErrNotApplied
		}
		return s.Software.StageNextboot(ctx, id, target, expected)
	case "software.plugin.check_updates", "software.language.check_updates":
		check := s.Software.CheckPlugin
		if op.a.ID == "software.language.check_updates" {
			check = s.Software.CheckLanguage
		}
		observed, err := check(ctx, id)
		if err != nil {
			return adapters.Reference{}, err
		}
		if observed.Values["id"] != id {
			return adapters.Reference{}, errors.New("update check target mismatch")
		}
		return adapters.Reference{Ref: observed.Values["sha256"], Values: observed.Values}, nil
	case "software.plugin.inactive.delete":
		return s.Software.DeleteInactive(ctx, id, op.input["state"].(string), op.input["sha256"].(string))
	case "software.community_apps.install":
		return s.Software.CommunityInstall(ctx, id)
	case "software.plugin.install_url", "software.plugin.reinstall", "software.plugin.update", "software.plugin.install_language", "software.language.remove", "software.language.update", "software.language.local.add", "software.language.local.remove":
		raw, _ := op.input["url"].(string)
		return s.Software.ChangePlugin(ctx, op.a.ID, id, raw)
	case "software.plugin.install", "software.plugin.remove":
		return s.Software.Plugin(ctx, id, strings.HasSuffix(op.a.ID, ".install"))
	case "system.tasks.cancel", "system.tasks.dismiss", "system.notifications.hide", "system.notifications.archive", "system.notifications.delete", "system.logs.delete", "system.reboot", "system.shutdown":
		return s.System.Manage(ctx, op.a.ID, op.targets[0], systemValues(op.input))
	case "system.notifications.agents.update", "system.smtp.update":
		if credential, ok := op.input["credential_ref"].(string); ok {
			secret, ok := s.vault.take(credential, op.sub.ID, op.a.ID, "host", s.Now())
			if !ok {
				return adapters.Reference{}, adapters.ErrNotApplied
			}
			return s.System.ManageSecret(ctx, op.a.ID, systemValues(op.input), secret)
		}
		return s.System.Manage(ctx, op.a.ID, op.targets[0], systemValues(op.input))
	case "system.time.settings.update", "system.identification.update", "system.notifications.settings.update", "system.syslog.settings.update", "system.php.settings.update", "system.console.settings.update", "system.display.settings.update", "system.language.update":
		return s.System.Manage(ctx, op.a.ID, op.targets[0], systemValues(op.input))
	case "system.time.set":
		t, e := time.Parse(time.RFC3339, op.input["time"].(string))
		if e != nil {
			return adapters.Reference{}, e
		}
		return s.System.SetTime(ctx, t)
	default:
		return adapters.Reference{}, errors.New("missing write handler")
	}
}

// Multi-resource changes are dispatched once, never in the per-container loop.
func (s *Server) executeDomain(w http.ResponseWriter, ctx context.Context, op operation, rec runs.Run) {
	if isQueuedMkdir(op) {
		s.executeQueuedMkdir(w, ctx, op, rec)
		return
	}
	if op.a.ID == catalog.FSCheckStart || op.a.ID == catalog.FSCheckCancel {
		s.executeFSCheck(w, ctx, op, rec)
		return
	}
	if op.a.ID == "storage.trim.run" {
		s.executeTrim(w, ctx, op, rec)
		return
	}
	if op.a.ID == "system.reboot" || op.a.ID == "system.shutdown" {
		s.executeSystemPower(w, ctx, op, rec)
		return
	}
	if op.a.ID == "system.tasks.clear" {
		s.clearSystemTasks(w, ctx, op, rec)
		return
	}
	if catalog.StoragePoolAction(op.a.ID) {
		s.executePool(w, ctx, op, rec)
		return
	}
	if op.a.ID == "network.management_access.update" || op.a.ID == "network.management_access.confirm" {
		s.executeManagement(w, ctx, op, rec)
		return
	}
	if op.a.ID == "storage.mover.run" {
		s.executeMover(w, ctx, op, rec)
		return
	}
	if op.a.ID == catalog.OSCancel {
		s.executeOSCancel(w, ctx, op, rec)
		return
	}
	if op.a.ID == "software.os_update.apply" || op.a.ID == "software.os_rollback" {
		s.executeOS(w, ctx, op, rec)
		return
	}
	if op.a.ID == "software.plugins.update_all" || op.a.ID == "software.plugins.remove_selected" {
		s.changeSelectedPlugins(w, ctx, op, rec)
		return
	}
	ctx = adapters.WithGrant(ctx, op.a.ID, op.targets)
	if op.a.Domain() == "hardware" {
		s.executeHardware(w, ctx, op, rec)
		return
	}
	ref, e := s.change(ctx, op)
	status := "unknown"
	var evidence any
	if e == nil && ref.Ref != "" {
		status = "succeeded"
		evidence = ref
	} else if diagnostic, ok := errors.AsType[graphql.KeyCheckpoint](e); ok && strings.HasPrefix(op.a.ID, "identity.apikeys.") {
		evidence = diagnostic
	} else if op.a.ID == "software.os_update.refresh" && errors.Is(e, adapters.ErrOSRefreshFailed) && ref.Ref != "" {
		status, evidence = "failed", ref
	} else if op.a.ID == "system.tasks.cancel" && errors.Is(e, adapters.ErrSystemTaskPending) && ref.Ref != "" {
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
