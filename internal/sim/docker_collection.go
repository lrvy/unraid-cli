package sim

import (
	"encoding/json/v2"
	"net/http"
)

func (e *Engine) listContainers(w http.ResponseWriter, r *http.Request) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls["list"]++
	type item struct {
		Id    string
		State string
	}
	rows := []item{}
	for _, c := range e.containers {
		rows = append(rows, item{c.ID, c.State.Status})
	}
	_ = json.MarshalWrite(w, rows)
}
