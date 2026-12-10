package adapters

import (
	"context"
	"encoding/json"

	"maps"
	"slices"
	"sync"
	"time"

	"github.com/lrvy/unraid-cli/internal/disk"
)

// FakeState is shared across domains (notably shares and identity). Configure
// fixtures before serving requests. Versions includes both existence and revision.
type FakeState struct {
	mu                          sync.Mutex
	Versions                    map[string]string
	Calls                       map[string]int
	Fail                        map[string]bool
	DisksByID                   map[string]Disk
	Configs                     map[string]map[string]string
	Directories                 map[string][]string
	Access                      map[string]map[string]string
	VMStates                    map[string]string
	Snapshots                   map[string][]string
	Installed                   map[string]bool
	NetworkConfig               map[string]string
	Addresses, RouteTable       []json.RawMessage
	ArrayState, ParityState     map[string]string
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
		Versions:      map[string]string{"host": "boot-1"},
		Calls:         map[string]int{},
		Fail:          map[string]bool{},
		DisksByID:     map[string]Disk{},
		Configs:       map[string]map[string]string{},
		Directories:   map[string][]string{},
		Access:        map[string]map[string]string{},
		VMStates:      map[string]string{},
		Snapshots:     map[string][]string{},
		Installed:     map[string]bool{},
		NetworkConfig: map[string]string{"hostname": "mock"},
		ArrayState:    map[string]string{"mdState": "STARTED"},
		ParityState:   map[string]string{"active": "false"},
		SensorValues:  map[string]string{},
		USBValues:     map[string]string{},
		OS:            map[string]string{"installed": "mock"},
		Tasks:         map[string]string{},
		Clock:         time.Unix(1700000000, 0).UTC(),
		UPSState:      UPS{Reason: "no UPS configured"},
		Report:        Diagnostic{"diagnostics.json", []byte(`{"fixture":true}`)},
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
func (f FakeStorage) Array(context.Context) (Fields, error) {
	defer f.locked("array")()
	return Fields{maps.Clone(f.ArrayState)}, nil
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
func (f FakeStorage) Maintenance(ctx context.Context, id string, start bool) (Reference, error) {
	defer f.locked("maintenance")()
	r, e := f.change("disk:"+id, func() {})
	if e == nil {
		if start {
			f.Tasks[id] = r.Ref
		} else {
			delete(f.Tasks, id)
		}
	}
	return r, e
}
func (f FakeStorage) Parity(context.Context) (Fields, error) {
	defer f.locked("parity")()
	return Fields{maps.Clone(f.ParityState)}, nil
}
func (f FakeStorage) ChangeParity(ctx context.Context, start bool) (Reference, error) {
	defer f.locked("changeParity")()
	return f.change("host", func() { f.ParityState["active"] = map[bool]string{true: "true", false: "false"}[start] })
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
func (f FakeVMs) Lifecycle(ctx context.Context, id string, start bool) (Reference, error) {
	defer f.locked("lifecycle")()
	return f.change("vm:"+id, func() { f.VMStates[id] = map[bool]string{true: "running", false: "shut off"}[start] })
}
func (f FakeVMs) Snapshot(ctx context.Context, id, name string) (Reference, error) {
	defer f.locked("snapshot")()
	_, e := f.change("vm:"+id, func() { f.Snapshots[id] = append(f.Snapshots[id], name) })
	return Reference{Ref: name}, e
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
	return Fields{maps.Clone(f.OS)}, nil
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
func (f FakeSystem) Send(ctx context.Context, msg string) (Reference, error) {
	defer f.locked("send")()
	return f.change("host", func() { f.Messages = append(f.Messages, msg) })
}
func (f FakeSystem) Diagnostics(context.Context) (Diagnostic, error) {
	defer f.locked("diagnostics")()
	return f.Report, nil
}
