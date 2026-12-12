package adapters

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDockerUnixTransport(t *testing.T) { // Keep the path below Linux's sockaddr_un length even when TMPDIR is long.
	dir, e := os.MkdirTemp("/tmp", "engine-")
	if e != nil {
		t.Fatal(e)
	}
	defer os.RemoveAll(dir)
	socket := filepath.Join(dir, "sock")
	ln, e := net.Listen("unix", socket)
	if e != nil {
		t.Fatal(e)
	}
	id := strings.Repeat("d", 64)
	var calls []string
	state := "running"
	mux := http.NewServeMux()
	mux.HandleFunc("GET /containers/"+id+"/json", func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, "inspect")
		json.NewEncoder(w).Encode(map[string]any{"Id": id, "State": map[string]string{"Status": state, "StartedAt": "synthetic"}})
	})
	mux.HandleFunc("POST /containers/"+id+"/stop", func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, "stop")
		state = "exited"
		w.WriteHeader(204)
	})
	ts := httptest.NewUnstartedServer(mux)
	ts.Listener.Close()
	ts.Listener = ln
	ts.Start()
	defer ts.Close()
	engine := NewDocker(socket)
	ctx := context.Background()
	before, e := engine.Inspect(ctx, id)
	if e != nil || before.State != "running" {
		t.Fatal("preflight inspection failed")
	}
	if e = engine.Change(ctx, id, "stop"); e != nil {
		t.Fatal(e)
	}
	after, e := engine.Inspect(ctx, id)
	ts.Close()
	if e != nil || after.Version == before.Version || after.ID != id || after.State != "exited" || strings.Join(calls, ",") != "inspect,stop,inspect" {
		t.Fatal("expected native version and state evidence")
	}
}

func TestDockerLogFramingAndBound(t *testing.T) {
	frame := func(stream byte, s string) string {
		header := [8]byte{stream}
		binary.BigEndian.PutUint32(header[4:], uint32(len(s)))
		return string(header[:]) + s
	}
	for _, tc := range []struct {
		name               string
		wire               string
		tty                bool
		out, stderr        string
		truncated, invalid bool
	}{
		{name: "TTY", wire: "a\nb\nc", tty: true, out: "a\nb\n", truncated: true},
		{name: "multiplex", wire: frame(1, "ok") + frame(2, "err"), out: "ok", stderr: "er", truncated: true},
		{name: "exact", wire: frame(2, "1234"), stderr: "1234"},
		{name: "bad frame", wire: frame(3, "bad"), invalid: true},
		{name: "short frame", wire: frame(1, "abcd")[:10], invalid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := readDockerLogs(strings.NewReader(tc.wire), tc.tty, 4)
			if (err != nil) != tc.invalid || got.Stdout != tc.out || got.Stderr != tc.stderr || got.Truncated != tc.truncated {
				t.Fatalf("%+v, err=%v", got, err)
			}
		})
	}
}
