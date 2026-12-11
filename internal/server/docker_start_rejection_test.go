package server

import (
	"errors"
	"testing"

	"github.com/lrvy/unraid-cli/internal/adapters"
)

func TestDockerStartRejectionReadback(t *testing.T) {
	f := setup(t)
	rejected := &adapters.EngineStatusError{StatusCode: 500}
	before := adapters.Container{ID: first, State: "exited", Started: "original", StartErrorDigest: "old"}
	for _, tc := range []struct {
		name, state, started, digest string
		err                          error
		status                       string
	}{
		{"new daemon error", "exited", "original", "new", rejected, "failed"},
		{"prior error unchanged", "exited", "original", "old", rejected, "unknown"},
		{"no error read back", "created", "original", "", rejected, "unknown"},
		{"transport disconnected", "exited", "original", "new", errors.New("response interrupted"), "unknown"},
		{"pre-dispatch lookup failed", "exited", "original", "new", errors.Join(adapters.ErrNotApplied, rejected), "unknown"},
		{"different start time", "exited", "another", "new", rejected, "unknown"},
		{"running despite lost reply", "running", "another", "", errors.New("connection lost"), "succeeded"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.docker.States[first] = adapters.Container{ID: first, State: tc.state, Started: tc.started, StartErrorDigest: tc.digest}
			result := f.s.verify(t.Context(), first, "start", before, tc.err)
			if result.Status != tc.status || result.Target != first {
				t.Fatalf("unexpected start outcome %s for %s", result.Status, result.Target)
			}
		})
	}
}
