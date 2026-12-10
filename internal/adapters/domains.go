package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// ErrNotApplied means the adapter can prove no change was made. Other write
// errors are ambiguous and the gateway must not automatically retry.
var ErrNotApplied = errors.New("native change not applied")

// Version identifies the resource/config generation used for preflight, not the
// poll time. Keys are qualified (share:name, user:name, etc.) except for host.
type Versioner interface {
	Version(context.Context, string) (string, error)
}
type Fields struct {
	Values map[string]string `json:"values"`
}
type List[T any] struct {
	Items []T `json:"items"`
}
type Disk struct {
	ID     string          `json:"id"`
	Device string          `json:"device"`
	SMART  json.RawMessage `json:"smart"`
}
type UPS struct {
	Available bool              `json:"available"`
	Reason    string            `json:"reason,omitempty"`
	Values    map[string]string `json:"values,omitempty"`
}
type HostInfo struct {
	Hostname string `json:"hostname"`
	Uptime   int64  `json:"uptime_seconds"`
	Version  string `json:"version"`
}
type Clock struct {
	Time time.Time `json:"time"`
}
type Reference struct {
	Ref       string     `json:"ref"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
}
type Diagnostic struct {
	Filename string
	Bytes    []byte
}

// An empty list selector is passed only for an unrestricted token. Otherwise
// each requested resource must be authorized before calling the adapter.
type Storage interface {
	Versioner
	Array(context.Context) (Fields, error)
	Disks(context.Context, string) (List[Disk], error)
	Maintenance(context.Context, string, bool) (Reference, error)
	Parity(context.Context) (Fields, error)
	ChangeParity(context.Context, bool) (Reference, error)
}
type Shares interface {
	Versioner
	Names(context.Context, string) (List[string], error)
	Config(context.Context, string) (Fields, error)
	Update(context.Context, string, map[string]string) (Reference, error)
	Files(context.Context, string, string) (List[string], error)
}
type VMs interface {
	Versioner
	Domains(context.Context, string) (List[string], error)
	Lifecycle(context.Context, string, bool) (Reference, error)
	Snapshot(context.Context, string, string) (Reference, error)
}
type Network interface {
	Versioner
	Interfaces(context.Context) (List[json.RawMessage], error)
	Routes(context.Context) (List[json.RawMessage], error)
	Settings(context.Context) (Fields, error)
	Hostname(context.Context, string) (Reference, error)
}

// SealCredential is supplied by the gateway and bound to the authenticated
// owner, action and user. Adapters cannot choose a broader scope.
type SealCredential func(secret string) Reference

type Identity interface {
	Versioner
	Users(context.Context, string) (List[string], error)
	ShareAccess(context.Context, string, []string, string) (Reference, error)
	Credential(context.Context, string, string, SealCredential) (Reference, error)
}
type Software interface {
	Versioner
	Plugins(context.Context, string) (List[string], error)
	Plugin(context.Context, string, bool) (Reference, error)
	OSUpdate(context.Context) (Fields, error)
}
type Hardware interface {
	Sensors(context.Context) (Fields, error)
	USB(context.Context) (Fields, error)
	UPS(context.Context) (UPS, error)
}
type Notifier interface {
	Send(context.Context, string) (Reference, error)
}
type System interface {
	Info(context.Context) (HostInfo, error)
	Versioner
	Notifier
	Time(context.Context) (Clock, error)
	SetTime(context.Context, time.Time) (Reference, error)
	Notifications(context.Context) (List[string], error)
	Diagnostics(context.Context) (Diagnostic, error)
}
type Adapters struct {
	Backend  string
	Docker   DockerAPI
	Exec     Execer
	Storage  Storage
	Shares   Shares
	VMs      VMs
	Network  Network
	Identity Identity
	Software Software
	Hardware Hardware
	System   System
}
