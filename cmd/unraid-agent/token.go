package main

import (
	"crypto/rand"
	"encoding/hex"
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
		return errors.New("expected token issue or token revoke")
	}
	if e := config.Init(dir); e != nil {
		return e
	}
	state, e := config.Load(dir)
	if e != nil {
		return e
	}
	state.PolicyVersion++
	switch args[0] {
	case "init":
		if len(args) != 1 {
			return errors.New("token init takes no arguments")
		}
		return config.Save(dir, state)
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
		}
		var b [32]byte
		rand.Read(b[:])
		secret := hex.EncodeToString(b[:])
		t.Hash = disk.Hash([]byte(secret))
		f, e := os.OpenFile(*file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if e != nil {
			return errors.New("cannot create new private token file")
		}
		if _, e = fmt.Fprintln(f, secret); e == nil {
			e = f.Sync()
		}
		closeErr := f.Close()
		if e != nil || closeErr != nil {
			os.Remove(*file)
			return errors.New("cannot save token file")
		}
		state.Tokens = append(state.Tokens, t)
		if e = config.Save(dir, state); e != nil {
			os.Remove(*file)
			return e
		}
		_, e = fmt.Fprintln(out, t.ID)
		return e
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
		return errors.New("expected token issue or token revoke")
	}
}
