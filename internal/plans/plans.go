package plans

import (
	"path/filepath"
	"time"

	"github.com/lrvy/unraid-cli/internal/backends"
	"github.com/lrvy/unraid-cli/internal/config"
	"github.com/lrvy/unraid-cli/internal/disk"
)

type Plan struct {
	backends.Binding                   // Optional top-level backend, native_version and capability_versions.
	ID               string            `json:"id"`
	Owner            string            `json:"owner"`
	Action           string            `json:"action"`
	InputHash        string            `json:"input_hash"`
	Targets          []string          `json:"targets"`
	Versions         map[string]string `json:"versions"`
	PolicyVersion    uint64            `json:"policy_version"`
	PolicyHash       string            `json:"policy_hash"`
	Expires          time.Time         `json:"expires"`
}

func (p Plan) CheckBinding(current backends.Binding) error {
	// v0.1 does not migrate plans written before backend pinning. An unbound
	// plan is stale and must be created again; it is never dispatched locally.
	if p.Backend == "" || p.NativeVersion == "" {
		return backends.ErrBackendChanged{}
	}
	return p.Binding.Check(current)
}

type Store struct{ Dir string }

func (s Store) Save(p Plan) error {
	return disk.Save(filepath.Join(s.Dir, "plans", disk.Hash([]byte(p.ID))+".json"), p)
}
func (s Store) Get(id string) (p Plan, e error) {
	e = disk.Load(filepath.Join(s.Dir, "plans", disk.Hash([]byte(id))+".json"), &p)
	return
}

func (s Store) New(owner, action, hash string, targets []string, state config.State, expires time.Time) Plan {
	return Plan{ID: disk.ID(), Owner: owner, Action: action, InputHash: hash, Targets: targets, Versions: map[string]string{}, PolicyVersion: state.PolicyVersion, PolicyHash: state.Fingerprint(), Expires: expires}
}
