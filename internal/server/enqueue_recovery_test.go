package server

import (
	"context"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/auth"
	"github.com/lrvy/unraid-cli/internal/disk"
	"github.com/lrvy/unraid-cli/internal/runs"
)

// Only DispatchQueue can append. The embedded fake implements the actual
// enqueue grant and native-shaped queue row; recovery inspects its saved row.
type managedEnqueueProbe struct {
	adapters.Shares
	store                                  runs.Store
	request                                adapters.ShareQueueDispatch
	receipt                                adapters.Reference
	appendCalls, observeCalls, resumeCalls int
	lost                                   bool
	corrupt                                string
}

func (p *managedEnqueueProbe) DispatchQueue(ctx context.Context, action string, r adapters.ShareQueueDispatch) (adapters.Reference, error) {
	p.appendCalls++
	p.request = r
	rec, err := p.store.Get(r.RunID)
	if err != nil || auth.From(ctx).ID != "operator" || action != shareQueueEnqueue || rec.Action != action ||
		rec.Owner != "operator" || rec.Status != "pending" || !isQueuedMkdirReceipt(rec) ||
		!slices.Equal(rec.Targets, []string{"host", "share:media"}) || r.Job != "" || r.ExpectedVersion == "" {
		return adapters.Reference{}, errors.New("missing subject-bound enqueue intent")
	}
	p.receipt, err = p.Shares.DispatchQueue(ctx, action, r)
	if err == nil && p.lost {
		return adapters.Reference{}, errors.New("lost reply after appending")
	}
	return p.receipt, err
}

func (p *managedEnqueueProbe) report(ctx context.Context, state, run, action string) (string, adapters.Reference, error) {
	if auth.From(ctx).ID != "operator" || action != shareQueueEnqueue || state != p.request.StateDir || run != p.request.RunID {
		return "", adapters.Reference{}, errors.New("wrong caller, action or run")
	}
	if p.corrupt == "bare-running" {
		return "running", adapters.Reference{Values: map[string]string{"state": "running", "generation": p.receipt.Values["generation"]}}, nil
	}
	ref := adapters.Reference{Ref: p.receipt.Ref, Values: maps.Clone(p.receipt.Values)}
	switch p.corrupt {
	case "job":
		ref.Values["job"] = disk.Hash([]byte("unrelated queue record"))
	case "digest":
		ref.Ref, ref.Values["job"] = "invalid", "invalid"
	case "state":
		ref.Values["state"] = "created"
	case "generation":
		ref.Values["generation"] = "wrong generation"
	}
	return "succeeded", ref, nil
}

func (p *managedEnqueueProbe) ObserveQueuedMkdir(ctx context.Context, state, run, action string) (string, adapters.Reference, error) {
	p.observeCalls++
	return p.report(ctx, state, run, action)
}

func (p *managedEnqueueProbe) ResumeQueuedMkdir(ctx context.Context, action string, r adapters.ShareQueueDispatch) (string, adapters.Reference, error) {
	p.resumeCalls++
	if r.Job != "" || r.Operation != "mkdir" || r.Share != p.request.Share || r.Path != p.request.Path || r.Generation != p.request.Generation {
		return "", adapters.Reference{}, errors.New("unbound enqueue replay")
	}
	return p.report(ctx, r.StateDir, r.RunID, action)
}

func TestManagedEnqueueRecoveryHTTP(t *testing.T) {
	const key = "lost-mkdir-enqueue"
	for _, scenario := range []string{"direct", "passive-observation", "receipt-recovery"} {
		t.Run(scenario, func(t *testing.T) {
			f := setupDomains(t)
			in := M{"operation": "mkdir", "share": "media", "path": "recovered child", "generation": readQueueFixture(t, f)["generation"]}
			// This token can schedule a folder but cannot start the file manager.
			both := []string{shareQueueEnqueue, queueMkdirCreate, "shares.jobs.queue.get", "shares.files.list"}
			f.state.Tokens[0].Actions, f.state.Tokens[0].Targets = both, []string{"host", "share:media"}
			f.state.Tokens[1].Actions, f.state.Tokens[1].Targets = both, []string{"host", "share:media"}
			f.save()
			p := &managedEnqueueProbe{Shares: f.s.Shares, store: f.s.runs, lost: scenario != "direct"}
			f.s.Shares = p
			plan := f.domainPlan(shareQueueEnqueue, in)
			runID := runs.ID("operator", key)
			replay := func() M { return f.domainApply(shareQueueEnqueue, in, plan, key) }
			byKey, byID := "/runs/by-request/"+key, "/runs/"+runID
			get := func(path string) M { return check(t, f.req("GET", path, f.admin, "", nil), 200) }
			rec := replay()
			if p.appendCalls != 1 || f.model.Calls[shareQueueEnqueue] != 1 || p.request.StateDir != f.dir || p.request.RunID != runID || rec["owner"] != "operator" || rec["id"] != runID {
				t.Fatalf("incorrect enqueue dispatch: %v", rec)
			}
			raw := f.model.Tasks["file.manager.jobs"]
			job := disk.Hash([]byte(strings.TrimSuffix(raw, "\n")))
			q := readQueueFixture(t, f)
			if strings.Count(raw, "\n") != 1 || !reflect.DeepEqual(q["items"], []any{M{"id": job, "operation": "mkdir"}}) || p.receipt.Ref != job || q["generation"] != p.receipt.Values["generation"] {
				t.Fatal("append did not create exactly one native-shaped job")
			}
			f.restart()
			f.s.Shares = p
			_, apply := paths(shareQueueEnqueue)
			// By-key lookup is subject-local. A separately authorized subject
			// cannot use the owner's run or plan to recover the same mutation.
			check(t, f.req("GET", byID, f.reader, "", nil), 403)
			check(t, f.req("GET", byKey, f.reader, "", nil), 404)
			check(t, f.req("POST", apply, f.reader, key, M{"plan": plan, "input": in}), 403)
			otherInput := maps.Clone(in)
			otherInput["path"] = "different child"
			check(t, f.req("POST", apply, f.admin, key, M{"plan": plan, "input": otherInput}), 409)
			f.state.Tokens[0].Actions = []string{shareQueueEnqueue}
			f.save()
			for _, path := range []string{byID, byKey} {
				check(t, f.req("GET", path, f.admin, "", nil), 403)
			}
			check(t, f.req("POST", apply, f.admin, key, M{"plan": plan, "input": in}), 403)
			if p.observeCalls != 0 || p.resumeCalls != 0 || p.appendCalls != 1 {
				t.Fatal("foreign or revoked token reached the queue")
			}
			f.state.Tokens[0].Actions = both
			f.save()

			expectedState := "queued"
			if p.lost {
				if rec["status"] != "unknown" {
					t.Fatal("lost enqueue returned a terminal receipt", rec)
				}
				if scenario == "passive-observation" {
					rec = get(byID)
					if p.observeCalls != 1 || p.resumeCalls != 0 {
						t.Fatal("passive lookup entered writable recovery")
					}
				} else {
					// Stock WebGUI takes the sole row while the server is down.
					// Its consumed-row proof is a test double for the native journal.
					f.model.Tasks["file.manager.jobs"] = ""
					expectedState = "accepted"
					p.receipt.Values = maps.Clone(p.receipt.Values)
					p.receipt.Values["state"] = expectedState
					p.receipt.Values["generation"] = readQueueFixture(t, f)["generation"].(string)
					for _, bad := range []string{"job", "digest", "state", "generation", "bare-running"} {
						p.corrupt = bad
						got := get(byKey)
						if got["status"] != "unknown" || p.resumeCalls != 0 {
							t.Fatalf("invalid %s evidence accepted on GET: %v", bad, got)
						}
					}
					p.corrupt = "job"
					if got := replay(); got["status"] != "unknown" || p.resumeCalls != 1 {
						t.Fatal("invalid resume evidence accepted", got)
					}
					p.corrupt = ""
					rec = replay()
					if p.resumeCalls != 2 || p.observeCalls != 5 {
						t.Fatal("receipt replay took an unexpected path")
					}
				}
			}
			if rec["status"] != "succeeded" || !reflect.DeepEqual(rec["targets"], []any{"host", "share:media"}) || len(rec["results"].([]any)) != 2 {
				t.Fatal("incorrect final receipt", rec)
			}
			for _, item := range rec["results"].([]any) {
				result := item.(M)
				ev := result["evidence"].(M)
				v := ev["values"].(M)
				if result["status"] != "succeeded" || ev["ref"] != job || v["job"] != job || v["original_job"] != job || v["generation"] != p.receipt.Values["generation"] || v["state"] != expectedState || v["operation"] != "mkdir" {
					t.Fatal("receipt does not identify the scheduled native job", ev)
				}
			}
			observed, resumed := p.observeCalls, p.resumeCalls
			if !reflect.DeepEqual(get(byID), rec) || !reflect.DeepEqual(replay(), rec) || observed != p.observeCalls || resumed != p.resumeCalls || p.appendCalls != 1 || f.model.Calls[shareQueueEnqueue] != 1 {
				t.Fatal("terminal lookup or replay repeated adapter work")
			}
			if scenario == "receipt-recovery" {
				raw = ""
			}
			if f.model.Tasks["file.manager.jobs"] != raw || f.model.Calls[shareQueueStart] != 0 || f.model.Tasks["file.manager.active"] != "" {
				t.Fatal("enqueue receipt recovery changed the queue or started a job")
			}
			_, list := paths("shares.files.list")
			dirs := check(t, f.req("POST", list, f.admin, "", M{"input": M{"target": "media", "path": "."}}), 200)
			if !reflect.DeepEqual(dirs["items"], []any{"song.flac"}) {
				t.Fatal("enqueue created the requested directory", dirs)
			}
		})
	}
}
