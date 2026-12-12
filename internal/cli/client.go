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
	server := fs.String("server", "https://127.0.0.1:9443", "agent URL")
	tok := fs.String("token", "", "bearer token")
	file := fs.String("token-file", "", "read bearer from file")
	skip := fs.Bool("insecure", false, "skip TLS verification")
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
	if u.Scheme == "http" {
		addr, _ := netip.ParseAddr(u.Hostname())
		if !addr.IsLoopback() && !strings.EqualFold(u.Hostname(), "localhost") {
			fmt.Fprintln(stderr, "TLS required outside loopback")
			return 2
		}
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: *skip}
	defer tr.CloseIdleConnections()
	c := client{strings.TrimRight(*server, "/") + "/api/v2", *tok, &http.Client{Transport: tr, Timeout: 6 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, out, stderr}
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
	if len(args) == 0 {
		return usage("expected info, domains, workflows, workflow describe, plan, call, run lookup, credential claim/put or artifact get/put")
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
	_, e = fmt.Fprintln(c.out, string(bytes.TrimSpace(b)))
	return e
}
