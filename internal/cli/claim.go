package cli

import (
	"encoding/json"
	"errors"
	"flag"
	"io"
	"net/url"
	"os"
	"regexp"
)

var uuidRef = regexp.MustCompile("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")

func (c client) claimCredential(args []string) ([]byte, error) {
	const syntax = "credential claim REF --target TARGET --out NEWFILE"
	if len(args) < 3 || !uuidRef.MatchString(args[2]) {
		return nil, usage(syntax)
	}
	flags := flag.NewFlagSet("claim", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	target := flags.String("target", "", "authorized target")
	path := flags.String("out", "", "new private file")
	if flags.Parse(args[3:]) != nil || flags.NArg() != 0 || *target == "" || *path == "" {
		return nil, usage(syntax)
	}
	// Reserve the destination before consuming a single-use reference. O_EXCL
	// also rejects symlinks and prevents a second claimant from overwriting it.
	f, err := os.OpenFile(*path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return nil, usage("cannot create a new private output file")
	}
	keep := false
	defer func() {
		_ = f.Close()
		if !keep {
			_ = os.Remove(*path)
		}
	}()
	raw, err := c.do("POST", "/issued-keys/"+url.PathEscape(args[2])+"/claim", map[string]string{"target": *target}, "")
	if err != nil {
		return nil, err
	}
	var issued struct{ Key string }
	if err := json.Unmarshal(raw, &issued); err != nil || issued.Key == "" {
		return nil, errors.New("invalid credential response")
	}
	if _, err := f.WriteString(issued.Key); err != nil {
		return nil, errors.New("cannot write issued credential")
	}
	if err := f.Sync(); err != nil {
		return nil, errors.New("cannot sync issued credential")
	}
	if err := f.Close(); err != nil {
		return nil, errors.New("cannot close credential file")
	}
	keep = true
	return []byte(`{"saved":true}`), nil
}
