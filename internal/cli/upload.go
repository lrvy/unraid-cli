package cli

import (
	"bytes"
	"flag"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"unicode/utf8"

	"github.com/lrvy/unraid-cli/internal/catalog"
)

// File contents never appear in argv, errors or ordinary command output.
func (c client) putFile(args []string, credential bool) ([]byte, error) {
	const syntax = "put --file PATH --action ACTION --target TARGET"
	if len(args) < 2 || args[1] != "put" {
		return nil, usage(syntax)
	}
	flags := flag.NewFlagSet("put", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	path := flags.String("file", "", "local source file")
	action := flags.String("action", "", "action ID")
	target := flags.String("target", "", "authorized target key")
	var kind string
	if credential {
		flags.StringVar(&kind, "kind", "", "credential kind: text, password, license_key or json")
	}
	if flags.Parse(args[2:]) != nil || flags.NArg() != 0 || *path == "" || *action == "" || *target == "" {
		return nil, usage(syntax)
	}
	info, err := os.Stat(*path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, usage("expected a regular input file")
	}
	f, err := os.Open(*path)
	if err != nil {
		return nil, usage("cannot open input file")
	}
	defer f.Close()
	if credential {
		if info.Mode().Perm()&0077 != 0 {
			return nil, usage("credential file must be private")
		}
		const limit = 64 << 10
		secret, err := io.ReadAll(io.LimitReader(f, limit+1))
		if err != nil || len(secret) == 0 || len(secret) > limit || !utf8.Valid(secret) {
			return nil, usage("expected a nonempty UTF-8 credential of at most 64 KiB")
		}
		// Credential files are usually written with a trailing newline; a
		// password itself can never end in one, so drop a single terminator.
		secret = bytes.TrimSuffix(secret, []byte("\n"))
		secret = bytes.TrimSuffix(secret, []byte("\r"))
		if len(secret) == 0 {
			return nil, usage("expected a nonempty UTF-8 credential of at most 64 KiB")
		}
		in := map[string]any{"secret": string(secret), "action": *action, "target": *target}
		if kind != "" {
			in["kind"] = kind
		}
		if !catalog.CredentialInput.Valid(in) {
			return nil, usage("invalid credential fields")
		}
		return c.do("POST", "/credentials", in, "")
	}
	headers := make(http.Header)
	headers.Set("Content-Type", "application/octet-stream")
	headers.Set("X-Filename", filepath.Base(*path))
	headers.Set("X-Action", *action)
	headers.Set("X-Target", *target)
	return c.request("POST", "/artifacts", headers, f)
}
