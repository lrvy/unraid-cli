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
		actions := fs.String("actions", "system.info.get,docker.inspect.get", "comma-separated stable action IDs")
		targets := fs.String("targets", "", "comma-separated permitted target IDs (default: all)")
		var grants []config.Grant
		fs.Func("grant", "action:target,target (repeat once per action)", func(value string) error {
			id, keys, ok := strings.Cut(value, ":")
			if !ok || id == "" || keys == "" {
				return errors.New("expected --grant action:target,target")
			}
			grants = append(grants, config.Grant{Action: id, Targets: strings.Split(keys, ",")})
			return nil
		})
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if fs.NArg() != 0 || *file == "" {
			return errors.New("token issue requires --out NEW_FILE")
		}
		var keys []string
		if *targets != "" {
			keys = strings.Split(*targets, ",")
		}
		i, err := issueToken(&state, *label, grants, strings.Split(*actions, ","), keys)
		if err != nil {
			return err
		}
		if err := saveNewToken(dir, *file, state, i, out); err != nil {
			return err
		}
		if grants == nil {
			// Keep stdout usable as the record ID in scripts.
			if keys == nil {
				fmt.Fprintf(os.Stderr, "Legacy grant: each action %q covers all compatible targets. Use --grant to restrict targets.\n", state.Tokens[i].Actions)
			} else {
				fmt.Fprintf(os.Stderr, "Legacy grant: each action %q gets every target in %q. Use --grant for separate scopes.\n", state.Tokens[i].Actions, keys)
			}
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

func revokeToken(dir string, s config.State, id string) error {
	for i := range s.Tokens {
		if s.Tokens[i].ID == id {
			s.Tokens[i].Revoked = new(time.Now().UTC())
			return config.Save(dir, s)
		}
	}
	return errors.New("unknown token record")
}

func issueToken(s *config.State, label string, grants []config.Grant, actions, targets []string) (int, error) {
	t := config.Token{ID: disk.ID(), Label: label, Created: time.Now().UTC()}
	if err := assignGrants(&t, grants, actions, targets); err != nil {
		return -1, err
	}
	s.Tokens = append(s.Tokens, t)
	return len(s.Tokens) - 1, nil
}

// Both issue and update replace the entire assignment. Explicit grants take
// precedence; a legacy request assigns the same target list to every action.
func assignGrants(t *config.Token, grants []config.Grant, actions, targets []string) error {
	if grants != nil {
		if len(grants) == 0 {
			return errors.New("expected at least one token grant")
		}
		return t.SetGrants(grants)
	}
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
	t.Grants, t.Actions, t.Targets = nil, actions, targets
	// Unrestricted and mixed-kind products cannot be serialized as strict
	// finite grants. Keep their exact legacy product, expanded on demand.
	if targets == nil {
		return nil
	}
	for _, id := range actions {
		for _, target := range targets {
			if !catalog.ValidTokenTarget([]string{id}, target) {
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
