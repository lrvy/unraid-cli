package config

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/lrvy/unraid-cli/internal/disk"
	"io"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"time"
)

const (
	RO      = "read_only"
	RW      = "read_write"
	Inherit = "inherit"
)

type Token struct {
	ID      string     `json:"id"`
	Label   string     `json:"label"`
	Hash    string     `json:"sha256"`
	Created time.Time  `json:"created"`
	Revoked *time.Time `json:"revoked,omitempty"`
	Actions []string   `json:"actions"`
	Targets []string   `json:"targets"`
}
type State struct {
	Version                int                   `json:"version"`
	PolicyVersion          uint64                `json:"policy_version"`
	Mode                   string                `json:"mode"`
	Domains                map[string]string     `json:"domains"`
	Tokens                 []Token               `json:"tokens"`
	Listen                 string                `json:"listen"`
	Cert                   string                `json:"tls_cert"`
	Key                    string                `json:"tls_key"`
	Allowlist              [][]string            `json:"exec_allowlist"`
	ContainerAllowlist     map[string][][]string `json:"container_exec_allowlist,omitempty"`
	NotificationReceiptURL string                `json:"notification_receipt_url,omitempty"`
}

func Default() State {
	return State{Version: 1, PolicyVersion: 1, Mode: RO, Listen: "127.0.0.1:19443", Domains: map[string]string{}}
}
func (s State) validate() error {
	if s.Version != 1 || s.PolicyVersion == 0 || s.Mode != RO && s.Mode != RW || s.Listen == "" || (s.Cert == "") != (s.Key == "") {
		return errors.New("invalid state settings")
	}
	for _, m := range s.Domains {
		if m != Inherit && m != RO && m != RW {
			return errors.New("invalid domain mode")
		}
	}
	ids := map[string]bool{}
	hashes := map[string]bool{}
	for _, t := range s.Tokens {
		b, e := hex.DecodeString(t.Hash)
		if t.ID == "" || ids[t.ID] || e != nil || len(b) != 32 || hashes[string(b)] {
			return errors.New("invalid or duplicate token record")
		}
		ids[t.ID] = true
		hashes[string(b)] = true
	}
	if endpoint := s.NotificationReceiptURL; endpoint != "" {
		u, err := url.Parse(endpoint)
		if err != nil || u.User != nil || u.Hostname() == "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
			return errors.New("invalid notification receipt endpoint")
		}
		ip, _ := netip.ParseAddr(u.Hostname())
		if u.Scheme != "https" && !(u.Scheme == "http" && ip.IsLoopback()) {
			return errors.New("notification receipt endpoint requires HTTPS or loopback HTTP")
		}
	}
	for id, rules := range s.ContainerAllowlist {
		b, err := hex.DecodeString(id)
		if err != nil || len(b) != 32 || hex.EncodeToString(b) != id {
			return errors.New("container exec policy requires a full container ID")
		}
		if err := validateCommands(rules); err != nil {
			return err
		}
	}
	return validateCommands(s.Allowlist)
}

func validateCommands(rules [][]string) error {
	for _, a := range rules {
		if len(a) == 0 || !filepath.IsAbs(a[0]) {
			return errors.New("exec rule requires an absolute executable")
		}
	}
	return nil
}
func Save(dir string, s State) error {
	if e := s.validate(); e != nil {
		return e
	}
	return disk.Save(filepath.Join(dir, "state.json"), s)
}
func Load(dir string) (State, error) {
	s := Default()
	f, e := os.Open(filepath.Join(dir, "state.json"))
	if e != nil {
		return s, e
	}
	defer f.Close()
	d := json.NewDecoder(f)
	d.DisallowUnknownFields()
	e = d.Decode(&s)
	if e == nil && d.Decode(&struct{}{}) != io.EOF {
		e = errors.New("trailing data in state file")
	}
	if e == nil {
		e = s.validate()
	}
	return s, e
}
func Init(dir string) error {
	_, e := Load(dir)
	if !errors.Is(e, os.ErrNotExist) {
		return e
	}
	return WithLockedState(dir, func(State) error { return nil })
}

// Fingerprint also detects local edits that omitted a policy counter bump.
func (s State) Fingerprint() string { b, _ := json.Marshal(s); return disk.Hash(b) }
