package adapters

import (
	"context"
	"encoding/json"
	"strings"

	"maps"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/lrvy/unraid-cli/internal/catalog"
	"github.com/lrvy/unraid-cli/internal/disk"
)

// FakeState is shared across domains (notably shares and identity). Configure
// fixtures before serving requests. Versions includes both existence and revision.
type FakeState struct {
	Nextboot                    map[string]NextbootPlugin
	poolJobs                    map[string]fakePoolJob
	identity                    identitySimulation
	SystemTasks                 map[string]SystemTask
	SystemBootSafe              bool
	SystemBootID                string
	SystemSettings              map[string]map[string]string
	SystemLogs                  map[string]string
	HiddenMessages              map[string]bool
	ArchivedMessages            []string
	RequestedPower              string
	share                       shareSimulation
	mu                          sync.Mutex
	Versions                    map[string]string
	Calls                       map[string]int
	Fail                        map[string]bool
	DiskStandby                 map[string]bool
	TopologyMembers             map[string][]string
	TopologyChanges             map[string]map[string]string
	DisksByID                   map[string]Disk
	Configs                     map[string]map[string]string
	Directories                 map[string][]string
	Access                      map[string]map[string]string
	VMConfigs                   map[string]map[string]string
	VMLogs                      map[string][]string
	VMStates                    map[string]string
	VMAutostart                 map[string]bool
	VMResources                 map[string]map[string]int
	VMUsage                     map[string]map[string]string
	Snapshots                   map[string][]string
	CurrentSnapshot             map[string]string
	SnapshotStates              map[string]string
	SnapshotVersions            map[string]string
	Installed                   map[string]bool
	localLanguages              map[string]bool
	networkManagement           map[string]*fakeManagementStage
	ManagementClientProof       string // Configured only by the simulated WebUI fixture.
	NetworkConfig               map[string]string
	Addresses, RouteTable       []json.RawMessage
	ArrayState, ParityState     map[string]string
	ParityRecords               []ParityRecord
	SensorValues, USBValues, OS map[string]string
	Tasks                       map[string]string
	Names                       []string
	Clock                       time.Time
	Messages                    []string
	UPSState                    UPS
	Report                      Diagnostic
}

func (f *FakeState) Version(ctx context.Context, k string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Calls["version"]++
	v := f.Versions[k]
	if v == "" {
		return "", errTarget
	}
	return v, nil
}
func (f *FakeState) locked(op string) func() { f.mu.Lock(); f.Calls[op]++; return f.mu.Unlock }

func (f *FakeState) change(key string, apply func()) (Reference, error) {
	if f.Versions[key] == "" || f.Fail[key] {
		return Reference{}, ErrNotApplied
	}
	apply()
	f.Versions[key] = disk.ID()
	return Reference{Ref: f.Versions[key]}, nil
}
func pick(names []string, id string) (List[string], error) {
	if id != "" {
		if !slices.Contains(names, id) {
			return List[string]{}, errTarget
		}
		names = []string{id}
	}
	return List[string]{append([]string{}, names...)}, nil
}

type FakeStorage struct{ *FakeState }
type FakeShares struct{ *FakeState }
type FakeVMs struct{ *FakeState }
type FakeNetwork struct{ *FakeState }
type FakeIdentity struct{ *FakeState }
type FakeSoftware struct{ *FakeState }
type FakeHardware struct{ *FakeState }
type FakeSystem struct{ *FakeState }

func NewFake() (Adapters, *FakeState) {
	f := &FakeState{
		Versions:        map[string]string{"host": "boot-1"},
		Calls:           map[string]int{},
		Fail:            map[string]bool{},
		DiskStandby:     map[string]bool{},
		TopologyMembers: map[string][]string{}, TopologyChanges: map[string]map[string]string{},
		DisksByID:   map[string]Disk{},
		Configs:     map[string]map[string]string{},
		Directories: map[string][]string{},
		Access:      map[string]map[string]string{},
		VMAutostart: map[string]bool{},
		VMResources: map[string]map[string]int{},
		VMUsage:     map[string]map[string]string{},
		VMConfigs:   map[string]map[string]string{}, VMLogs: map[string][]string{},
		VMStates:         map[string]string{},
		Snapshots:        map[string][]string{},
		CurrentSnapshot:  map[string]string{},
		SnapshotStates:   map[string]string{},
		SnapshotVersions: map[string]string{},
		Installed:        map[string]bool{},
		localLanguages:   map[string]bool{},
		NetworkConfig:    map[string]string{"hostname": "mock"},
		ArrayState:       map[string]string{"mdState": "STARTED"},
		ParityState:      map[string]string{"active": "false"},
		SensorValues:     map[string]string{},
		USBValues:        map[string]string{},
		OS:               map[string]string{"installed": "mock"},
		Tasks:            map[string]string{},
		Clock:            time.Unix(1700000000, 0).UTC(),
		UPSState:         UPS{Reason: "no UPS configured"},
		Report:           Diagnostic{"diagnostics.json", []byte(`{"fixture":true}`)},
	}
	return Adapters{
		Backend:  "fake",
		Docker:   &FakeDocker{States: map[string]Container{}},
		Exec:     &FakeExecer{},
		Storage:  FakeStorage{f},
		Shares:   FakeShares{f},
		VMs:      FakeVMs{f},
		Network:  FakeNetwork{f},
		Identity: FakeIdentity{f},
		Software: FakeSoftware{f},
		Hardware: FakeHardware{f},
		System:   FakeSystem{f},
	}, f
}
func (f FakeStorage) HostStorageVersion(ctx context.Context, action string) (string, error) {
	defer f.locked("version")()
	if f.Versions["host"] == "" {
		return "", errTarget
	}
	if action == "storage.array.stop" && (f.ParityState["active"] == "true" || f.ParityState["paused"] == "true" || f.ArrayState["shareMoverActive"] == "yes") {
		return "", errTarget
	}
	if action == "storage.parity.pause" || action == "storage.parity.resume" {
		if f.ParityState["active"] != "true" && f.ParityState["paused"] != "true" {
			return "", errTarget
		}
	}
	return storageDigest([]any{f.Versions["host"], f.ArrayState, f.ParityState}), nil
}
func (f FakeStorage) ParityHistory(ctx context.Context) (List[ParityRecord], error) {
	defer f.locked("parityHistory")()
	return List[ParityRecord]{Items: append([]ParityRecord{}, f.ParityRecords...)}, nil
}
func (f FakeStorage) Array(context.Context) (Fields, error) {
	defer f.locked("array")()
	return Fields{maps.Clone(f.ArrayState)}, nil
}
func (f FakeStorage) ChangeArray(ctx context.Context, start bool) (Reference, error) {
	defer f.locked("changeArray")()
	_, e := f.change("host", func() {
		state := "STOPPED"
		if start {
			state = "STARTED"
		}
		f.ArrayState["mdState"] = state
	})
	if e != nil {
		return Reference{}, e
	}
	return Reference{Ref: f.ArrayState["mdState"]}, nil
}
func (f FakeStorage) Disks(ctx context.Context, id string) (List[Disk], error) {
	defer f.locked("disks")()
	out := List[Disk]{[]Disk{}}
	for _, k := range slices.Sorted(maps.Keys(f.DisksByID)) {
		if id == "" || id == k {
			out.Items = append(out.Items, f.DisksByID[k])
		}
	}
	if id != "" && len(out.Items) == 0 {
		return out, errTarget
	}
	return out, nil
}
func (f FakeStorage) Usage(context.Context) (List[DiskUsage], error) {
	defer f.locked("usage")()
	return List[DiskUsage]{Items: []DiskUsage{{Mount: "/mnt/user", TotalBytes: 100, UsedBytes: 40, FreeBytes: 60, UsagePercent: 40}}}, nil
}
func (f FakeStorage) Parity(context.Context) (Fields, error) {
	defer f.locked("parity")()
	return Fields{maps.Clone(f.ParityState)}, nil
}
func (f FakeStorage) ChangeParity(ctx context.Context, op string) (Reference, error) {
	defer f.locked("changeParity")()
	return f.change("host", func() {
		f.ParityState["active"] = strconv.FormatBool(op == "start" || op == "resume")
		f.ParityState["paused"] = strconv.FormatBool(op == "pause")
	})
}
func (f FakeShares) Names(ctx context.Context, id string) (List[string], error) {
	defer f.locked("shares")()
	return pick(slices.Sorted(maps.Keys(f.Configs)), id)
}
func (f FakeShares) Config(ctx context.Context, id string) (Fields, error) {
	defer f.locked("config")()
	v, ok := f.Configs[id]
	if !ok {
		return Fields{}, errTarget
	}
	return Fields{maps.Clone(v)}, nil
}
func (f FakeShares) Update(ctx context.Context, id string, changes map[string]string) (Reference, error) {
	defer f.locked("update")()
	return f.change("share:"+id, func() {
		if f.Configs[id] == nil {
			f.Configs[id] = map[string]string{}
		}
		maps.Copy(f.Configs[id], changes)
	})
}
func (f FakeShares) Files(ctx context.Context, id, path string) (List[string], error) {
	defer f.locked("files")()
	files, ok := f.Directories[id+"/"+path]
	if !ok {
		return List[string]{}, errTarget
	}
	return pick(files, "")
}
func (f FakeVMs) Domains(ctx context.Context, id string) (List[string], error) {
	defer f.locked("domains")()
	return pick(slices.Sorted(maps.Keys(f.VMStates)), id)
}
func (f FakeVMs) Usage(ctx context.Context, id string) (Fields, error) {
	defer f.locked("vmUsage")()
	if f.VMStates[id] != "running" || len(f.VMUsage[id]) == 0 {
		return Fields{}, errTarget
	}
	return Fields{Values: maps.Clone(f.VMUsage[id])}, nil
}
func (f FakeVMs) AutostartVersion(ctx context.Context, key string) (string, error) {
	defer f.locked("version")()
	if f.Versions[key] == "" {
		return "", errTarget
	}
	return hash(f.Versions[key] + strconv.FormatBool(f.VMAutostart[strings.TrimPrefix(key, "vm:")])), nil
}
func (f FakeVMs) SetAutostart(ctx context.Context, id string, enabled bool) (Reference, error) {
	defer f.locked("setAutostart")()
	if err := authorize(ctx, "vm.autostart.update", "vm:"+id); err != nil {
		return Reference{}, err
	}
	_, e := f.change("vm:"+id, func() { f.VMAutostart[id] = enabled })
	if e != nil {
		return Reference{}, e
	}
	return Reference{Ref: id + ":autostart=" + strconv.FormatBool(f.VMAutostart[id])}, nil
}
func (f FakeVMs) Lifecycle(ctx context.Context, id, operation string) (Reference, error) {
	defer f.locked("lifecycle")()
	op, ok := vmTransitions[operation]
	if !ok {
		return Reference{}, ErrNotApplied
	}
	if e := authorize(ctx, "vm.lifecycle."+operation, "vm:"+id); e != nil {
		return Reference{}, e
	}
	_, e := f.change("vm:"+id, func() {
		f.VMStates[id] = op.state
		v := f.VMConfigs["vm:"+id]
		for _, field := range []string{"memory_kib", "vcpus"} {
			if operation == "start" && v["saved_"+field] != "" {
				v["live_"+field] = v["saved_"+field]
			}
			if op.state == "shut off" {
				delete(v, "live_"+field)
			}
		}
	})
	if e != nil {
		return Reference{}, e
	}
	return Reference{Ref: id + ":" + f.VMStates[id]}, nil
}
func (f FakeVMs) ListSnapshots(ctx context.Context, id string) (List[string], error) {
	defer f.locked("listSnapshots")()
	if f.Versions["vm:"+id] == "" {
		return List[string]{}, errTarget
	}
	return pick(f.Snapshots[id], "")
}
func (f FakeVMs) SnapshotVersion(ctx context.Context, key string) (string, error) {
	defer f.locked("version")()
	id, name, ok := catalog.ParseSnapshotKey(key)
	if !ok || f.Versions["vm:"+id] == "" || !slices.Contains(f.Snapshots[id], name) {
		return "", errTarget
	}
	return hash(f.Versions["vm:"+id] + ":" + f.SnapshotVersions[key]), nil
}
func (f FakeVMs) Snapshot(ctx context.Context, id, name string) (Reference, error) {
	defer f.locked("snapshot")()
	if e := authorize(ctx, "vm.snapshot.create", "vm:"+id); e != nil {
		return Reference{}, e
	}
	if slices.Contains(f.Snapshots[id], name) {
		return Reference{}, ErrNotApplied
	}
	_, e := f.change("vm:"+id, func() {
		f.Snapshots[id] = append(f.Snapshots[id], name)
		f.CurrentSnapshot[id] = name
		f.SnapshotStates[catalog.SnapshotKey(id, name)] = f.VMStates[id]
		f.SnapshotVersions[catalog.SnapshotKey(id, name)] = disk.ID()
	})
	if e != nil {
		return Reference{}, e
	}
	return Reference{Ref: name}, nil
}
func (f FakeVMs) RevertSnapshot(ctx context.Context, id, name string) (Reference, error) {
	defer f.locked("revertSnapshot")()
	key := catalog.SnapshotKey(id, name)
	if e := authorize(ctx, "vm.snapshot.revert", key); e != nil {
		return Reference{}, e
	}
	if !slices.Contains(f.Snapshots[id], name) {
		return Reference{}, ErrNotApplied
	}
	if f.SnapshotStates[key] == "" {
		return Reference{}, ErrNotApplied
	}
	_, e := f.change("vm:"+id, func() { f.CurrentSnapshot[id] = name; f.VMStates[id] = f.SnapshotStates[key] })
	if e != nil {
		return Reference{}, e
	}
	return Reference{Ref: f.CurrentSnapshot[id], VMState: f.VMStates[id]}, nil
}
func (f FakeVMs) DeleteSnapshot(ctx context.Context, id, name string) (Reference, error) {
	defer f.locked("deleteSnapshot")()
	key := catalog.SnapshotKey(id, name)
	if e := authorize(ctx, "vm.snapshot.delete", key); e != nil {
		return Reference{}, e
	}
	i := slices.Index(f.Snapshots[id], name)
	if i < 0 {
		return Reference{}, ErrNotApplied
	}
	_, e := f.change("vm:"+id, func() {
		f.Snapshots[id] = slices.Delete(f.Snapshots[id], i, i+1)
		delete(f.SnapshotStates, key)
		delete(f.SnapshotVersions, key)
		if f.CurrentSnapshot[id] == name {
			delete(f.CurrentSnapshot, id)
		}
	})
	if e != nil {
		return Reference{}, e
	}
	return Reference{Ref: name}, nil
}
func (f FakeNetwork) Interfaces(context.Context) (List[json.RawMessage], error) {
	defer f.locked("interfaces")()
	return List[json.RawMessage]{append([]json.RawMessage{}, f.Addresses...)}, nil
}
func (f FakeNetwork) Routes(context.Context) (List[json.RawMessage], error) {
	defer f.locked("routes")()
	return List[json.RawMessage]{append([]json.RawMessage{}, f.RouteTable...)}, nil
}
func (f FakeNetwork) Settings(context.Context) (Fields, error) {
	defer f.locked("settings")()
	return Fields{maps.Clone(f.NetworkConfig)}, nil
}
func (f FakeNetwork) Hostname(ctx context.Context, h string) (Reference, error) {
	defer f.locked("hostname")()
	return f.change("host", func() { f.NetworkConfig["hostname"] = h })
}
func (f FakeIdentity) Users(ctx context.Context, id string) (List[string], error) {
	defer f.locked("users")()
	return pick(f.Names, id)
}
func (f FakeIdentity) ShareAccess(ctx context.Context, user string, shares []string, access string) (Reference, error) {
	defer f.locked("shareAccess")()
	for _, s := range shares {
		if f.Fail["share:"+s] || f.Versions["share:"+s] == "" {
			return Reference{}, ErrNotApplied
		}
	}
	return f.change("user:"+user, func() {
		for _, s := range shares {
			if f.Access[s] == nil {
				f.Access[s] = map[string]string{}
			}
			f.Access[s][user] = access
			f.Versions["share:"+s] = disk.ID()
		}
	})
}
func (f FakeIdentity) Credential(ctx context.Context, user, secret string, seal SealCredential) (Reference, error) {
	defer f.locked("credential")()
	_, e := f.change("user:"+user, func() {})
	if e != nil {
		return Reference{}, e
	}
	return seal(secret), nil
}
func (f FakeSoftware) Plugins(ctx context.Context, id string) (List[string], error) {
	defer f.locked("plugins")()
	var names []string
	for k, v := range f.Installed {
		if v {
			names = append(names, k)
		}
	}
	slices.Sort(names)
	return pick(names, id)
}
func (f FakeSoftware) Plugin(ctx context.Context, id string, install bool) (Reference, error) {
	defer f.locked("plugin")()
	return f.change("plugin:"+id, func() { f.Installed[id] = install })
}
func (f FakeSoftware) OSUpdate(context.Context) (Fields, error) {
	defer f.locked("osUpdate")()
	values := maps.Clone(f.OS)
	delete(values, "prepared_registration")
	return Fields{values}, nil
}
func (f FakeHardware) Sensors(context.Context) (Fields, error) {
	defer f.locked("sensors")()
	return Fields{maps.Clone(f.SensorValues)}, nil
}
func (f FakeHardware) USB(context.Context) (Fields, error) {
	defer f.locked("usb")()
	return Fields{maps.Clone(f.USBValues)}, nil
}
func (f FakeHardware) UPS(context.Context) (UPS, error) {
	defer f.locked("ups")()
	return f.UPSState, nil
}
func (f FakeSystem) Info(context.Context) (HostInfo, error) {
	defer f.locked("info")()
	return HostInfo{Hostname: f.NetworkConfig["hostname"], Uptime: 60}, nil
}
func (f FakeSystem) Resources(context.Context) (SystemResources, error) {
	defer f.locked("resources")()
	return SystemResources{
		CPUPercent: 1.5,
		Load1:      0.5,
		Load5:      0.4,
		Load15:     0.3,
		Cores:      4,
		Memory:     MemoryUsage{TotalBytes: 8 << 30, UsedBytes: 1 << 30, FreeBytes: 7 << 30, AvailableBytes: 7 << 30},
	}, nil
}
func (f FakeSystem) Time(context.Context) (Clock, error) {
	defer f.locked("time")()
	return Clock{f.Clock}, nil
}
func (f FakeSystem) SetTime(ctx context.Context, t time.Time) (Reference, error) {
	defer f.locked("setTime")()
	return f.change("host", func() { f.Clock = t })
}
func (f FakeSystem) Notifications(context.Context) (List[string], error) {
	defer f.locked("notifications")()
	return pick(f.Messages, "")
}
func (f FakeSystem) Send(ctx context.Context, event, msg string) (Reference, error) {
	if authorize(ctx, "system.notifications.send", "host") != nil || !eventRefPattern.MatchString(event) {
		return Reference{}, ErrNotApplied
	}
	defer f.locked("send")()
	if _, err := f.change("host", func() { f.Messages = append(f.Messages, msg) }); err != nil {
		return Reference{}, err
	}
	return Reference{Ref: event}, nil
}
func (f FakeSystem) Diagnostics(context.Context) (Diagnostic, error) {
	defer f.locked("diagnostics")()
	return f.Report, nil
}
