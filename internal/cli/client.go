// Package cli implements the CLI without global flags or process exits.
package cli

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"time"
)

type client struct {
	output      string
	base, token string
	http        *http.Client
	out, err    io.Writer
}
type problem struct {
	code, status int
	message      string
}

func (e *problem) Error() string { return e.message }
func usage(m string) error       { return &problem{2, 0, m} }
func (c client) do(method, path string, v any, key string) ([]byte, error) {
	var body io.Reader
	if v != nil {
		b, e := json.Marshal(v)
		if e != nil {
			return nil, usage("invalid JSON")
		}
		body = bytes.NewReader(b)
	}
	headers := make(http.Header)
	if body != nil {
		headers.Set("Content-Type", "application/json")
	}
	if key != "" {
		headers.Set("Idempotency-Key", key)
	}
	return c.request(method, path, headers, body)
}

func (c client) request(method, path string, headers http.Header, body io.Reader) ([]byte, error) {
	resp, err := c.openRequest(method, path, headers, body)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return io.ReadAll(resp.Body)
}

// The caller owns the response body on success.
func (c client) openRequest(method, path string, headers http.Header, body io.Reader) (*http.Response, error) {
	r, e := http.NewRequest(method, c.base+path, body)
	if e != nil {
		return nil, usage("invalid server or request path")
	}
	r.Header = headers
	r.Header.Set("Authorization", "Bearer "+c.token)
	resp, e := c.http.Do(r)
	if e != nil {
		return nil, errors.New("agent connection failed; check URL, TLS and connectivity")
	}
	if resp.StatusCode/100 != 2 {
		// Keep the agent's own diagnosis; "HTTP 502" alone is unactionable.
		msg := fmt.Sprintf("agent returned HTTP %d", resp.StatusCode)
		if body, e := io.ReadAll(io.LimitReader(resp.Body, 4096)); e == nil {
			var p struct{ Code, Message string }
			if json.Unmarshal(body, &p) == nil && p.Message != "" {
				msg += ": " + p.Message
			}
		}
		resp.Body.Close()
		code := 3
		if resp.StatusCode == 401 || resp.StatusCode == 403 || resp.StatusCode == 422 {
			code = 2
		}
		return nil, &problem{code, resp.StatusCode, msg}
	}
	return resp, nil
}
func Main(args []string, out, stderr io.Writer, version string) int {
	fs := flag.NewFlagSet("unraid-cli", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	server := fs.String("server", "https://127.0.0.1:19443", "agent URL")
	tok := fs.String("token", "", "bearer token")
	file := fs.String("token-file", "", "read bearer from file")
	skip := fs.Bool("insecure", false, "skip TLS verification (refused off loopback)")
	output := fs.String("output", "json", "output mode: json, jsonl or table")
	fs.Bool("json", true, "JSON output (default)")
	v := fs.Bool("version", false, "print version")
	if fs.Parse(args) != nil {
		fmt.Fprintln(stderr, "invalid global flags")
		return 2
	}
	if *v || fs.NArg() == 1 && fs.Arg(0) == "version" {
		fmt.Fprintln(out, version)
		return 0
	}
	seen := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { seen[f.Name] = true })
	if seen["token"] && seen["token-file"] {
		fmt.Fprintln(stderr, "choose one token source")
		return 2
	}
	if seen["token-file"] {
		b, e := os.ReadFile(*file)
		if e != nil {
			fmt.Fprintln(stderr, "cannot read token file")
			return 2
		}
		*tok = strings.TrimSpace(string(b))
	}
	u, e := url.Parse(*server)
	if e != nil || u.Scheme != "https" && u.Scheme != "http" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		fmt.Fprintln(stderr, "invalid agent URL")
		return 2
	}
	host := u.Hostname()
	addr, _ := netip.ParseAddr(host)
	loopback := addr.IsLoopback() || strings.EqualFold(host, "localhost")
	if *skip && !loopback {
		fmt.Fprintln(stderr, "--insecure is only allowed for localhost or a loopback IP address")
		return 2
	}
	if u.Scheme == "http" && !loopback {
		fmt.Fprintln(stderr, "TLS required outside loopback")
		return 2
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: *skip}
	defer tr.CloseIdleConnections()
	switch *output {
	case "json", "jsonl", "table":
	default:
		fmt.Fprintln(stderr, "invalid --output mode")
		return 2
	}
	c := client{
		output: *output,
		base:   strings.TrimRight(*server, "/") + "/api/v2",
		token:  *tok,
		http: &http.Client{Transport: tr, Timeout: 6 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
		out: out,
		err: stderr,
	}
	e = c.run(fs.Args())
	if e == nil {
		return 0
	}
	fmt.Fprintln(stderr, e)
	var p *problem
	if errors.As(e, &p) {
		return p.code
	}
	return 3
}
func (c client) run(args []string) error {
	if len(args) == 0 || args[0] == "help" {
		fmt.Fprint(c.out, helpText)
		return nil
	}
	var b []byte
	var e error
	switch args[0] {
	case "info", "domains", "workflows":
		if len(args) != 1 {
			return usage("unexpected arguments")
		}
		b, e = c.do("GET", "/"+args[0], nil, "")
	case "workflow":
		if len(args) != 3 || args[1] != "describe" {
			return usage("workflow describe <workflow>")
		}
		b, e = c.do("GET", "/workflows/"+url.PathEscape(args[2]), nil, "")
	case "call", "plan":
		b, e = c.action(args)
	case "run":
		if len(args) != 3 || args[1] != "lookup" {
			return usage("run lookup <runId|requestId>")
		}
		id := url.PathEscape(args[2])
		b, e = c.do("GET", "/runs/"+id, nil, "")
		var p *problem
		if errors.As(e, &p) && p.status == 404 {
			b, e = c.do("GET", "/runs/by-request/"+id, nil, "")
		}
	case "credential":
		if len(args) > 1 && args[1] == "claim" {
			b, e = c.claimCredential(args)
		} else {
			b, e = c.putFile(args, true)
		}
	case "actions":
		b, e = c.listActions(args)
	case "artifact":
		if len(args) > 1 && args[1] == "put" {
			b, e = c.putFile(args, false)
			break
		}
		if len(args) != 5 || args[1] != "get" || args[3] != "--out" {
			return usage("artifact get <id> --out PATH")
		}
		return c.getArtifact(args[2], args[4])
	default:
		return usage("unknown command")
	}
	if e != nil {
		return e
	}
	if !json.Valid(b) {
		return errors.New("invalid JSON from agent")
	}
	return render(c.out, b, c.output)
}

const helpText = `unraid-cli <command> [flags]

Commands
  info                              agent version and backend
  domains                           domain list with modes
  workflows                         workflow list
  actions [--domain D] [--effect E] [--search S] [--write]
                                    catalog discovery
  workflow describe <workflow>      action schemas for a workflow
  plan <action> --input JSON|@file  plan a mutation without applying it
  call <action> --input JSON|@file [--apply] [--dry-run] [--plan ID] [--request-id UUID]
                                    read, or plan/apply a mutation
  run lookup <runId|requestId>      receipt lookup
  credential put --file PATH --action A --target T [--kind text|password|license_key|json]
  credential claim <ref> --out PATH
  artifact get <id> --out PATH | artifact put ...
  version                           print the version

Global flags
  --server URL        agent base URL (default https://127.0.0.1:19443)
  --token | --token-file
  --insecure          skip TLS verification (refused off loopback)
  --output json|jsonl|table
                      data format on stdout (default json); diagnostics use stderr

Exit codes
  0 success   2 usage, authorization or input refused   3 backend or agent error
`
