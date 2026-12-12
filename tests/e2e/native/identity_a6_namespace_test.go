//go:build linux && amd64 && integration

package native_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const a6APIOrigin = "http://127.0.0.1:19445"
const a6Provider = "a6-private"
const a6Client = "a6-private-client"
const a6Authorize = "https://127.0.0.1:19446/authorize"
const a6Callback = a6APIOrigin + "/graphql/api/auth/oidc/callback"

// Require a private PID namespace, private loopback-only network, and the
// actual listener owned by the supplied, silent Node process. No path in this
// test falls back to the installed Agent, ordinary API, or an outside issuer.
func isolatedA6Process(t *testing.T) {
	t.Helper()
	marker, err := os.Lstat("/fixture/isolated-identity-root")
	if err != nil || !marker.Mode().IsRegular() || os.Getenv("UNRAID_NATIVE_GRAPHQL_URL") != a6APIOrigin+"/graphql" {
		t.Fatal("unavailable: private identity namespace and exact API origin required")
	}
	pid, err := strconv.Atoi(os.Getenv("UNRAID_NATIVE_A6_API_PID"))
	if err != nil || pid < 1 {
		t.Fatal("unavailable: exact namespace-local official Node PID required")
	}
	proc := filepath.Join("/proc", strconv.Itoa(pid))
	selfNS, err := os.Readlink("/proc/self/ns/pid")
	// Linux assigns PROC_PID_INIT_INO (0xEFFFFFFC) to the initial PID
	// namespace of every kernel, including the kernel of the Unraid guest.
	if err != nil || !strings.HasPrefix(selfNS, "pid:[") || selfNS == "pid:[4026531836]" {
		t.Fatal("unavailable: ordinary guest PID namespace")
	}
	for _, p := range []string{"/proc/1/ns/pid", proc + "/ns/pid"} {
		ns, err := os.Readlink(p)
		if err != nil || ns != selfNS {
			t.Fatal("unavailable: private procfs and co-located service required")
		}
	}
	for _, name := range []string{"mnt", "net"} {
		current, e1 := os.Readlink("/proc/self/ns/" + name)
		daemon, e2 := os.Readlink(proc + "/ns/" + name)
		if e1 != nil || e2 != nil || current != daemon {
			t.Fatal("unavailable: official API must share the fixture mount and network namespaces")
		}
	}
	isolateA6Network(t)
	exe, err := os.Readlink(proc + "/exe")
	if err != nil || filepath.Base(exe) != "node" {
		t.Fatal("unavailable: official API listener is not the expected Node process")
	}
	null, err := os.Stat("/dev/null")
	if err != nil || null.Mode()&os.ModeCharDevice == 0 || null.Sys().(*syscall.Stat_t).Rdev != 0x103 {
		t.Fatal("unavailable: expected the Linux null device")
	}
	for _, fd := range []string{"1", "2"} {
		st, err := os.Stat(proc + "/fd/" + fd)
		if err != nil || !os.SameFile(st, null) {
			t.Fatal("unavailable: discard both official API output streams before issuing native state")
		}
	}

	// The packaged Pino logger normally opens its own log file. Redirection of
	// child stdout and stderr alone cannot protect the transient native state.
	env, err := os.ReadFile(proc + "/environ")
	if err != nil {
		t.Fatal("unavailable: cannot verify official API logging transport")
	}
	logConfig := map[string]string{}
	for entry := range bytes.SplitSeq(env, []byte{0}) {
		name, val, _ := bytes.Cut(entry, []byte{'='})
		switch string(name) {
		case "SUPPRESS_LOGS", "LOG_TRANSPORT", "PATHS_LOGS_FILE":
			if _, duplicate := logConfig[string(name)]; duplicate {
				clear(env)
				t.Fatal("unavailable: conflicting official logging configuration")
			}
			logConfig[string(name)] = string(val)
		}
	}
	clear(env)
	if logConfig["SUPPRESS_LOGS"] != "true" && logConfig["LOG_TRANSPORT"] != "console" && logConfig["PATHS_LOGS_FILE"] != "/dev/null" {
		t.Fatal("unavailable: private official API logging is not isolated from files")
	}

	listeners := map[string]bool{}
	for _, table := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		b, err := os.ReadFile(table)
		if os.IsNotExist(err) && table == "/proc/net/tcp6" {
			continue
		}
		if err != nil {
			t.Fatal("unavailable: cannot verify loopback listener ownership")
		}
		for line := range strings.SplitSeq(string(b), "\n") {
			fields := strings.Fields(line)
			if len(fields) > 9 && fields[3] == "0A" && strings.HasSuffix(fields[1], ":4BF5") { // 19445
				listeners["socket:["+fields[9]+"]"] = true
			}
		}
	}
	fds, err := os.ReadDir(proc + "/fd")
	if err != nil || len(listeners) == 0 {
		t.Fatal("unavailable: isolated API has no observable listener")
	}
	for _, fd := range fds {
		target, err := os.Readlink(filepath.Join(proc, "fd", fd.Name()))
		if err == nil {
			delete(listeners, target)
		}
	}
	if len(listeners) != 0 {
		t.Fatal("unavailable: listener is not exclusively owned by the declared process")
	}
}

// Some Unraid kernels create dormant tunnel devices with every network
// namespace. They cannot participate in this fixture unless explicitly
// brought up, assigned an address, or given a route.
func isolateA6Network(t *testing.T) {
	t.Helper()
	interfaces, err := net.Interfaces()
	if err != nil {
		t.Fatal("unavailable: network namespace interfaces unreadable")
	}
	devices := make([]a6Device, 0, len(interfaces))
	for _, iface := range interfaces {
		addrs, err := iface.Addrs()
		if err != nil {
			t.Fatal("unavailable: cannot verify private interface addresses")
		}
		devices = append(devices, a6Device{name: iface.Name, flags: iface.Flags, addressed: len(addrs) != 0})
	}
	if !a6LocalDevices(devices) {
		t.Fatal("unavailable: need an active loopback and unnumbered, down non-loopback devices")
	}
	for _, name := range []string{"route", "ipv6_route"} {
		b, err := os.ReadFile("/proc/net/" + name)
		if name == "ipv6_route" && os.IsNotExist(err) {
			continue
		}
		if err != nil {
			t.Fatal("unavailable: cannot verify private namespace routes")
		}
		if !a6LocalRoutes(string(b), name == "ipv6_route") {
			t.Fatal("unavailable: route on a non-loopback interface")
		}
	}
}

func TestNativeIsolatedA6OIDCRedirect(t *testing.T) {
	if os.Getenv("UNRAID_NATIVE_A6_ISOLATED_E2E") != "1" {
		t.Skip("requires an isolated private, silent official API")
	}
	isolatedA6Process(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	key, err := identityReportFile("/fixture/official", 4096, true)
	defer clear(key)
	if err != nil || len(key) == 0 {
		t.Fatal("unavailable: private fixture key required")
	}
	var result struct {
		Info struct {
			Versions struct{ Core struct{ API string } }
		}
		Provider struct {
			ID, ClientID, Issuer, AuthorizationEndpoint, TokenEndpoint, JwksURI string
			Scopes                                                              []string
		} `json:"oidcProvider"`
	}
	const q = "query GuestA6($id:PrefixedID!) { info { versions { core { api } } } oidcProvider(id:$id) { id clientId issuer authorizationEndpoint tokenEndpoint jwksUri scopes } }"
	if officialTestAPI(ctx, key, q, map[string]string{"id": a6Provider}, &result) != nil {
		t.Fatal("unavailable: official package and fixture provider metadata read failed")
	}
	release, revision, ok := strings.Cut(result.Info.Versions.Core.API, "+")
	if !ok || release != "4.37.12" || len(revision) < 8 || !strings.HasPrefix("023a3ca0cd8161120df1c068abe84b2cd3285b37", revision) {
		t.Fatal("unavailable: unexpected official API build")
	}
	p := result.Provider
	id := p.ID
	if _, bare, ok := strings.Cut(id, ":"); ok {
		id = bare
	}
	if id != a6Provider || p.ClientID != a6Client || p.AuthorizationEndpoint != a6Authorize || p.Issuer != "" || p.TokenEndpoint != "" || p.JwksURI != "" || !slices.Equal(p.Scopes, []string{"openid"}) {
		t.Fatal("unavailable: expected the isolated authorization-only fixture provider")
	}
	client := &http.Client{
		Timeout:       5 * time.Second,
		Transport:     &http.Transport{Proxy: nil, DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	defer client.CloseIdleConnections()
	location := func(path string, query url.Values) string {
		t.Helper()
		isolatedA6Process(t)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, a6APIOrigin+path+"?"+query.Encode(), nil)
		if err != nil {
			t.Fatal("cannot build private callback observation")
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal("private API did not respond")
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusFound || len(resp.Header.Values("Location")) != 1 || len(resp.Header.Values("Set-Cookie")) != 0 {
			t.Fatal("unexpected native redirect or cookie")
		}
		return resp.Header.Get("Location")
	}
	begin := func() string {
		t.Helper()
		challenge := rand.Text()
		dest := location("/graphql/api/auth/oidc/authorize/"+a6Provider, url.Values{"state": {challenge}, "redirect_uri": {a6Callback}})
		u, err := url.Parse(dest)
		if err != nil || u.User != nil || u.Fragment != "" || u.Scheme+"://"+u.Host+u.EscapedPath() != a6Authorize {
			t.Fatal("unexpected authorization destination")
		}
		query, err := url.ParseQuery(u.RawQuery)
		for k, v := range map[string]string{"response_type": "code", "client_id": a6Client, "redirect_uri": a6Callback, "scope": "openid"} {
			if !slices.Equal(query[k], []string{v}) {
				t.Fatal("native authorize parameters differ from fixture registration")
			}
		}
		state := query.Get("state")
		if err != nil || len(query) != 5 || len(query["state"]) != 1 || !strings.HasPrefix(state, a6Provider+":") || state == challenge {
			t.Fatal("native authorize did not provide a provider-bound state")
		}
		return state
	}
	pending, denied, interrupted := begin(), begin(), begin()
	if pending == denied || denied == interrupted || interrupted == pending {
		t.Fatal("independent authorization attempts shared state")
	}
	// Leave the first attempt unfinished. Supply only OAuth error parameters
	// for the others. No code, token exchange, WebUI fragment consumption or
	// external connection is part of this test.
	for outcome, state := range map[string]string{"access_denied": denied, "server_error": interrupted} {
		got := location("/graphql/api/auth/oidc/callback", url.Values{"error": {outcome}, "state": {state}})
		if got != "/login#error=Authentication%20failed" {
			t.Fatal("expected the same generic unauthenticated error redirect")
		}
	}
	t.Log("Verified independent native authorization redirects and identical generic responses to both no-code callbacks")
}
