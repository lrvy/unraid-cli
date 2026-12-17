// Package runs stores one authoritative record per (subject, request ID).
package runs

import (
	"encoding/json"
	"github.com/lrvy/unraid-cli/internal/disk"
	"path/filepath"
	"time"
)

type Result struct {
	Target   string `json:"target"`
	Status   string `json:"status"`
	Evidence any    `json:"evidence,omitempty"`
	// Unknown with NotStarted distinguishes a refused member from a lost reply.
	NotStarted bool `json:"not_started,omitzero"`
}
type Run struct {
	ID        string   `json:"id"`
	RequestID string   `json:"request_id"`
	Owner     string   `json:"owner"`
	Action    string   `json:"action"`
	InputHash string   `json:"input_hash"`
	Targets   []string `json:"targets"`
	// Dependencies are grant keys, not dispatched targets or outcome rows.
	Dependencies  []string `json:"dependencies,omitempty"`
	PolicyVersion uint64   `json:"policy_version,omitzero"`
	// Members expands a selector in dispatch order. An empty expansion is
	// distinct from a legacy receipt with no recorded expansion.
	Members          []string  `json:"members,omitzero"`
	Dispatching      string    `json:"dispatching,omitempty"`
	NetworkProviders []string  `json:"network_providers,omitempty"`
	Status           string    `json:"status"`
	Created          time.Time `json:"created"`
	Results          []Result  `json:"results"`
}

func (r Run) DispatchTargets() []string {
	if r.Members != nil {
		return r.Members
	}
	return r.Targets
}

type Store struct{ Dir string }

func ID(subject, key string) string {
	b, _ := json.Marshal([]string{subject, key})
	return disk.Hash(b)
}
func (s Store) Save(r Run) error {
	return disk.Save(filepath.Join(s.Dir, "runs", disk.Hash([]byte(r.ID))+".json"), r)
}
func (s Store) Get(id string) (r Run, e error) {
	e = disk.Load(filepath.Join(s.Dir, "runs", disk.Hash([]byte(id))+".json"), &r)
	return
}
func Final(results []Result) string {
	n := 0
	unknown := false
	for _, r := range results {
		if r.Status == "succeeded" {
			n++
		}
		unknown = unknown || r.Status == "unknown"
	}
	switch {
	case n == len(results):
		return "succeeded"
	case n > 0:
		return "partial"
	case unknown:
		return "unknown"
	default:
		return "failed"
	}
}
