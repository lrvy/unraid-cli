package server

import (
	"context"
	"errors"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/config"
	"github.com/lrvy/unraid-cli/internal/runs"
)

func TestAdmissionWaitsForPolicyWriter(t *testing.T) {
	f := setup(t)
	in := M{"target": first}
	plan := f.plan("stop", in)
	gate := waitingInspect{f.docker, make(chan struct{}), make(chan struct{})}
	f.s.Docker = gate
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- f.call("stop", plan, "before", in) }()
	<-gate.entered
	// Finish preflight while the administrator holds the lock but has not
	// published the new state. An unlocked Load still sees read/write.
	err := config.WithLockedState(f.dir, func(state config.State) error {
		close(gate.resume)
		select {
		case <-done:
			t.Fatalf("execution passed an uncommitted writer: calls %v", f.docker.Calls)
		case <-time.After(100 * time.Millisecond):
		}
		state.PolicyVersion++
		state.Mode = config.RO
		return config.Save(f.dir, state)
	})
	if err != nil {
		t.Fatal(err)
	}
	check(t, <-done, 403)
	if _, err := f.s.runs.Get(runs.ID("operator", "before")); !errors.Is(err, os.ErrNotExist) || len(f.docker.Calls) != 0 {
		t.Fatalf("denied admission left an intent or dispatched: %v, calls %v", err, f.docker.Calls)
	}
}

func TestAdmissionStaleFingerprintWithoutVersionBump(t *testing.T) {
	f := setup(t)
	in := M{"target": first}
	plan := f.plan("stop", in)
	err := config.WithLockedState(f.dir, func(state config.State) error {
		state.Tokens[1].Label = "edited without a counter bump"
		return config.Save(f.dir, state)
	})
	if err != nil {
		t.Fatal(err)
	}
	check(t, f.call("stop", plan, "stale", in), 409)
	if f.docker.Inspections != 1 || len(f.docker.Calls) != 0 {
		t.Fatal("stale fingerprint reached the backend after planning")
	}
}

// Stop inside the native call, after the Engine has accepted the change.
type admissionEngine struct {
	*adapters.FakeDocker
	pauseAt         string
	pauseInspect    bool
	entered, resume chan struct{}
	inspectedAfterA []string
}

func (d *admissionEngine) Inspect(ctx context.Context, id string) (adapters.Container, error) {
	if len(d.Calls) != 0 {
		d.inspectedAfterA = append(d.inspectedAfterA, id)
		if d.pauseInspect && id == d.pauseAt {
			close(d.entered)
			<-d.resume
		}
	}
	return d.FakeDocker.Inspect(ctx, id)
}

func (d *admissionEngine) Change(ctx context.Context, id, verb string) error {
	err := d.FakeDocker.Change(ctx, id, verb)
	if !d.pauseInspect && id == d.pauseAt {
		close(d.entered)
		<-d.resume
	}
	return err
}

func (d *admissionEngine) LifecycleCollection(ctx context.Context, verb string) ([]adapters.Container, error) {
	var rows []adapters.Container
	for _, id := range []string{first, second} {
		c, err := d.Inspect(ctx, id)
		if err != nil {
			return nil, err
		}
		if c.State == "running" {
			rows = append(rows, c)
		}
	}
	return rows, nil
}

func TestAdmissionLifecycleMembers(t *testing.T) {
	for _, tc := range []struct {
		edit       string
		collection bool
		pauseAt    string
		status     int
	}{
		{"revoked", false, first, 401},
		{"grant", false, first, 403},
		{"version", false, first, 200},
		{"revision", false, first, 409},
		{"fingerprint", false, first, 409},
		{"expired", false, first, 410},
		{"read-only", true, first, 403},
		{"during-inspect", false, second, 401},
		{"revoked", true, second, 200},
	} {
		t.Run(tc.edit+"/"+tc.pauseAt[:1], func(t *testing.T) {
			f := setup(t)
			engine := &admissionEngine{FakeDocker: f.docker, pauseAt: tc.pauseAt, entered: make(chan struct{}), resume: make(chan struct{})}
			engine.pauseInspect = tc.edit == "during-inspect"
			f.s.Docker = engine
			action := "docker.lifecycle.stop"
			input := M{"targets": []string{first, second}}
			if tc.collection {
				action, input = "docker.containers.stop_all", M{}
			}
			pre, apply := paths(action)
			p := check(t, f.req("POST", pre, f.admin, "", M{"action": action, "input": input}), 200)
			body := M{"plan": p["id"], "input": input}
			call := func() *httptest.ResponseRecorder { return f.req("POST", apply, f.admin, "batch", body) }
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() { done <- call() }()
			select {
			case <-engine.entered:
			case w := <-done:
				t.Fatalf("no native dispatch: HTTP %d", w.Code)
			}
			// The active receipt must already identify every member and the
			// admitted handoff, even while the first native call is blocked.
			live := check(t, f.req("GET", "/runs/by-request/batch", f.admin, "", nil), 200)
			members := live["targets"]
			if tc.collection {
				members = live["members"]
			}
			handoff, _ := live["dispatching"].(string)
			if engine.pauseInspect && handoff != "" || !engine.pauseInspect && handoff != tc.pauseAt {
				t.Errorf("wrong handoff during %s: %q", tc.edit, handoff)
			}
			if live["policy_version"] != p["policy_version"] || !reflect.DeepEqual(members, []any{first, second}) {
				t.Error("missing admitted revision, handoff or full member set")
			}
			// Administrative writes must not be blocked by a slow native call.
			edited := make(chan error, 1)
			go func() {
				edited <- config.WithLockedState(f.dir, func(state config.State) error {
					switch tc.edit {
					case "version":
						c := f.docker.States[second]
						c.Version = "changed by another controller"
						f.docker.States[second] = c
						return nil
					case "expired":
						f.s.Now = func() time.Time { return time.Now().Add(time.Hour) }
						return nil
					case "revoked", "during-inspect":
						state.Tokens[0].Revoked = new(time.Now())
					case "grant":
						state.Tokens[0].Grants = []config.Grant{{Action: action, Targets: []string{first}}}
					case "read-only":
						state.Domains["docker"] = config.RO
					case "fingerprint":
						state.Tokens[1].Label = "changed without bump"
						return config.Save(f.dir, state)
					case "revision": // still granted, but not the admitted policy
					}
					state.PolicyVersion++
					return config.Save(f.dir, state)
				})
			}()
			select {
			case err := <-edited:
				if err != nil {
					t.Error(err)
				}
			case <-time.After(3 * time.Second):
				close(engine.resume)
				<-done
				<-edited
				t.Fatal("administrator blocked behind native dispatch")
			}
			close(engine.resume)
			response := <-done
			wantCalls := []string{"stop:" + first}
			if tc.pauseAt == second && !engine.pauseInspect {
				wantCalls = append(wantCalls, "stop:"+second)
			}
			if !slices.Equal(f.docker.Calls, wantCalls) {
				t.Fatalf("unapproved calls: got %v, want %v", f.docker.Calls, wantCalls)
			}
			if tc.pauseAt == first && (tc.status == 401 || tc.status == 403) && slices.Contains(engine.inspectedAfterA, second) {
				t.Error("inspected B after its grant was withdrawn")
			}
			prior := live["results"].([]any)
			if tc.pauseAt == first && (live["status"] != "pending" || len(prior) != 0) || tc.pauseAt == second && (live["status"] != "running" || len(prior) != 1) {
				t.Fatal("wrong pre-dispatch status or result count")
			}
			// Restore access for an independent lookup and retry after restart.
			f.state.PolicyVersion++
			f.save()
			f.restart()
			got := check(t, f.req("GET", "/runs/by-request/batch", f.admin, "", nil), 200)
			rows := got["results"].([]any)
			if len(rows) != 2 || rows[0].(M)["target"] != first || rows[0].(M)["status"] != "succeeded" || rows[0].(M)["evidence"].(M)["version"] != f.docker.States[first].Version || rows[1].(M)["target"] != second {
				t.Fatalf("lost dispatch evidence: %v", rows)
			}
			if len(prior) != 0 && !reflect.DeepEqual(prior[0], rows[0]) {
				t.Fatal("admission changed a recorded result")
			}
			if len(wantCalls) == 1 {
				if got["status"] != "partial" || rows[1].(M)["status"] != "unknown" || rows[1].(M)["not_started"] != true {
					t.Fatalf("remaining work was not marked: %v", rows[1])
				}
			} else if got["status"] != "succeeded" || rows[1].(M)["status"] != "succeeded" {
				t.Fatal("edit after handoff changed dispatched results")
			}
			if result := check(t, response, tc.status); tc.status == 200 && !reflect.DeepEqual(result, got) {
				t.Fatal("response differs from durable receipt")
			}
			if replay := check(t, call(), 200); !reflect.DeepEqual(replay, got) || !slices.Equal(f.docker.Calls, wantCalls) {
				t.Fatal("retry changed evidence or dispatched unstarted work")
			}
		})
	}
}

func TestAdmissionCrossAgentResourceLease(t *testing.T) {
	f := setup(t)
	other := *f
	other.restart()
	in := M{"targets": []string{second, first}}
	batch := f.plan("stop", in)
	single := M{"target": first}
	competing := other.plan("restart", single)
	engine := &admissionEngine{FakeDocker: f.docker, pauseAt: second, entered: make(chan struct{}), resume: make(chan struct{})}
	f.s.Docker = engine
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- f.call("stop", batch, "one", in) }()
	<-engine.entered
	// Different request, different agent, same container. Lock ordering must
	// not change the order in which the batch calls the Engine.
	conflict := other.call("restart", competing, "two", single)
	close(engine.resume)
	finished := <-done
	if !slices.Equal(f.docker.Calls, []string{"stop:" + second, "stop:" + first}) {
		t.Fatalf("overlapping dispatch: %v", f.docker.Calls)
	}
	check(t, conflict, 409)
	check(t, finished, 200)
	check(t, other.call("restart", other.plan("restart", single), "two", single), 200)
}

type changingPlugins struct {
	adapters.Software
	model *adapters.FakeState
}

func (p changingPlugins) ChangePlugin(ctx context.Context, action, id, raw string) (adapters.Reference, error) {
	ref, err := p.Software.ChangePlugin(ctx, action, id, raw)
	p.model.Versions["plugin:second"] = "external update"
	return ref, err
}

func TestAdmissionPluginVersionStopsRemainingMembers(t *testing.T) {
	f := setupDomains(t)
	f.model.Versions["plugin:second"] = "initial"
	f.model.Versions["plugin:third"] = "initial"
	f.s.Software = changingPlugins{f.s.Software, f.model}
	const action = "software.plugins.update_all"
	in := M{"targets": []string{"sample", "second", "third"}}
	plan := f.domainPlan(action, in)
	out := f.domainApply(action, in, plan, "plugins")
	rows := out["results"].([]any)
	if f.model.Calls["changePlugin"] != 1 || out["status"] != "partial" || len(rows) != 3 || rows[1].(M)["not_started"] != true || rows[2].(M)["not_started"] != true {
		t.Fatalf("unexpected plugin dispatch count %d or results %v", f.model.Calls["changePlugin"], rows)
	}
}

// An unplanned command has no target preflight. Pause at receipt creation to
// test the other ordering: the edit cannot commit between auth and Save.
func TestAdmissionSerializesPendingSave(t *testing.T) {
	f := setup(t)
	argv := []string{"/usr/bin/id"}
	f.state.Allowlist = [][]string{argv}
	f.save()
	creating, resume := make(chan struct{}), make(chan struct{})
	f.s.Now = func() time.Time {
		close(creating)
		<-resume
		return time.Now()
	}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		done <- f.req("POST", "/workflows/system.exec/actions/host", f.admin, "command", M{"input": M{"argv": argv}})
	}()
	<-creating
	edited := make(chan error, 1)
	go func() {
		edited <- config.WithLockedState(f.dir, func(state config.State) error {
			if _, err := f.s.runs.Get(runs.ID("operator", "command")); err != nil {
				return err
			}
			state.PolicyVersion++
			state.Mode = config.RO
			return config.Save(f.dir, state)
		})
	}()
	select {
	case err := <-edited:
		close(resume)
		<-done
		t.Fatalf("writer crossed the admission boundary: %v", err)
	case <-time.After(100 * time.Millisecond):
		close(resume)
	}
	if err := <-edited; err != nil {
		t.Fatal(err)
	}
	check(t, <-done, 200)
	if len(f.exec.Calls) != 1 {
		t.Fatalf("admitted command dispatched %d times", len(f.exec.Calls))
	}
}

type interruptedCollection struct{ *admissionEngine }

func (d interruptedCollection) Change(ctx context.Context, id, verb string) error {
	err := d.FakeDocker.Change(ctx, id, verb)
	if id == d.pauseAt {
		panic("lost process after handoff")
	}
	return err
}

func TestAdmissionInterruptedCollection(t *testing.T) {
	for i, interrupted := range []string{first, second} {
		t.Run(interrupted[:1], func(t *testing.T) {
			f := setup(t)
			f.s.Docker = interruptedCollection{&admissionEngine{FakeDocker: f.docker, pauseAt: interrupted}}
			pre, apply := paths("docker.containers.stop_all")
			plan := check(t, f.req("POST", pre, f.admin, "", M{"action": "stop_all", "input": M{}}), 200)
			body := M{"input": M{}, "plan": plan["id"]}
			check(t, f.req("POST", apply, f.admin, "interrupted", body), 500)
			// Only the stored intent knows B existed, even if the inventory changed.
			clear(f.docker.States)
			f.restart()
			got := check(t, f.req("POST", apply, f.admin, "interrupted", body), 200)
			rows := got["results"].([]any)
			if got["dispatching"] != nil || len(rows) != 2 || rows[0].(M)["target"] != first || rows[1].(M)["target"] != second {
				t.Fatalf("incorrect recovery: %v", rows)
			}
			if rows[i].(M)["status"] != "unknown" || rows[i].(M)["not_started"] != nil {
				t.Fatal("interrupted handoff was not marked uncertain")
			}
			if i == 0 && (got["status"] != "unknown" || rows[1].(M)["not_started"] != true) ||
				i == 1 && (got["status"] != "partial" || rows[0].(M)["status"] != "succeeded") {
				t.Fatalf("lost evidence or unstarted work: %v", rows)
			}
			if len(f.docker.Calls) != i+1 || !reflect.DeepEqual(got, check(t, f.req("GET", "/runs/by-request/interrupted", f.admin, "", nil), 200)) {
				t.Fatal("replayed or changed uncertain work")
			}
		})
	}
}
