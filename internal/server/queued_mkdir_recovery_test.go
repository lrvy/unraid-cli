package server

import (
	"context"
	"errors"
	"maps"
	"reflect"
	"strings"
	"testing"

	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/runs"
)

// Dispatch goes through the normal adapter, with its exact start and create
// grants. The probe can then drop its acknowledgement without undoing mkdir.
type mkdirRecoveryProbe struct {
	adapters.Shares
	store                runs.Store
	dispatched, resumed  []adapters.ShareQueueDispatch
	observed             [][2]string
	created              adapters.Reference
	loseAck, observeDone bool
	resumeErr            error
	corruptAt            string
}

// Simulate a backend regression after the real fixture returned a valid readback.
func (p *mkdirRecoveryProbe) response(stage string) adapters.Reference {
	ref := p.created
	if p.corruptAt != stage {
		return ref
	}
	ref.Values = maps.Clone(ref.Values)
	switch stage {
	case "dispatch":
		ref.Values["uid"] = "0"
	case "observe":
		// The evidence is internally consistent, but belongs to a different job.
		ref.Ref = strings.Repeat("a", 64)
		ref.Values["job"] = ref.Ref
	case "resume":
		delete(ref.Values, "generation")
	}
	return ref
}

func (p *mkdirRecoveryProbe) DispatchQueue(ctx context.Context, action string, req adapters.ShareQueueDispatch) (adapters.Reference, error) {
	p.dispatched = append(p.dispatched, req)
	rec, err := p.store.Get(req.RunID)
	if err != nil || rec.Status != "pending" || !isQueuedMkdirReceipt(rec) {
		return adapters.Reference{}, errors.New("missing durable mkdir intent before dispatch")
	}
	p.created, err = p.Shares.DispatchQueue(ctx, action, req)
	if err == nil && p.loseAck {
		return adapters.Reference{}, errors.New("lost response after creating directory")
	}
	return p.response("dispatch"), err
}

func (p *mkdirRecoveryProbe) ObserveQueuedMkdir(_ context.Context, state, run, _ string) (string, adapters.Reference, error) {
	p.observed = append(p.observed, [2]string{state, run})
	if p.observeDone {
		return "succeeded", p.response("observe"), nil
	}
	return "unknown", adapters.Reference{}, nil
}

func (p *mkdirRecoveryProbe) ResumeQueuedMkdir(_ context.Context, _ string, req adapters.ShareQueueDispatch) (string, adapters.Reference, error) {
	p.resumed = append(p.resumed, req)
	if p.resumeErr != nil {
		return "", adapters.Reference{}, p.resumeErr
	}
	return "succeeded", p.response("resume"), nil
}

func TestQueuedMkdirRecoveryHTTP(t *testing.T) {
	const key = "mkdir-recover"
	for _, finish := range []string{"dispatch", "observe", "resume"} {
		t.Run(finish, func(t *testing.T) {
			f, in := prepareQueuedMkdir(t, stockMkdirRow)
			f.state.Tokens[0].Actions = []string{queueMkdirStart, queueMkdirCreate}
			f.state.Tokens[0].Targets = []string{"host", "share:media"}
			f.save()
			probe := &mkdirRecoveryProbe{Shares: f.s.Shares, store: f.s.runs, loseAck: finish != "dispatch"}
			f.s.Shares = probe
			plan := f.domainPlan(queueMkdirStart, in)
			post := func() M { return f.domainApply(queueMkdirStart, in, plan, key) }
			get := func(path string) M { return check(t, f.req("GET", path, f.admin, "", nil), 200) }
			rec := post()
			runID := runs.ID("operator", key)
			if rec["id"] != runID || len(probe.dispatched) != 1 || probe.created.Ref != in["job"] || f.model.Calls[queueMkdirStart] != 1 {
				t.Fatalf("unexpected initial dispatch: %v", rec)
			}
			req := probe.dispatched[0]
			if req.StateDir != f.dir || req.RunID != runID || req.ExpectedVersion == "" || req.Job != in["job"] || req.Generation != in["generation"] {
				t.Fatal("dispatch was not bound to the plan, native row and durable run")
			}
			byRequest, byID := "/runs/by-request/"+key, "/runs/"+runID
			// A new server sees only the persisted receipt and the adapter state.
			f.restart()
			f.s.Shares = probe

			checkDenied := func() {
				t.Helper()
				observed, resumed := len(probe.observed), len(probe.resumed)
				f.state.Tokens[0].Actions = []string{queueMkdirStart}
				f.save()
				for _, path := range []string{byRequest, byID} {
					check(t, f.req("GET", path, f.admin, "", nil), 403)
				}
				_, apply := paths(queueMkdirStart)
				check(t, f.req("POST", apply, f.admin, key, M{"input": in, "plan": plan}), 403)
				if len(probe.observed) != observed || len(probe.resumed) != resumed || len(probe.dispatched) != 1 {
					t.Fatal("revoked create authority reached queue recovery")
				}
				f.state.Tokens[0].Actions = []string{queueMkdirStart, queueMkdirCreate}
				f.save()
			}
			if finish != "dispatch" {
				if rec["status"] != "unknown" || probe.created.Values["state"] != "created" {
					t.Fatal("lost acknowledgement did not leave an unknown receipt")
				}
				checkDenied()
				lease, err := f.s.runs.TryLease(runID)
				if err != nil || lease == nil {
					t.Fatal("cannot hold the existing request lease")
				}
				func() {
					defer lease.Close()
					if !reflect.DeepEqual(get(byID), rec) || !reflect.DeepEqual(post(), rec) || len(probe.observed) != 0 || len(probe.resumed) != 0 {
						t.Fatal("another lease holder allowed active recovery")
					}
				}()
				if got := get(byRequest); got["status"] != "unknown" || len(probe.observed) != 1 || probe.observed[0] != [2]string{f.dir, runID} || len(probe.resumed) != 0 {
					t.Fatal("GET did not perform a read-only observation of the original run")
				}
				if finish == "observe" {
					probe.observeDone = true
					rec = get(byID)
					if len(probe.observed) != 2 || len(probe.resumed) != 0 {
						t.Fatal("GET used active recovery to resolve the receipt")
					}
				} else {
					probe.resumeErr = errors.New("temporary recovery failure")
					if got := post(); got["status"] != "unknown" || len(probe.resumed) != 1 {
						t.Fatal("failed resume discarded the recoverable intent")
					}
					probe.resumeErr = nil
					rec = post()
					if len(probe.resumed) != 2 || len(probe.observed) != 1 {
						t.Fatal("duplicate POST did not enter the resume path exclusively")
					}
					for _, resume := range probe.resumed {
						if resume.StateDir != req.StateDir || resume.RunID != req.RunID || resume.Share != req.Share || resume.Path != req.Path || resume.Job != req.Job || resume.Generation != req.Generation || resume.Operation != "mkdir" {
							t.Fatal("replay resumed a different run, job or destination")
						}
					}
				}
			}
			if rec["status"] != "succeeded" {
				t.Fatalf("missing terminal receipt: %v", rec)
			}
			for _, result := range rec["results"].([]any) {
				ev := result.(M)["evidence"].(M)
				v := ev["values"].(M)
				if ev["ref"] != in["job"] || v["operation"] != "mkdir" || v["state"] != "created" || v["generation"] != probe.created.Values["generation"] {
					t.Fatalf("completed receipt lost directory or queue evidence: %v", ev)
				}
			}
			checkDenied()
			observed, resumed := len(probe.observed), len(probe.resumed)
			for _, got := range []M{get(byID), get(byRequest), post()} {
				if !reflect.DeepEqual(got, rec) {
					t.Fatal("terminal receipt changed on lookup or idempotent replay")
				}
			}
			if len(probe.dispatched) != 1 || f.model.Calls[queueMkdirStart] != 1 || len(probe.observed) != observed || len(probe.resumed) != resumed {
				t.Fatal("completed request performed additional adapter work")
			}
		})
	}
}

func TestQueuedMkdirRejectsUnverifiedBackendSuccess(t *testing.T) {
	for _, stage := range []string{"dispatch", "observe", "resume"} {
		t.Run(stage, func(t *testing.T) {
			f, in := prepareQueuedMkdir(t, stockMkdirRow)
			f.state.Tokens[0].Actions = []string{queueMkdirStart, queueMkdirCreate}
			f.state.Tokens[0].Targets = []string{"host", "share:media"}
			f.save()
			p := &mkdirRecoveryProbe{Shares: f.s.Shares, store: f.s.runs, corruptAt: stage, observeDone: true, loseAck: stage != "dispatch"}
			f.s.Shares = p
			plan := f.domainPlan(queueMkdirStart, in)
			apply := func() M { return f.domainApply(queueMkdirStart, in, plan, "bad-evidence") }
			run := apply()
			if run["status"] != "unknown" {
				t.Fatal("dispatch without verified evidence recorded a terminal outcome", run)
			}
			switch stage {
			case "observe":
				run = check(t, f.req("GET", "/runs/by-request/bad-evidence", f.admin, "", nil), 200)
			case "resume":
				run = apply()
			}
			if run["status"] != "unknown" || len(p.dispatched) != 1 {
				t.Fatal("unverified backend success closed the recovery intent", run)
			}
			p.corruptAt = ""
			verified := apply()
			if verified["status"] != "succeeded" || len(p.dispatched) != 1 || f.model.Calls[queueMkdirStart] != 1 {
				t.Fatal("later verified recovery failed or redispatched the job", verified)
			}
		})
	}
}

func TestVerifiedMkdirReceipt(t *testing.T) {
	job := strings.Repeat("1", 64)
	generation := strings.Repeat("e", 64)
	ref := adapters.Reference{Ref: job, Values: map[string]string{
		"state": "created", "job": job, "generation": generation, "mode": "777", "uid": "99", "gid": "100",
	}}
	if !verifiedMkdirReceipt(ref, job) {
		t.Fatal("refused complete case-0 evidence")
	}
	for key, invalid := range map[string][]string{
		"state": {"", "published"}, "job": {"", generation}, "generation": {"", "incomplete", strings.ToUpper(generation)},
		"mode": {"", "755"}, "uid": {"", "0"}, "gid": {"", "0"},
	} {
		t.Run(key, func(t *testing.T) {
			for _, value := range invalid {
				bad := adapters.Reference{Ref: ref.Ref, Values: maps.Clone(ref.Values)}
				bad.Values[key] = value
				if verifiedMkdirReceipt(bad, job) {
					t.Fatalf("accepted invalid %s %q", key, value)
				}
			}
		})
	}
	if verifiedMkdirReceipt(adapters.Reference{Ref: generation, Values: ref.Values}, job) || verifiedMkdirReceipt(ref, generation) || verifiedMkdirReceipt(adapters.Reference{}, "") {
		t.Fatal("accepted mismatched reference or missing input")
	}
	ref.Ref, ref.Values["job"] = "invalid-digest", "invalid-digest"
	if verifiedMkdirReceipt(ref, ref.Ref) {
		t.Fatal("accepted malformed job digest")
	}
}
