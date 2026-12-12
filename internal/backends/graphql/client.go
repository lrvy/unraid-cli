// Package graphql translates verified, fixed operations. It is not a query proxy.
package graphql

import (
	"bytes"
	"cmp"
	"context"
	_ "embed"
	"encoding/json/v2"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/capabilities"
)

//go:embed queries/7.4/version.graphql
var versionQuery string

//go:embed queries/7.4/system.info.get.graphql
var infoQuery string
var operations = map[string]string{"version": versionQuery, "system.info.get": infoQuery}

// VerifiedVersion is the Unraid 7.4.1 API release. Later 4.x releases are
// accepted because the fixed documents are schema-compatible; a new major
// version needs its own fixture directory before it can be claimed as tested.
const VerifiedVersion = "4.37.12"

var release = regexp.MustCompile(`^([0-9]{1,4})\.([0-9]{1,4})\.([0-9]{1,4})(?:\+[0-9A-Za-z][0-9A-Za-z.-]*)?$`)

// SupportedVersion reports whether v is at least VerifiedVersion on the
// verified API major. Unraid 7.4.1 returns a build suffix such as
// "4.37.12+023a3ca0", so the suffix is accepted but is not compared.
func SupportedVersion(v string) bool {
	m := release.FindStringSubmatch(v)
	if m == nil {
		return false
	}
	parse := func(s string) int {
		n, _ := strconv.Atoi(s)
		return n
	}
	major, minor, patch := parse(m[1]), parse(m[2]), parse(m[3])
	minMajor, minMinor, minPatch := 4, 37, 12
	if major != minMajor {
		return false
	}
	if minor != minMinor {
		return minor > minMinor
	}
	return patch >= minPatch
}

var unavailable = errors.New("GraphQL operation unavailable")

type GraphQLBackend struct {
	endpoint, key string
	client        *http.Client
	credentialOK  bool
}

func NewFromEnv() *GraphQLBackend {
	endpoint := cmp.Or(os.Getenv("UNRAID_GRAPHQL_URL"), "http://127.0.0.1/graphql")
	key := os.Getenv("UNRAID_GRAPHQL_API_KEY")
	ok := true
	if path := os.Getenv("UNRAID_GRAPHQL_API_KEY_FILE"); key == "" && path != "" {
		key, ok = readKey(path)
	}
	return &GraphQLBackend{endpoint: endpoint, key: key, credentialOK: ok, client: &http.Client{Timeout: 2 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}
func readKey(path string) (string, bool) {
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 {
		return "", false
	}
	f, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer f.Close()
	p, err := io.ReadAll(io.LimitReader(f, 4097))
	s := strings.TrimSpace(string(p))
	return s, err == nil && len(p) <= 4096 && s != ""
}
func (*GraphQLBackend) Name() string { return "graphql" }
func (*GraphQLBackend) Supports(id string) bool {
	_, ok := operations[id]
	return ok || IdentityAction(id)
}
func (g *GraphQLBackend) Version(ctx context.Context) string {
	return g.Probe(ctx).Version
}
func (g *GraphQLBackend) Probe(ctx context.Context) capabilities.Fact {
	var data struct {
		Info struct {
			Versions struct {
				Core struct {
					API string `json:"api"`
				} `json:"core"`
			} `json:"versions"`
		} `json:"info"`
	}
	status, err := g.query(ctx, versionQuery, &data)
	f := capabilities.Fact{Reachable: status != 0, Evidence: "version probe unavailable"}
	if err == nil && release.MatchString(data.Info.Versions.Core.API) {
		f.Version = data.Info.Versions.Core.API
		f.Available = true
		f.Evidence = "info.versions.core.api"
	}
	return f
}
func (g *GraphQLBackend) Info(ctx context.Context) (adapters.HostInfo, error) {
	var data struct {
		Info struct {
			Time     time.Time `json:"time"`
			Versions struct {
				Core struct {
					Unraid string `json:"unraid"`
				} `json:"core"`
			} `json:"versions"`
			OS struct {
				Hostname string    `json:"hostname"`
				Uptime   time.Time `json:"uptime"`
			} `json:"os"`
		} `json:"info"`
	}
	if _, err := g.query(ctx, operations["system.info.get"], &data); err != nil {
		return adapters.HostInfo{}, unavailable
	}
	i := data.Info
	if i.OS.Hostname == "" || i.OS.Uptime.IsZero() || i.Time.Before(i.OS.Uptime) {
		return adapters.HostInfo{}, unavailable
	}
	return adapters.HostInfo{UnraidVersion: i.Versions.Core.Unraid, Hostname: i.OS.Hostname, Uptime: int64(i.Time.Sub(i.OS.Uptime) / time.Second)}, nil
}
func (g *GraphQLBackend) query(ctx context.Context, document string, data any) (int, error) {
	return g.queryVariables(ctx, document, nil, data)
}

func (g *GraphQLBackend) queryVariables(ctx context.Context, document string, variables map[string]any, data any) (int, error) {
	u, e := url.Parse(g.endpoint)
	if e != nil || !g.credentialOK || u.User != nil || u.Hostname() == "" || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "https" && u.Scheme != "http") {
		return 0, unavailable
	}
	if g.key != "" && u.Scheme == "http" && u.Hostname() != "localhost" && !net.ParseIP(u.Hostname()).IsLoopback() {
		return 0, unavailable
	}
	body, e := json.Marshal(struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables,omitempty"`
	}{document, variables})
	if e != nil {
		return 0, unavailable
	}
	req, e := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(body))
	if e != nil {
		return 0, unavailable
	}
	req.Header.Set("Content-Type", "application/json")
	if g.key != "" {
		req.Header.Set("X-API-Key", g.key)
	}
	resp, e := g.client.Do(req)
	if e != nil {
		return 0, unavailable
	}
	defer resp.Body.Close()
	status := resp.StatusCode
	if status != 200 {
		return status, unavailable
	}
	const limit = 64 << 10
	b, e := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	envelope := struct {
		Data   any   `json:"data"`
		Errors []any `json:"errors"`
	}{Data: data}
	if e != nil || len(b) > limit || json.Unmarshal(b, &envelope) != nil || len(envelope.Errors) != 0 {
		return status, unavailable
	}
	return status, nil
}
