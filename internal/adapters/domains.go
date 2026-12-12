package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"io"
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
	UnraidVersion string `json:"unraid_version,omitempty"`
	Hostname      string `json:"hostname"`
	Uptime        int64  `json:"uptime_seconds"`
	Version       string `json:"version"`
}
type MemoryUsage struct {
	TotalBytes     uint64 `json:"total_bytes"`
	UsedBytes      uint64 `json:"used_bytes"`
	FreeBytes      uint64 `json:"free_bytes"`
	AvailableBytes uint64 `json:"available_bytes"`
	CachedBytes    uint64 `json:"cached_bytes"`
	SwapTotalBytes uint64 `json:"swap_total_bytes"`
	SwapUsedBytes  uint64 `json:"swap_used_bytes"`
}
type SystemResources struct {
	CPUPercent float64     `json:"cpu_percent"`
	Load1      float64     `json:"load1"`
	Load5      float64     `json:"load5"`
	Load15     float64     `json:"load15"`
	Cores      int         `json:"cores"`
	Memory     MemoryUsage `json:"memory"`
}
type DiskUsage struct {
	Mount        string  `json:"mount"`
	TotalBytes   uint64  `json:"total_bytes"`
	UsedBytes    uint64  `json:"used_bytes"`
	FreeBytes    uint64  `json:"free_bytes"`
	UsagePercent float64 `json:"usage_percent"`
}
type Clock struct {
	Time time.Time `json:"time"`
}
type Reference struct {
	KeyID     string            `json:"key_id,omitempty"`
	Values    map[string]string `json:"values,omitempty"`
	Ref       string            `json:"ref"`
	ExpiresAt *time.Time        `json:"expires_at,omitempty"`
	VMState   string            `json:"vm_state,omitempty"`
}
type Diagnostic struct {
	Filename string
	Bytes    []byte
}

// An empty list selector is passed only for an unrestricted token. Otherwise
// each requested resource must be authorized before calling the adapter.
type Storage interface {
	FlashVersion(context.Context) (string, error)
	FlashBackup(context.Context, string, int, io.Writer, func() error) error
	SavedFlash(context.Context, string, io.Writer) error
	TopologyVersion(context.Context, string, map[string]any) (string, error)
	ChangeTopology(context.Context, string, map[string]any, string) (Reference, error)
	FSCheckVersion(ctx context.Context, action, id, mode string) (string, error)
	ChangeFSCheck(ctx context.Context, action, id, mode, state, run, expected string) (string, Reference, error)
	ObserveFSCheck(ctx context.Context, state, run string) (string, Reference, error)
	DiskAdminVersion(context.Context, string, string, map[string]any) (string, error)
	ChangeDiskAdmin(context.Context, string, string, map[string]any, ...string) (Reference, error)
	ScheduleVersion(context.Context, string, map[string]any) (string, error)
	UpdateSchedule(context.Context, string, map[string]any, ...string) (Reference, error)
	TrimVersion(context.Context, string) (string, error)
	StartTrim(context.Context, string, string, string, string) (Reference, error)
	ObserveTrim(context.Context, string, string, string) (string, Reference, error)
	Versioner
	Array(context.Context) (Fields, error)
	ChangeArray(context.Context, bool) (Reference, error)
	SpinVersion(context.Context, string) (string, error)
	Spin(context.Context, string, bool) (Reference, error)
	MoverVersion(context.Context) (string, error)
	StartMover(ctx context.Context, stateDir, runID string) error
	ObserveMover(ctx context.Context, stateDir, runID string) (string, Reference, error)
	MoverSettingsVersion(context.Context) (string, error)
	UpdateMoverSettings(context.Context, map[string]string) (Reference, error)
	NewPermsVersion(ctx context.Context, key string) (string, error)
	ApplyNewPerms(ctx context.Context, id string) (Reference, error)
	HostStorageVersion(ctx context.Context, action string) (string, error)
	Disks(context.Context, string) (List[Disk], error)
	Usage(context.Context) (List[DiskUsage], error)
	PoolVersion(ctx context.Context, action, diskID, pool, operation string) (string, error)
	PoolStatus(ctx context.Context, action, diskID, pool, operation string) (Fields, error)
	PoolScheduleVersion(ctx context.Context, action, pool string, schedule PoolSchedule) (string, error)
	SetPoolSchedule(ctx context.Context, action, pool, expectedVersion string, schedule PoolSchedule) (Reference, error)
	ChangePool(ctx context.Context, action, diskID, pool, operation, stateDir, runID, expectedVersion string) (string, Reference, error)
	ObservePool(ctx context.Context, stateDir, runID string) (string, Reference, error)
	Parity(context.Context) (Fields, error)
	ChangeParity(ctx context.Context, operation string) (Reference, error)
	ParityHistory(context.Context) (List[ParityRecord], error)
}
type Shares interface {
	Versioner
	Queue(context.Context) (ShareQueue, error)
	QueueDispatchVersion(context.Context, string, string, ShareQueueDispatch) (string, error)
	DispatchQueue(context.Context, string, ShareQueueDispatch) (Reference, error)
	QueueVersion(context.Context, string, ShareQueueChange) (string, error)
	ChangeQueue(context.Context, string, ShareQueueChange) (Reference, error)
	CurrentJob(context.Context) (Fields, error)
	JobVersion(context.Context, string) (string, error)
	CancelJob(context.Context, string) (Reference, error)
	RenameVersion(ctx context.Context, key, source, target string) (string, error)
	Rename(ctx context.Context, source, target string) (Reference, error)
	FileProperties(ctx context.Context, id string, paths []string) (ShareProperties, error)
	DirectoryVersion(ctx context.Context, id, path string) (string, error)
	CreateDirectory(ctx context.Context, id, path string) (Reference, error)
	SearchFiles(ctx context.Context, id, path, pattern string, limit int) (ShareSearchResult, error)
	ShareConfigVersion(ctx context.Context, action, key string, fields map[string]string) (string, error)
	ChangeShare(ctx context.Context, action, id string, fields map[string]string) (Reference, error)
	ComputeUsage(ctx context.Context, id string) (Fields, error)
	ReadFile(ctx context.Context, id, path string) (Diagnostic, error)
	FileVersion(ctx context.Context, key, action string, request ShareFileChange) (string, error)
	ChangeFile(ctx context.Context, action string, request ShareFileChange) (Reference, error)
	Names(context.Context, string) (List[string], error)
	Config(context.Context, string) (Fields, error)
	Update(context.Context, string, map[string]string) (Reference, error)
	Files(context.Context, string, string) (List[string], error)
}
type VMs interface {
	ExternalSnapshots(context.Context, string) (Fields, error)
	VirtIOInfo(context.Context, string) (Fields, error)
	DiskConfiguration(context.Context, string) (Fields, error)
	ManageVersion(context.Context, string, string, map[string]any) (string, error)
	Manage(context.Context, string, map[string]any, ...string) (Reference, error)
	Configuration(context.Context, string) (Fields, error)
	Log(context.Context, string, int) (Fields, error)
	Versioner
	Domains(context.Context, string) (List[string], error)
	Usage(context.Context, string) (Fields, error)
	Resize(ctx context.Context, id, action string, value int) (Reference, error)
	DefinitionVersion(ctx context.Context, key string) (string, error)
	AutostartVersion(context.Context, string) (string, error)
	SetAutostart(context.Context, string, bool) (Reference, error)
	Lifecycle(ctx context.Context, id, operation string) (Reference, error)
	Snapshot(context.Context, string, string) (Reference, error)
	ListSnapshots(context.Context, string) (List[string], error)
	// SnapshotVersion binds a saved snapshot's definition as well as the VM generation.
	SnapshotVersion(ctx context.Context, key string) (string, error)
	RevertSnapshot(context.Context, string, string) (Reference, error)
	DeleteSnapshot(context.Context, string, string) (Reference, error)
}
type Network interface {
	EthernetVersion(ctx context.Context, key string) (string, error)
	ChangeEthernet(ctx context.Context, action, iface string, change EthernetChange) (Reference, error)
	TopologyVersion(ctx context.Context, action, iface string, previous, members []string) (string, error)
	UpdateTopology(ctx context.Context, action, iface string, previous, members []string, mode int) (Reference, error)
	ExtraVersion(ctx context.Context) (string, error)
	UpdateExtra(ctx context.Context, include, exclude []string) (Reference, error)
	Versioner
	Interfaces(context.Context) (List[json.RawMessage], error)
	Routes(context.Context) (List[json.RawMessage], error)
	Settings(context.Context) (Fields, error)
	TailscaleVersion(context.Context) (string, error)
	InstallTailscale(context.Context) (Reference, error)
	ProvisionCertificateVersion(context.Context) (string, error)
	ProvisionCertificate(context.Context) (Reference, error)
	CertificateVersion(context.Context) (string, error)
	UpdateCertificate(context.Context, string) (Reference, error)
	SSHVersion(context.Context) (string, error)
	UpdateSSH(context.Context, bool, int) (Reference, error)
	ProxyVersion(context.Context) (string, error)
	UpdateProxy(context.Context, int, map[string]string, string) (Reference, error)
	WireGuardVersion(context.Context, string) (string, error)
	ChangeWireGuard(context.Context, string, string, WireGuardChange) (Reference, error)
	WirelessVersion(context.Context, string) (string, error)
	UpdateWireless(context.Context, string, bool, string, string) (Reference, error)
	ADVersion(context.Context, string) (string, error)
	ChangeAD(context.Context, string, string, string, string) (Reference, error)
	RuleVersion(context.Context) (string, error)
	NetworkRuleStatus(context.Context) (Fields, error)
	UpdateRules(ctx context.Context, names, macs []string) (Reference, error)
	RouteVersion(context.Context, string) (string, error)
	ChangeRoute(ctx context.Context, target, gateway, iface string, metric int, add bool) (Reference, error)
	ServiceVersion(ctx context.Context, action string) (string, error)
	UpdateService(ctx context.Context, action string, fields map[string]string) (Reference, error)
	Hostname(context.Context, string) (Reference, error)
}

// SealCredential is supplied by the gateway and bound to the authenticated
// owner, action and user. Adapters cannot choose a broader scope.
type SealCredential func(secret string) Reference

type Identity interface {
	Versioner
	AccountStatus(context.Context) (AccountStatus, error)
	SSHKeys(context.Context) (List[string], error)
	SSHKeyVersion(context.Context) (string, error)
	SetSSHKeys(context.Context, string, string, bool) (Reference, error)
	AccessVersion(context.Context, string) (string, error)
	OnboardingState(context.Context) (OnboardingState, error)
	RegistrationStatus(context.Context) (RegistrationStatus, error)
	RegistrationVersion(context.Context) (string, error)
	InstallRegistrationKey(context.Context, string) (Reference, error)
	Avatar(context.Context, string, []byte, bool) (Reference, error)
	UserVersion(ctx context.Context, action, key string) (string, error)
	ChangeUser(ctx context.Context, action, user, description, secret string) (Reference, error)
	Users(context.Context, string) (List[string], error)
	ShareAccess(context.Context, string, []string, string) (Reference, error)
	Credential(context.Context, string, string, SealCredential) (Reference, error)
}
type Software interface {
	IgnoredReleases(ctx context.Context, target string) (List[string], error)
	IgnoredVersion(ctx context.Context, action string, versions []string) (string, error)
	ChangeIgnored(ctx context.Context, action string, versions []string, expected string) (Reference, error)
	NextbootPlugins(context.Context, string) (List[NextbootPlugin], error)
	StageNextboot(ctx context.Context, id, targetVersion, expectedGeneration string) (Reference, error)
	InactivePlugins(ctx context.Context, id, state string) (List[InactivePlugin], error)
	InactiveVersion(ctx context.Context, id, state, digest string) (string, error)
	DeleteInactive(ctx context.Context, id, state, digest string) (Reference, error)
	CommunitySearch(ctx context.Context, id, term string) (List[CommunityApp], error)
	CommunityVersion(context.Context, string) (string, error)
	CommunityInstall(context.Context, string) (Reference, error)
	Versioner
	PluginInventory(context.Context, string) (PluginInventory, error)
	Languages(context.Context, string) (List[LanguagePack], error)
	CheckPlugin(context.Context, string) (Fields, error)
	CheckLanguage(context.Context, string) (Fields, error)
	ChangePlugin(ctx context.Context, action, id, raw string) (Reference, error)
	PluginVersion(ctx context.Context, action, key, raw string) (string, error)
	OSCancelVersion(ctx context.Context, from, to string) (string, error)
	CancelOS(ctx context.Context, from, to, generation string, state ...string) (Reference, error)
	RecoverOSCancel(ctx context.Context, stateDir, runID string) (Reference, error)
	OSPrepareVersion(ctx context.Context, selection OSReleaseSelection) (string, error)
	PrepareOS(ctx context.Context, selection OSReleaseSelection, expectedGeneration string) (Reference, error)
	OSRefreshVersion(context.Context) (string, error)
	RefreshOS(ctx context.Context, expectedGeneration string) (Reference, error)
	OSVersion(ctx context.Context, action string, prepared ...PreparedOSRelease) (string, error)
	OSIntent(ctx context.Context, action, expected string, prepared ...PreparedOSRelease) (Reference, error)
	OSChange(ctx context.Context, action, intent string, prepared ...PreparedOSRelease) (Reference, error)
	OSVerify(context.Context, string) (bool, error)
	Plugin(context.Context, string, bool) (Reference, error)
	OSUpdate(context.Context) (Fields, error)
}
type Hardware interface {
	RecreatePinnedContainer(context.Context, map[string]any, string) (map[string]any, error)
	ChangeVFIOGroup(context.Context, map[string]any) (map[string]map[string]any, error)
	HardwareVersion(context.Context, string, string, map[string]any) (string, error)
	HardwareReport(context.Context, string) (HardwareReport, error)
	ChangeHardware(context.Context, string, string, map[string]any) (map[string]any, error)
	VerifyHardwareBoot(context.Context, string, string, map[string]any) (map[string]any, bool, error)
	Sensors(context.Context) (Fields, error)
	USB(context.Context) (Fields, error)
	UPS(context.Context) (UPS, error)
}
type Notifier interface {
	Send(ctx context.Context, event, message string) (Reference, error)
}
type System interface {
	SystemManagement
	Info(context.Context) (HostInfo, error)
	Resources(context.Context) (SystemResources, error)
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
