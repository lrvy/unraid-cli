package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/lrvy/unraid-cli/internal/catalog"
	"github.com/lrvy/unraid-cli/internal/config"
	"github.com/lrvy/unraid-cli/internal/disk"
)

// tokenPermissions is the shared CLI and settings input. Non-nil slices
// distinguish explicit options (even empty ones) from omitted options.
type tokenPermissions struct {
	Grants  []config.Grant `json:"grants"`
	Groups  []string       `json:"groups"`
	Actions []string       `json:"actions"`
	Targets []string       `json:"targets"`
}

// Local, offline administration. A token is issued to a new private file;
// stdout contains only its non-secret record ID. Serialize local admin edits.
func tokenCommand(dir string, args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New("expected token init, issue, rotate or revoke")
	}
	return config.WithLockedState(dir, func(state config.State) error {
		return editTokens(dir, state, args, out)
	})
}

func editTokens(dir string, state config.State, args []string, out io.Writer) error {
	state.PolicyVersion++
	switch args[0] {
	case "list":
		if len(args) != 1 {
			return errors.New("token list takes no arguments")
		}
		return json.NewEncoder(out).Encode(publicTokens(state))
	case "init":
		if len(args) != 1 {
			return errors.New("token init takes no arguments")
		}
		return nil
	case "issue":
		fs := flag.NewFlagSet("issue", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		file := fs.String("out", "", "new token file")
		label := fs.String("label", "", "token label")
		var permissions tokenPermissions
		fs.Func("actions", "comma-separated stable action IDs", func(value string) error {
			permissions.Actions = strings.Split(value, ",")
			return nil
		})
		fs.Func("targets", "comma-separated permitted target IDs (default: all)", func(value string) error {
			permissions.Targets = []string{}
			if value != "" {
				permissions.Targets = strings.Split(value, ",")
			}
			return nil
		})
		fs.Func("group", "permission group IDs (repeatable or comma-separated)", func(value string) error {
			for id := range strings.SplitSeq(value, ",") {
				permissions.Groups = append(permissions.Groups, strings.TrimSpace(id))
			}
			return nil
		})
		fs.Func("template", "token template ID", func(id string) error {
			for _, preset := range catalog.TokenTemplates() {
				if preset.ID == id {
					permissions.Groups = append(permissions.Groups, preset.Groups...)
					return nil
				}
			}
			return fmt.Errorf("unknown token template %q", id)
		})
		fs.Func("grant", "action:target,target (repeat once per action)", func(value string) error {
			id, keys, ok := strings.Cut(value, ":")
			if !ok || id == "" || keys == "" {
				return errors.New("expected --grant action:target,target")
			}
			permissions.Grants = append(permissions.Grants, config.Grant{Action: id, Targets: strings.Split(keys, ",")})
			return nil
		})
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if fs.NArg() != 0 || *file == "" {
			return errors.New("token issue requires --out NEW_FILE")
		}
		if permissions.Grants == nil && permissions.Groups == nil && permissions.Actions == nil {
			permissions.Actions = []string{"system.info.get", "docker.inspect.get"}
		}
		i, err := issueToken(&state, *label, permissions)
		if err != nil {
			return err
		}
		if err := saveNewToken(dir, *file, state, i, out); err != nil {
			return err
		}
		// Keep stdout usable as the record ID in scripts.
		t := state.Tokens[i]
		switch {
		case t.Groups != nil:
			fmt.Fprintf(os.Stderr, "Permission groups: %s (%d actions, all targets). Write includes Read; Exec is separate.\n", strings.Join(t.Groups, ", "), len(t.EffectiveGrants()))
		case permissions.Grants == nil && len(permissions.Targets) == 0:
			fmt.Fprintf(os.Stderr, "Legacy grant: each action %q covers all compatible targets. Use --grant to restrict targets.\n", t.Actions)
		case permissions.Grants == nil:
			fmt.Fprintf(os.Stderr, "Legacy grant: each action %q gets every target in %q. Use --grant for separate scopes.\n", t.Actions, permissions.Targets)
		}
		return nil
	case "rotate":
		fs := flag.NewFlagSet("rotate", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		path := fs.String("out", "", "new private token file")
		if len(args) < 2 || fs.Parse(args[2:]) != nil || fs.NArg() != 0 || *path == "" {
			return errors.New("token rotate requires a record ID and --out NEW_FILE")
		}
		i, err := activeToken(state, args[1])
		if err != nil {
			return err
		}
		return saveNewToken(dir, *path, state, i, out)
	case "revoke":
		if len(args) != 2 {
			return errors.New("token revoke requires record ID")
		}
		return revokeToken(dir, state, args[1])
	default:
		return errors.New("expected token init, issue, rotate or revoke")
	}
}

func activeToken(s config.State, id string) (int, error) {
	i := slices.IndexFunc(s.Tokens, func(t config.Token) bool { return t.ID == id })
	if i < 0 || s.Tokens[i].Revoked != nil {
		return -1, errors.New("unknown or revoked token")
	}
	return i, nil
}

// revokeToken deletes the token record outright. A revoked token has no
// further use — keeping the row only cluttered the settings page. Legacy
// state files that still carry a revoked record stay readable (auth treats a
// revoked record as unusable), but nothing new writes one.
func revokeToken(dir string, s config.State, id string) error {
	for i := range s.Tokens {
		if s.Tokens[i].ID == id {
			s.Tokens = append(s.Tokens[:i], s.Tokens[i+1:]...)
			return config.Save(dir, s)
		}
	}
	return errors.New("unknown token record")
}

func issueToken(s *config.State, label string, permissions tokenPermissions) (int, error) {
	t := config.Token{ID: disk.ID(), Label: label, Created: time.Now().UTC()}
	if err := permissions.assign(&t); err != nil {
		return -1, err
	}
	s.Tokens = append(s.Tokens, t)
	return len(s.Tokens) - 1, nil
}

// Both issue and update replace the entire assignment. Never merge an
// explicit scope with groups or silently ignore a legacy target restriction.
func (p tokenPermissions) assign(t *config.Token) error {
	legacy := p.Actions != nil || p.Targets != nil
	if p.Groups != nil && (p.Grants != nil || legacy) || p.Grants != nil && legacy {
		return errors.New("invalid token grants")
	}
	if p.Groups != nil {
		return t.SetGroups(p.Groups)
	}
	if p.Grants != nil {
		if len(p.Grants) == 0 {
			return errors.New("expected at least one token grant")
		}
		return t.SetGrants(p.Grants)
	}
	actions, targets := p.Actions, p.Targets
	if len(actions) == 0 {
		return errors.New("expected at least one token action")
	}
	for i, id := range actions {
		if !slices.ContainsFunc(catalog.Actions, func(a catalog.Action) bool { return a.ID == id }) || slices.Contains(actions[:i], id) {
			return errors.New("unknown or duplicate action in token grant")
		}
	}
	for _, target := range targets {
		if !catalog.ValidTokenTarget(actions, target) {
			return errors.New("invalid target for selected actions")
		}
	}
	if len(targets) == 0 {
		targets = nil // Legacy issue only: unrestricted targets.
	}
	t.Groups, t.Grants, t.Actions, t.Targets = nil, nil, actions, targets
	// Unrestricted and mixed-kind products cannot be serialized as strict
	// finite grants. Keep their exact legacy product, expanded on demand.
	if targets == nil {
		return nil
	}
	for _, id := range actions {
		for _, target := range targets {
			if !catalog.ValidTokenGrant(id, target) {
				return nil
			}
		}
	}
	return t.SetGrants(t.EffectiveGrants())
}

func generateToken(t *config.Token) string {
	var b [32]byte
	rand.Read(b[:])
	secret := hex.EncodeToString(b[:])
	t.Hash = disk.Hash([]byte(secret))
	return secret
}

// Persist the credential in a new private file before publishing its digest.
// Rotation retains the original subject, label and grants.
func saveNewToken(dir, path string, state config.State, index int, out io.Writer) error {
	secret := generateToken(&state.Tokens[index])
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return errors.New("cannot create new private token file")
	}
	if _, err = fmt.Fprintln(f, secret); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		os.Remove(path)
		return errors.New("cannot save token file")
	}
	if err = config.Save(dir, state); err != nil {
		os.Remove(path)
		return err
	}
	_, err = fmt.Fprintln(out, state.Tokens[index].ID)
	return err
}
