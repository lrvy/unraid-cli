package config

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/lrvy/unraid-cli/internal/catalog"
	"github.com/lrvy/unraid-cli/internal/disk"
)

const (
	RO      = "read_only"
	RW      = "read_write"
	Inherit = "inherit"
)

type Grant struct {
	Action  string   `json:"action"`
	Targets []string `json:"targets"`
}

// AllTargets is explicit: an empty target list is never a wildcard grant.
func (g Grant) AllTargets() bool { return len(g.Targets) == 1 && g.Targets[0] == "*" }

type Token struct {
	ID      string     `json:"id"`
	Label   string     `json:"label"`
	Hash    string     `json:"sha256"`
	Created time.Time  `json:"created"`
	Revoked *time.Time `json:"revoked,omitempty"`
	// Groups and Grants are alternatives. Without groups, an explicit [] of
	// grants denies everything even if the legacy summaries are stale.
	Groups  []string `json:"groups,omitempty"`
	Grants  []Grant  `json:"grants,omitzero"`
	Actions []string `json:"actions"`
	Targets []string `json:"targets"`
}

func expandTokenGroups(groups []string) ([]string, error) {
	if len(groups) == 0 || len(groups) > 32 {
		return nil, errors.New("expected 1 to 32 permission groups")
	}
	return catalog.ExpandGroups(groups)
}

// SetGroups stores the selection, not a snapshot of today's catalog.
func (t *Token) SetGroups(groups []string) error {
	if _, err := expandTokenGroups(groups); err != nil {
		return err
	}
	// Preserve the administrator's order for display, but store each ID once.
	var unique []string
	for _, id := range groups {
		if !slices.Contains(unique, id) {
			unique = append(unique, id)
		}
	}
	t.Groups, t.Grants, t.Actions, t.Targets = unique, nil, nil, nil
	return nil
}

// EffectiveGrants expands groups or the legacy Cartesian product. Only a
// legacy token can have a nil (unrestricted) target list.
func (t Token) EffectiveGrants() []Grant {
	if t.Groups != nil {
		ids, err := expandTokenGroups(t.Groups)
		if err != nil || len(t.Grants) != 0 || t.Actions != nil || t.Targets != nil {
			return []Grant{} // Never fall back to legacy all on invalid input.
		}
		grants := make([]Grant, len(ids))
		for i, id := range ids {
			grants[i] = Grant{Action: id, Targets: []string{"*"}}
		}
		return grants
	}
	if t.Grants != nil {
		return t.Grants
	}
	actions := t.Actions
	if actions == nil {
		for _, a := range catalog.Actions {
			actions = append(actions, a.ID)
		}
	}
	grants := make([]Grant, 0, len(actions))
	for _, action := range actions {
		grants = append(grants, Grant{Action: action, Targets: t.Targets})
	}
	return grants
}

// SetGrants validates the complete replacement before deriving the legacy
// summary. Preserve first occurrence order so saves and fingerprints are stable.
func (t *Token) SetGrants(grants []Grant) error {
	actions := make([]string, 0, len(grants))
	targets := []string{}
	seen := map[string]bool{}
	for _, g := range grants {
		if !slices.ContainsFunc(catalog.Actions, func(a catalog.Action) bool { return a.ID == g.Action }) {
			return fmt.Errorf("unknown action in token grant: %s", g.Action)
		}
		if slices.Contains(actions, g.Action) {
			return fmt.Errorf("duplicate token grant for %s", g.Action)
		}
		if len(g.Targets) == 0 {
			return fmt.Errorf("token grant for %s requires targets", g.Action)
		}
		actions = append(actions, g.Action)
		for _, target := range g.Targets {
			if !g.AllTargets() && !catalog.ValidTokenGrant(g.Action, target) {
				return fmt.Errorf("invalid target for %s", g.Action)
			}
			if !seen[target] {
				seen[target] = true
				targets = append(targets, target)
			}
		}
	}
	t.Grants, t.Actions, t.Targets, t.Groups = grants, actions, targets, nil
	return nil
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

const stateVersion = 2

func Default() State {
	return State{Version: stateVersion, PolicyVersion: 1, Mode: RO, Listen: "127.0.0.1:19443", Domains: map[string]string{}}
}
func (s State) validateAndNormalize() error {
	if s.Version != stateVersion || s.PolicyVersion == 0 || s.Mode != RO && s.Mode != RW || s.Listen == "" || (s.Cert == "") != (s.Key == "") {
		return errors.New("invalid state settings")
	}
	for _, m := range s.Domains {
		if m != Inherit && m != RO && m != RW {
			return errors.New("invalid domain mode")
		}
	}
	ids := map[string]bool{}
	hashes := map[string]bool{}
	for i, t := range s.Tokens {
		b, e := hex.DecodeString(t.Hash)
		if t.ID == "" || ids[t.ID] || e != nil || len(b) != 32 || hashes[string(b)] {
			return errors.New("invalid or duplicate token record")
		}
		if t.Groups != nil {
			if t.Grants != nil || t.Actions != nil || t.Targets != nil {
				return errors.New("invalid token grants")
			}
			if err := s.Tokens[i].SetGroups(t.Groups); err != nil {
				return err
			}
		} else if t.Grants != nil {
			if err := s.Tokens[i].SetGrants(t.Grants); err != nil {
				return err
			}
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
	s.Tokens = slices.Clone(s.Tokens)
	if e := s.validateAndNormalize(); e != nil {
		return e
	}
	return disk.Save(filepath.Join(dir, "state.json"), s)
}
func Load(dir string) (State, error) {
	s := Default()
	s.Version = 1 // A missing version predates write-classified update checks.
	path := filepath.Join(dir, "state.json")
	f, e := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if e != nil {
		return s, e
	}
	defer f.Close()
	// The state directory is private to the agent (0700) and state.json holds
	// token hashes, grants and allowlists. Refuse a file whose type, owner or
	// permissions were widened (e.g. by an older install or an external tool);
	// follow no symlink, since O_NOFOLLOW already closed that path.
	if st, e := f.Stat(); e != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) || st.Sys().(*syscall.Stat_t).Nlink != 1 {
		return s, os.ErrPermission
	}
	d := json.NewDecoder(f)
	d.DisallowUnknownFields()
	e = d.Decode(&s)
	if e == nil && d.Decode(&struct{}{}) != io.EOF {
		e = errors.New("trailing data in state file")
	}
	if e == nil && s.Version == 1 {
		// Explicit grants to these IDs were issued for reads. Require a new
		// grant for the write; preserve nil (all actions) vs empty (none).
		for i := range s.Tokens {
			t := &s.Tokens[i]
			t.Actions = slices.DeleteFunc(t.Actions, catalog.SoftwareUpdateCheck)
			t.Grants = slices.DeleteFunc(t.Grants, func(g Grant) bool { return catalog.SoftwareUpdateCheck(g.Action) })
		}
		s.Version = stateVersion
	}
	if e == nil {
		e = s.validateAndNormalize()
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
