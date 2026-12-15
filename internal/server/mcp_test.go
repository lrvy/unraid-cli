package server

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/lrvy/unraid-cli/internal/catalog"
	"github.com/lrvy/unraid-cli/internal/config"
	"github.com/lrvy/unraid-cli/internal/disk"
)

func (f *fixture) mcpRequest(method, token, session string, body any) *httptest.ResponseRecorder {
	f.t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		f.t.Fatal(err)
	}
	r := httptest.NewRequest(method, "/mcp", bytes.NewReader(b))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	if session != "" {
		r.Header.Set("Mcp-Session-Id", session)
		r.Header.Set("MCP-Protocol-Version", "2025-11-25")
	}
	w := httptest.NewRecorder()
	f.s.ServeHTTP(w, r)
	return w
}

func (f *fixture) mcpInit(token string) string {
	f.t.Helper()
	w := f.mcpRequest("POST", token, "", M{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": M{
		"protocolVersion": "2025-11-25", "capabilities": M{}, "clientInfo": M{"name": "test", "version": "1"},
	}})
	rpc := check(f.t, w, 200)
	result := rpc["result"].(M)
	if rpc["jsonrpc"] != "2.0" || rpc["id"] != float64(1) || result["protocolVersion"] != "2025-11-25" ||
		result["capabilities"].(M)["tools"] == nil || result["serverInfo"].(M)["version"] != f.s.Version {
		f.t.Fatal("invalid initialize result")
	}
	session := w.Header().Get("Mcp-Session-Id")
	if b, err := base64.RawURLEncoding.DecodeString(session); err != nil || len(b) != 32 {
		f.t.Fatal("expected a 256-bit session ID")
	}
	w = f.mcpRequest("POST", token, session, M{"jsonrpc": "2.0", "method": "notifications/initialized"})
	if w.Code != 202 || w.Body.Len() != 0 {
		f.t.Fatalf("initialized notification: HTTP %d, %d bytes", w.Code, w.Body.Len())
	}
	return session
}

func (f *fixture) mcpResult(token, session, method string, params M) M {
	f.t.Helper()
	w := f.mcpRequest("POST", token, session, M{"jsonrpc": "2.0", "id": "rpc-id", "method": method, "params": params})
	rpc := check(f.t, w, 200)
	if rpc["jsonrpc"] != "2.0" || rpc["id"] != "rpc-id" || rpc["error"] != nil {
		f.t.Fatalf("unexpected RPC response for %s", method)
	}
	return rpc["result"].(M)
}

func TestMCPInitializeAndList(t *testing.T) {
	f := setup(t)
	f.state.Mode = config.RO
	f.state.Tokens[1].Actions = []string{"docker.inspect.get"}
	f.state.Tokens[1].Targets = []string{first}
	f.save()
	session := f.mcpInit(f.reader)
	list := func() []any { return f.mcpResult(f.reader, session, "tools/list", M{})["tools"].([]any) }
	tools := list()
	if len(tools) != 1 {
		t.Fatalf("got %d tools, want only the granted action", len(tools))
	}
	tool := tools[0].(M)
	hints := tool["annotations"].(M)
	if tool["name"] != "unraid_docker_inspect_get" || hints["readOnlyHint"] != true || hints["destructiveHint"] != false {
		t.Fatal("incorrect read tool or annotations")
	}
	schema := tool["inputSchema"].(M)
	if schema["required"].([]any)[0] != "target" || schema["properties"].(M)["target"].(M)["pattern"] != "^[0-9a-f]{64}$" {
		t.Fatal("tool lost the catalog's required target or constraint")
	}
	// A session must not cache the original grants.
	f.state.Tokens[1].Actions = []string{}
	f.save()
	if len(list()) != 0 {
		t.Fatal("stale grants after policy change")
	}
}

func TestMCPToolCall(t *testing.T) {
	f := setup(t)
	f.state.Mode = config.RO
	f.state.Tokens[1].Actions = []string{"docker.inspect.get"}
	f.state.Tokens[1].Targets = []string{first}
	f.save()
	session := f.mcpInit(f.reader)
	for _, tc := range []struct {
		name, tool string
		args       M
		wantError  string
	}{
		{"read", "unraid_docker_inspect_get", M{"target": first}, ""},
		{"outside target grant", "unraid_docker_inspect_get", M{"target": second}, "forbidden"},
		{"invalid input", "unraid_docker_inspect_get", M{"target": "short"}, "validation"},
		{"write refused", "unraid_docker_lifecycle_stop", M{"target": first}, "forbidden"},
		{"plan refused", "unraid_docker_lifecycle_stop", M{"target": first, "plan": true}, "forbidden"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := f.mcpResult(f.reader, session, "tools/call", M{"name": tc.tool, "arguments": tc.args})
			v := result["structuredContent"].(M)
			if result["isError"] != (tc.wantError != "") {
				t.Fatal("unexpected tool error flag")
			}
			if tc.wantError != "" {
				if v["code"] != tc.wantError {
					t.Fatalf("error code = %v, want %s", v["code"], tc.wantError)
				}
				return
			}
			text := result["content"].([]any)[0].(M)
			if v["id"] != first || v["state"] != "running" || text["type"] != "text" || !json.Valid([]byte(text["text"].(string))) {
				t.Fatal("missing inspect result")
			}
		})
	}
}

func TestMCPAuthentication(t *testing.T) {
	f := setup(t)
	session := f.mcpInit(f.reader)
	list := M{"jsonrpc": "2.0", "id": 2, "method": "tools/list"}
	for _, tc := range []struct {
		name, method, token, id string
		want                    int
	}{
		{"unknown bearer", "POST", "unknown", "", 401},
		{"session alone", "POST", "", session, 401},
		{"SSE without bearer", "GET", "", session, 401},
		{"delete without bearer", "DELETE", "", session, 401},
		{"wrong owner", "POST", f.admin, session, 404},
		{"unknown session", "POST", f.reader, "invalid", 404},
		{"missing session", "POST", f.reader, "", 400},
		{"owner still authenticated", "POST", f.reader, session, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := f.mcpRequest(tc.method, tc.token, tc.id, list)
			if w.Code != tc.want || tc.want == 401 && w.Header().Get("WWW-Authenticate") != "Bearer" {
				t.Fatalf("HTTP %d, want %d with appropriate challenge", w.Code, tc.want)
			}
		})
	}
	for _, change := range []string{"revoked", "rotated"} {
		t.Run(change, func(t *testing.T) {
			f := setup(t)
			session := f.mcpInit(f.reader)
			token := &f.state.Tokens[1]
			original := *token
			now := f.s.Now()
			if change == "revoked" {
				token.Revoked = &now
			} else {
				token.Hash = disk.Hash([]byte(disk.ID()))
			}
			f.save()
			check(t, f.mcpRequest("POST", f.reader, session, list), 401)
			*token = original
			f.save()
			check(t, f.mcpRequest("POST", f.reader, session, list), 404)
		})
	}
}

func TestMCPToolNameCollision(t *testing.T) {
	if got := mcpToolName("system.time.get"); got != "unraid_system_time_get" {
		t.Fatalf("unexpected tool name %q", got)
	}
	if _, err := indexMCPTools([]catalog.Action{{ID: "x.y_z"}, {ID: "x_y.z"}}); err == nil {
		t.Fatal("accepted ambiguous tool names")
	}
}

func TestMCPPlanApplyAndRESTReplay(t *testing.T) {
	f := setup(t)
	session := f.mcpInit(f.admin)
	call := func(args M) M {
		t.Helper()
		v := f.mcpResult(f.admin, session, "tools/call", M{"name": "unraid_docker_lifecycle_stop", "arguments": args})
		if v["isError"] != false {
			t.Fatal("unexpected workflow error")
		}
		return v["structuredContent"].(M)
	}
	plan := call(M{"target": first, "plan": true})["id"].(string)
	if plan == "" || len(f.docker.Calls) != 0 {
		t.Fatal("preview must return a plan without dispatch")
	}
	key := disk.ID()
	run := call(M{"target": first, "plan_id": plan, "request_id": key})
	if run["id"] == "" || run["request_id"] != key || run["status"] != "succeeded" {
		t.Fatal("missing workflow receipt")
	}
	replay := check(t, f.call("stop", plan, key, M{"target": first}), 200)
	if replay["id"] != run["id"] || len(f.docker.Calls) != 1 {
		t.Fatal("MCP and REST did not share the same run lease and receipt")
	}
}

func TestMCPSSEAndDelete(t *testing.T) {
	f := setup(t)
	session := f.mcpInit(f.reader)
	server := httptest.NewServer(f.s)
	defer server.Close()
	client := server.Client()
	client.Timeout = 5 * time.Second
	r, err := http.NewRequest("GET", server.URL+"/mcp", nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Authorization", "Bearer "+f.reader)
	r.Header.Set("Mcp-Session-Id", session)
	r.Header.Set("Accept", "text/event-stream")
	resp, err := client.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("SSE: HTTP %d, %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if w := f.mcpRequest("DELETE", f.reader, session, nil); w.Code != 204 {
		t.Fatalf("DELETE: HTTP %d", w.Code)
	}
	if b, err := io.ReadAll(resp.Body); err != nil || !bytes.HasPrefix(b, []byte(":")) {
		t.Fatalf("expected heartbeat and EOF after DELETE: %v", err)
	}
	check(t, f.mcpRequest("POST", f.reader, session, M{"jsonrpc": "2.0", "id": 2, "method": "tools/list"}), 404)
}

func TestMCPSessionExpiry(t *testing.T) {
	for _, tc := range []struct {
		name     string
		interval time.Duration
		requests int
	}{
		{"idle", 15 * time.Minute, 1},
		{"absolute", 10 * time.Minute, 48},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t)
			now := time.Now()
			f.s.Now = func() time.Time { return now }
			session := f.mcpInit(f.reader)
			for i := 1; i <= tc.requests; i++ {
				now = now.Add(tc.interval)
				want := 200
				if i == tc.requests {
					want = 404
				}
				check(t, f.mcpRequest("POST", f.reader, session, M{"jsonrpc": "2.0", "id": i, "method": "ping"}), want)
			}
		})
	}
}

func TestMCPProtocolErrors(t *testing.T) {
	f := setup(t)
	session := f.mcpInit(f.reader)
	for _, tc := range []struct {
		name, body   string
		status, code int
	}{
		{"parse", `{"jsonrpc":`, 400, -32700},
		{"batch", `[]`, 400, -32600},
		{"id type", `{"jsonrpc":"2.0","id":true,"method":"ping"}`, 400, -32600},
		{"duplicate key", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"arguments":{"plan":true,"plan":false}}}`, 400, -32700},
		{"unknown method", `{"jsonrpc":"2.0","id":1,"method":"unknown"}`, 200, -32601},
		{"unknown tool", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"unknown"}}`, 200, -32602},
		{"invalid control", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"unraid_docker_lifecycle_stop","arguments":{"plan":"true"}}}`, 200, -32602},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("POST", "/mcp", bytes.NewBufferString(tc.body))
			r.Header.Set("Authorization", "Bearer "+f.reader)
			r.Header.Set("Mcp-Session-Id", session)
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			f.s.ServeHTTP(w, r)
			rpc := check(t, w, tc.status)
			if rpc["jsonrpc"] != "2.0" || rpc["error"].(M)["code"] != float64(tc.code) {
				t.Fatalf("expected JSON-RPC error %d", tc.code)
			}
		})
	}
}

func TestMCPWriteSchema(t *testing.T) {
	f := setup(t)
	f.state.Tokens[0].Actions = []string{"docker.lifecycle.stop", "system.exec.host"}
	f.save()
	session := f.mcpInit(f.admin)
	tools := f.mcpResult(f.admin, session, "tools/list", M{})["tools"].([]any)
	if len(tools) != 1 || tools[0].(M)["name"] != "unraid_docker_lifecycle_stop" {
		t.Fatal("discovery must omit host exec without an allowlist")
	}
	tool := tools[0].(M)
	hints := tool["annotations"].(M)
	if hints["readOnlyHint"] != false || hints["destructiveHint"] != true {
		t.Fatal("incorrect write annotations")
	}
	variants := tool["inputSchema"].(M)["oneOf"].([]any)
	if len(variants) != 2 {
		t.Fatal("missing single or batch lifecycle inputs")
	}
	for _, v := range variants {
		props := v.(M)["properties"].(M)
		if props["plan"].(M)["type"] != "boolean" || props["plan_id"] == nil || props["request_id"] == nil {
			t.Fatal("missing planning and request controls")
		}
	}
	stop, _ := catalog.Find("docker.lifecycle", "stop")
	if stop.Input.Valid(M{"target": first, "plan": true}) {
		t.Fatal("MCP changed the REST input schema")
	}
}
