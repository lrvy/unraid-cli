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
	return editTokenWithPublisher(dir, state, args, out, saveNewToken)
}

func editTokenWithPublisher(dir string, state config.State, args []string, out io.Writer, publish func(string, string, config.State, int, io.Writer) error) error {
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
		if fs.Parse(args[1:]) != nil || fs.NArg() != 0 || *file == "" {
			return errors.New("token issue requires --out NEW_FILE")
		}
		t := config.Token{ID: disk.ID(), Label: *label, Created: time.Now().UTC(), Actions: strings.Split(*actions, ",")}
		for _, id := range t.Actions {
			found := false
			for _, a := range catalog.Actions {
				found = found || a.ID == id
			}
			if !found {
				return errors.New("unknown action in token grant")
			}
		}
		if *targets != "" {
			t.Targets = strings.Split(*targets, ",")
			for _, target := range t.Targets {
				if !catalog.ValidTokenTarget(t.Actions, target) {
					return errors.New("invalid target for selected actions: " + target)
				}
			}
		}
		state.Tokens = append(state.Tokens, t)
		return publish(dir, *file, state, len(state.Tokens)-1, out)
	case "rotate":
		fs := flag.NewFlagSet("rotate", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		path := fs.String("out", "", "new private token file")
		if len(args) < 2 || fs.Parse(args[2:]) != nil || fs.NArg() != 0 || *path == "" {
			return errors.New("token rotate requires a record ID and --out NEW_FILE")
		}
		for i, t := range state.Tokens {
			if t.ID == args[1] && t.Revoked == nil {
				return publish(dir, *path, state, i, out)
			}
		}
		return errors.New("unknown or revoked token")
	case "revoke":
		if len(args) != 2 {
			return errors.New("token revoke requires record ID")
		}
		for i := range state.Tokens {
			if state.Tokens[i].ID == args[1] {
				now := time.Now().UTC()
				state.Tokens[i].Revoked = &now
				return config.Save(dir, state)
			}
		}
		return errors.New("unknown token record")
	default:
		return errors.New("expected token init, issue, rotate or revoke")
	}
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
