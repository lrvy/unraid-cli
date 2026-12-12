package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"strings"

	"github.com/lrvy/unraid-cli/internal/catalog"
	"github.com/lrvy/unraid-cli/internal/config"
)

const policyUsage = "usage: policy get | policy set [--global read_only|read_write] [--domain NAME=read_only|read_write|inherit]... | policy set --only-write-domain NAME"

func writePolicy(out io.Writer, s config.State) error {
	return json.NewEncoder(out).Encode(struct {
		Version uint64            `json:"policy_version"`
		Mode    string            `json:"mode"`
		Domains map[string]string `json:"domains"`
	}{s.PolicyVersion, s.Mode, s.Domains})
}

func policyCommand(dir string, args []string, out io.Writer) error {
	return policyAtVersion(dir, args, out, nil)
}

func policyAtVersion(dir string, args []string, out io.Writer, expected *uint64) error {
	if len(args) == 1 && args[0] == "get" {
		s, err := config.Load(dir)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return writePolicy(out, s)
	}
	if len(args) < 2 || args[0] != "set" {
		return errors.New(policyUsage)
	}
	known := map[string]bool{}
	for _, action := range catalog.Actions {
		known[action.Domain()] = true
	}
	var global, only string
	domains := map[string]string{}
	flags := flag.NewFlagSet("policy set", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.Func("global", "global ceiling: read_only or read_write", func(value string) error {
		if global != "" || value != config.RO && value != config.RW {
			return errors.New("specify one global mode, read_only or read_write")
		}
		global = value
		return nil
	})
	flags.Func("domain", "domain override NAME=read_only|read_write|inherit (repeatable)", func(value string) error {
		name, mode, ok := strings.Cut(value, "=")
		if !ok || !known[name] || domains[name] != "" || mode != config.Inherit && mode != config.RO && mode != config.RW {
			return errors.New("specify each catalog domain once with a valid mode")
		}
		domains[name] = mode
		return nil
	})
	flags.Func("only-write-domain", "allow writes only in the named catalog domain", func(name string) error {
		if only != "" || !known[name] {
			return errors.New("specify one catalog domain")
		}
		only = name
		return nil
	})
	if err := flags.Parse(args[1:]); err != nil {
		return fmt.Errorf("%s: %w", policyUsage, err)
	}
	if flags.NArg() != 0 || flags.NFlag() == 0 || only != "" && flags.NFlag() != 1 {
		return errors.New(policyUsage)
	}
	return config.WithLockedState(dir, func(s config.State) error {
		if expected != nil && s.PolicyVersion != *expected {
			return errors.New("access policy changed; reload settings")
		}
		before := maps.Clone(s.Domains)
		beforeMode := s.Mode
		if s.Domains == nil {
			s.Domains = make(map[string]string)
		}
		if only != "" {
			s.Mode = config.RW
			for name := range known {
				s.Domains[name] = config.RO
			}
			for name := range s.Domains {
				s.Domains[name] = config.RO
			}
			s.Domains[only] = config.RW
		} else {
			if global != "" {
				s.Mode = global
			}
			for name, mode := range domains {
				if mode == s.Domains[name] {
					continue
				}
				if mode == config.Inherit {
					delete(s.Domains, name)
				} else {
					s.Domains[name] = mode
				}
			}
		}
		if s.Mode != beforeMode || !maps.Equal(s.Domains, before) {
			s.PolicyVersion++
			if err := config.Save(dir, s); err != nil {
				return err
			}
		}
		return writePolicy(out, s)
	})
}
