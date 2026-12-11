package sim

import (
	"encoding/binary"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"time"
)

type DockerLogLine struct {
	Stderr bool
	Text   string
}

type DockerObservations struct {
	TTY                                bool
	Logs                               []DockerLogLine
	CPUUsage, MemoryUsage, MemoryLimit uint64
	NetworkRx, NetworkTx               uint64
	WritableBytes, RootFSBytes         int64
}

func (e *Engine) SetObservations(id string, obs DockerObservations) {
	e.mu.Lock()
	defer e.mu.Unlock()
	c, ok := e.containers[id]
	if !ok {
		panic("seed container before setting observations")
	}
	obs.Logs = slices.Clone(obs.Logs)
	c.Config.Tty, c.observations = obs.TTY, obs
	e.containers[id] = c
}

func (e *Engine) observed(w http.ResponseWriter, r *http.Request, op string) (container, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls[op]++
	c, ok := e.containers[r.PathValue("id")]
	if !ok {
		http.NotFound(w, r)
	}
	return c, ok
}

func (e *Engine) logs(w http.ResponseWriter, r *http.Request) {
	c, ok := e.observed(w, r, "logs")
	if !ok {
		return
	}
	q := r.URL.Query()
	tail, err := strconv.Atoi(q.Get("tail"))
	if err != nil || tail < 1 || q.Get("follow") != "false" || q.Get("stdout") != "true" || q.Get("stderr") != "true" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	lines := c.observations.Logs
	for _, line := range lines[max(0, len(lines)-tail):] {
		if !c.Config.Tty {
			h := [8]byte{1}
			if line.Stderr {
				h[0] = 2
			}
			binary.BigEndian.PutUint32(h[4:], uint32(len(line.Text)))
			w.Write(h[:])
		}
		w.Write([]byte(line.Text))
	}
}

func (e *Engine) stats(w http.ResponseWriter, r *http.Request) {
	c, ok := e.observed(w, r, "stats")
	if !ok {
		return
	}
	if r.URL.Query().Get("stream") != "false" || r.URL.Query().Get("one-shot") != "true" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	out := map[string]any{"id": c.ID}
	if c.State.Status == "running" {
		obs := c.observations
		out["read"] = time.Now().UTC()
		out["cpu_stats"] = map[string]any{"cpu_usage": map[string]uint64{"total_usage": obs.CPUUsage}}
		out["memory_stats"] = map[string]uint64{"usage": obs.MemoryUsage, "limit": obs.MemoryLimit}
		out["networks"] = map[string]any{"eth0": map[string]uint64{"rx_bytes": obs.NetworkRx, "tx_bytes": obs.NetworkTx}}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}
