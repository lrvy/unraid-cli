package server

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/lrvy/unraid-cli/internal/auth"
	"github.com/lrvy/unraid-cli/internal/config"
)

const mcpVersion = "2025-11-25"

type mcpRequest struct {
	JSONRPC string         `json:"jsonrpc"`
	ID      jsontext.Value `json:"id"`
	Method  string         `json:"method"`
	Params  jsontext.Value `json:"params"`
}

func (q mcpRequest) result(w http.ResponseWriter, result any) {
	reply(w, http.StatusOK, M{"jsonrpc": "2.0", "id": q.ID, "result": result})
}

func (q mcpRequest) fail(w http.ResponseWriter, status, code int, message string) {
	reply(w, status, M{"jsonrpc": "2.0", "id": q.ID, "error": M{"code": code, "message": message}})
}

// ServeHTTP authenticates the bearer against current state before routing here.
// A session is an additional binding, never a substitute for that check.
func (s *Server) mcp(w http.ResponseWriter, r *http.Request) {
	if origins := r.Header.Values("Origin"); len(origins) > 0 {
		scheme := "https://"
		if r.TLS == nil {
			scheme = "http://"
		}
		if len(origins) != 1 || !strings.EqualFold(origins[0], scheme+r.Host) {
			denied(w)
			return
		}
	}
	if versions := r.Header.Values("MCP-Protocol-Version"); len(versions) > 1 || len(versions) == 1 && versions[0] != mcpVersion {
		fail(w, 400, "protocol_version", "unsupported MCP protocol version")
		return
	}
	session, _ := r.Context().Value(mcpSessionKey{}).(*mcpSession)
	switch r.Method {
	case http.MethodPost:
		s.mcpPost(w, r, session)
	case http.MethodGet:
		s.mcpEvents(w, r, session)
	case http.MethodDelete:
		s.mcpSessions.remove(r.Header.Get(mcpSessionHeader))
		w.WriteHeader(http.StatusNoContent)
	default: // GET patterns on ServeMux also match HEAD.
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (s *Server) mcpPost(w http.ResponseWriter, r *http.Request, session *mcpSession) {
	if ct := r.Header.Get("Content-Type"); ct != "" {
		if media, _, _ := mime.ParseMediaType(ct); media != "application/json" {
			fail(w, 415, "content_type", "expected application/json")
			return
		}
	}
	// A single, case-sensitive envelope. The standard library v2 decoder
	// also rejects duplicate keys (including in arguments) and invalid UTF-8.
	var q mcpRequest
	err := json.UnmarshalRead(http.MaxBytesReader(w, r.Body, 1<<20), &q, json.RejectUnknownMembers(true))
	if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge {
		mcpRequest{}.fail(w, 413, -32600, "Message too large")
		return
	}
	if _, malformed := errors.AsType[*jsontext.SyntacticError](err); malformed || errors.Is(err, io.EOF) {
		mcpRequest{}.fail(w, 400, -32700, "Parse error")
		return
	}
	kind := q.ID.Kind()
	if err != nil || q.JSONRPC != "2.0" || q.Method == "" ||
		q.ID != nil && kind != jsontext.KindString && kind != jsontext.KindNumber {
		mcpRequest{}.fail(w, 400, -32600, "Invalid Request")
		return
	}
	if q.Method != "initialize" && session == nil {
		q.fail(w, 400, -32600, "MCP session required")
		return
	}
	if q.ID == nil {
		// notifications/initialized and other notifications have no RPC reply.
		if q.Method == "initialize" {
			q.fail(w, 400, -32600, "initialize requires a request ID")
			return
		}
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if q.Params != nil && q.Params.Kind() != jsontext.KindBeginObject {
		q.fail(w, 200, -32602, "Invalid params")
		return
	}
	switch q.Method {
	case "initialize":
		if session != nil {
			q.fail(w, 400, -32600, "Session already initialized")
			return
		}
		// With one supported revision, both a match and a counter-offer
		// return mcpVersion. Later requests cannot switch revisions.
		var params struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		if json.Unmarshal(q.Params, &params) != nil || params.ProtocolVersion == "" {
			q.fail(w, 200, -32602, "Expected protocolVersion")
			return
		}
		id, err := s.mcpSessions.create(auth.From(r.Context()), s.Now())
		if err != nil {
			q.fail(w, 500, -32603, "Internal error")
			return
		}
		w.Header().Set(mcpSessionHeader, id)
		q.result(w, M{
			"protocolVersion": mcpVersion,
			"serverInfo":      M{"name": "unraid-agent", "version": s.Version},
			"capabilities":    M{"tools": M{}},
		})
	case "tools/list":
		q.result(w, M{"tools": s.listMCPTools(r)})
	case "tools/call":
		s.callMCPTool(w, r, q)
	case "ping":
		q.result(w, M{})
	default:
		q.fail(w, 200, -32601, "Method not found")
	}
}

// No server-initiated methods are advertised. SSE comments keep the optional
// channel open without inventing events or exposing results to other clients.
func (s *Server) mcpEvents(w http.ResponseWriter, r *http.Request, session *mcpSession) {
	if !session.streaming.CompareAndSwap(false, true) {
		fail(w, 409, "stream", "session already has an event stream")
		return
	}
	defer session.streaming.Store(false)
	w.Header().Set("Content-Type", "text/event-stream")
	controller := http.NewResponseController(w)
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		_ = controller.SetWriteDeadline(time.Now().Add(10 * time.Second))
		if _, err := io.WriteString(w, ": keepalive\n\n"); err != nil || controller.Flush() != nil {
			return
		}
		_ = controller.SetWriteDeadline(time.Time{})
		select {
		case <-session.done:
			return
		case <-r.Context().Done():
			return
		case <-ticker.C:
		}
		state, err := config.Load(s.Dir)
		if err != nil {
			return
		}
		ctx, ok := auth.Authenticate(r, state)
		id := r.Header.Get(mcpSessionHeader)
		if !ok {
			s.mcpSessions.invalidate(id, state)
			return
		}
		if current, _ := s.mcpSessions.use(id, auth.From(ctx), s.Now(), false); current != session {
			return
		}
	}
}
