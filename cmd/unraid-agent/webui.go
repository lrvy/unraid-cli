package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/lrvy/unraid-cli/internal/catalog"
	"github.com/lrvy/unraid-cli/internal/config"
	"github.com/lrvy/unraid-cli/internal/disk"
)

type uiRequest struct {
	Expected      string            `json:"expected"`
	PolicyVersion *uint64           `json:"policy_version"`
	Op            string            `json:"op"`
	Service       string            `json:"service"`
	Listen        string            `json:"listen"`
	Cert          string            `json:"tls_cert"`
	Key           string            `json:"tls_key"`
	GraphKey      string            `json:"graphql_key_file"`
	Global        string            `json:"global"`
	Domains       map[string]string `json:"domains"`
	ID            string            `json:"id"`
	Label         string            `json:"label"`
	Actions       []string          `json:"actions"`
	Targets       []string          `json:"targets"`
	Grants        []config.Grant    `json:"grants"`
}
type tokenMeta struct {
	ID      string         `json:"id"`
	Label   string         `json:"label"`
	Created time.Time      `json:"created"`
	Revoked *time.Time     `json:"revoked,omitempty"`
	Actions []string       `json:"actions"`
	Targets []string       `json:"targets"`
	Grants  []config.Grant `json:"grants"`
}

func publicTokens(s config.State) []tokenMeta {
	rows := []tokenMeta{}
	for _, t := range s.Tokens {
		rows = append(rows, tokenMeta{
			ID: t.ID, Label: t.Label, Created: t.Created, Revoked: t.Revoked,
			Actions: t.Actions, Targets: t.Targets, Grants: t.EffectiveGrants(),
		})
	}
	return rows
}

func localAdmin(command string, in io.Reader, out io.Writer) error {
	a := nativeAdmin()
	if command == "service-config" {
		c, _, e := readServiceConfig(a.cfg)
		if e != nil {
			return e
		}
		for _, v := range c.values() {
			if _, e = fmt.Fprintln(out, v); e != nil {
				return e
			}
		}
		return nil
	}
	return a.webui(in, out)
}

// Match the rc script: /mnt/user may exist on rootfs while user shares
// are stopped, and therefore cannot be trusted merely because a path exists.
func readUIState(dir string) (config.State, error) {
	if dir == "/mnt/user" || strings.HasPrefix(dir, "/mnt/user/") {
		mounts, e := os.ReadFile("/proc/self/mountinfo")
		if e != nil {
			return config.Default(), e
		}
		mounted := false
		for line := range strings.Lines(string(mounts)) {
			fields := strings.Fields(line)
			if len(fields) > 5 && fields[4] == "/mnt/user" {
				mounted = true
				break
			}
		}
		if !mounted {
			return config.Default(), os.ErrNotExist
		}
	}
	return config.Load(dir)
}
func (a adminRuntime) webui(in io.Reader, out io.Writer) error {
	var q uiRequest
	d := json.NewDecoder(io.LimitReader(in, 65537))
	d.DisallowUnknownFields()
	if d.Decode(&q) != nil || d.Decode(&struct{}{}) != io.EOF {
		return errors.New("invalid settings request")
	}
	return a.locked(func() error {
		c, old, e := readServiceConfig(a.cfg)
		if e != nil {
			return e
		}
		switch q.Op {
		case "state":
			state, e := readUIState(c.StateDir)
			if e != nil && !os.IsNotExist(e) {
				return errors.New("cannot load agent policy")
			}
			var actions, domains []string
			for _, act := range catalog.Actions {
				actions = append(actions, act.ID)
				if !slices.Contains(domains, act.Domain()) {
					domains = append(domains, act.Domain())
				}
			}
			slices.Sort(actions)
			slices.Sort(domains)
			return json.NewEncoder(out).Encode(map[string]any{"endpoint": c, "generation": disk.Hash(old), "policy_version": state.PolicyVersion, "running": a.rc("status") == nil, "actions": actions, "domains": domains, "mode": state.Mode, "policy": state.Domains, "tokens": publicTokens(state), "state_available": e == nil})
		case "endpoint":
			if q.Expected != disk.Hash(old) {
				return errors.New("endpoint settings changed; reload settings")
			}
			updated := serviceCfg{q.Service, c.StateDir, q.Listen, q.Cert, q.Key, q.GraphKey}
			if e = a.replaceEndpoint(c, updated, old); e != nil {
				return e
			}
			return json.NewEncoder(out).Encode(map[string]bool{"saved": true})
		}
		// Do not accidentally initialize fresh credentials on the rootfs while
		// an array-backed state directory is unavailable.
		if _, e = readUIState(c.StateDir); e != nil {
			return errors.New("the configured agent state is unavailable")
		}
		switch q.Op {
		case "policy":
			args := []string{"set", "--global", q.Global}
			for k, v := range q.Domains {
				args = append(args, "--domain", k+"="+v)
			}
			if q.PolicyVersion == nil {
				return errors.New("missing policy version")
			}
			return policyAtVersion(c.StateDir, args, out, q.PolicyVersion)
		case "issue", "update", "rotate", "revoke":
			return editUIToken(c.StateDir, q, out)
		default:
			return errors.New("unknown settings operation")
		}
	})
}

func editUIToken(dir string, q uiRequest, out io.Writer) error {
	if q.Op == "issue" && (len(q.Label) > 128 || strings.IndexFunc(q.Label, unicode.IsControl) >= 0) {
		return errors.New("invalid token label")
	}
	if q.Op == "issue" || q.Op == "update" {
		if q.Grants != nil {
			if len(q.Grants) > len(catalog.Actions) || slices.ContainsFunc(q.Grants, func(g config.Grant) bool { return len(g.Targets) > 128 }) {
				return errors.New("too many token grants or targets")
			}
		} else if len(q.Actions) > len(catalog.Actions) || len(q.Targets) > 128 || q.Op == "update" && len(q.Targets) == 0 {
			return errors.New("invalid token actions or targets")
		}
	}
	return config.WithLockedState(dir, func(s config.State) error {
		var i int
		var err error
		s.PolicyVersion++
		switch q.Op {
		case "issue":
			i, err = issueToken(&s, q.Label, q.Grants, q.Actions, q.Targets)
		case "rotate", "update":
			i, err = activeToken(s, q.ID)
		case "revoke":
			if err := revokeToken(dir, s, q.ID); err != nil {
				return err
			}
			return json.NewEncoder(out).Encode(map[string]bool{"revoked": true})
		default:
			return errors.New("unknown token operation")
		}
		if err != nil {
			return err
		}
		t := &s.Tokens[i]
		if q.Op == "update" {
			old := *t
			if err := assignGrants(t, q.Grants, q.Actions, q.Targets); err != nil {
				return err
			}
			// Equal summaries alone do not imply equal permissions.
			if !slices.Equal(old.Actions, t.Actions) || !slices.EqualFunc(old.EffectiveGrants(), t.EffectiveGrants(), func(a, b config.Grant) bool {
				return a.Action == b.Action && slices.Equal(a.Targets, b.Targets)
			}) {
				if err := config.Save(dir, s); err != nil {
					return err
				}
			}
			return json.NewEncoder(out).Encode(map[string]any{"updated": true, "id": t.ID, "actions": t.Actions, "targets": t.Targets, "grants": t.EffectiveGrants()})
		}
		secret := generateToken(t)
		if err := config.Save(dir, s); err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(map[string]any{"id": t.ID, "token": secret, "grants": t.EffectiveGrants()})
	})
}
