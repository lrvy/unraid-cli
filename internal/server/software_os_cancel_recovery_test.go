package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/catalog"
	"github.com/lrvy/unraid-cli/internal/disk"
	"github.com/lrvy/unraid-cli/internal/runs"
)

const cancelRecoveryPrivate = "fixture-private-journal-slot"

// A torn dispatch has a durable host run and a separate native WAL. The
// callback models the disposition of the stock files before the run was saved.
type cancelRecoveryFixture struct {
	*domainsFixture
	record  runs.Run
	header  M
	path    string
	backend *cancelRecoveryBackend
}

type cancelRecoveryBackend struct {
	adapters.Software
	fixture       *cancelRecoveryFixture
	calls         int
	resolvedPhase string
	ref           adapters.Reference
	err           error
}

func (b *cancelRecoveryBackend) RecoverOSCancel(ctx context.Context, state, id string) (adapters.Reference, error) {
	b.fixture.t.Helper()
	b.calls++
	if state != b.fixture.s.Dir || id != b.fixture.record.ID {
		b.fixture.t.Fatal("recovery backend received another run or state directory")
	}
	// FakeSoftware checks the same native host grant before its default refusal.
	if _, err := b.Software.RecoverOSCancel(ctx, state, id); !errors.Is(err, adapters.ErrNotApplied) {
		b.fixture.t.Fatal("recovery dispatch lacked the selected native host grant", err)
	}
	if b.resolvedPhase != "" {
		b.fixture.header["phase"] = b.resolvedPhase
		b.fixture.saveHeader()
	}
	return b.ref, b.err
}

func newCancelRecoveryFixture(t *testing.T, phase string) *cancelRecoveryFixture {
	t.Helper()
	f := &cancelRecoveryFixture{domainsFixture: setupDomains(t)}
	f.state.Tokens[0].Actions = []string{catalog.OSCancel}
	f.state.Tokens[0].Targets = []string{"host"}
	f.save()
	key := disk.ID()
	owner := f.state.Tokens[0].ID
	input := M{"from_version": "7.4.1", "to_version": "7.4.2"}
	raw, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	f.record = runs.Run{ID: runs.ID(owner, key), Owner: owner, RequestID: key, Action: catalog.OSCancel,
		Targets: []string{"host"}, InputHash: disk.Hash(raw), Status: "pending", Created: f.s.Now(), Results: []runs.Result{}}
	f.header = M{
		"run_id": f.record.ID, "from_version": input["from_version"], "to_version": input["to_version"],
		"boot_id": disk.ID(), "generation": strings.Repeat("a", 64), "phase": phase,
		"restored_sha256": strings.Repeat("b", 64), "registration_sha256": strings.Repeat("c", 64),
		"slots": []any{M{"slot": "boot:changes.txt", "source": cancelRecoveryPrivate}},
	}
	f.path = filepath.Join(f.s.Dir, "os-cancel", f.record.ID+".json")
	if err := os.MkdirAll(filepath.Dir(f.path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := f.s.runs.Save(f.record); err != nil {
		t.Fatal(err)
	}
	f.saveHeader()
	values := make(map[string]string)
	for _, key := range []string{"boot_id", "from_version", "to_version", "restored_sha256", "registration_sha256"} {
		values[key] = f.header[key].(string)
	}
	f.backend = &cancelRecoveryBackend{Software: f.s.Software, fixture: f, ref: adapters.Reference{Ref: "os-cancel:" + f.header["generation"].(string), Values: values}}
	f.s.Software = f.backend
	return f
}

func (f *cancelRecoveryFixture) saveHeader() {
	f.t.Helper()
	if err := disk.Save(f.path, f.header); err != nil {
		f.t.Fatal(err)
	}
}

func (f *cancelRecoveryFixture) restartForRecovery() {
	f.t.Helper()
	f.s.Close()
	restarted, err := NewWithAdapters(f.s.Dir, f.s.Version, f.s.Adapters)
	if err != nil {
		f.t.Fatal("one recovery record prevented startup")
	}
	f.s = restarted
	f.t.Cleanup(restarted.Close)
}

func (f *cancelRecoveryFixture) publicReceipt() M {
	f.t.Helper()
	got := f.req("GET", "/runs/by-request/"+f.record.RequestID, f.admin, "", nil)
	if bytes.Contains(got.Body.Bytes(), []byte(cancelRecoveryPrivate)) {
		f.t.Fatal("recovery lookup exposed private journal or backend fields")
	}
	return check(f.t, got, 200)
}

func TestOSCancelRecoveryPersistsTerminalReceipt(t *testing.T) {
	for _, tc := range []struct{ phase, want string }{{"committed", "succeeded"}, {"rolled_back", "failed"}, {"open", "failed"}, {"preparing", "failed"}} {
		t.Run(tc.phase, func(t *testing.T) {
			f := newCancelRecoveryFixture(t, tc.phase)
			if tc.phase == "open" || tc.phase == "preparing" {
				f.backend.resolvedPhase = "rolled_back"
			}
			if tc.want == "failed" {
				f.backend.ref = adapters.Reference{}
				f.backend.err = adapters.ErrNotApplied
			}
			// Re-open the same on-disk state using the normal startup constructor.
			f.restartForRecovery()
			if f.backend.calls != 1 {
				t.Fatalf("startup recovery ran %d times", f.backend.calls)
			}
			got := f.publicReceipt()
			if got["status"] != tc.want || got["id"] != f.record.ID || got["request_id"] != f.record.RequestID {
				t.Fatal("wrong recovered disposition")
			}
			rows, ok := got["results"].([]any)
			if !ok || len(rows) != 1 {
				t.Fatal("missing host disposition")
			}
			row := rows[0].(M)
			if row["target"] != "host" || row["status"] != tc.want {
				t.Fatal("wrong host disposition")
			}
			if tc.want == "succeeded" {
				if !catalog.OSCancelEvidence().Valid(row["evidence"]) {
					t.Fatal("invalid recovered cancellation evidence")
				}
				ev := row["evidence"].(M)
				if ev["ref"] != f.backend.ref.Ref || ev["values"].(M)["boot_id"] != f.header["boot_id"] {
					t.Fatal("recovery returned another operation's evidence")
				}
			} else if row["evidence"] != nil {
				t.Fatal("rolled back cancellation returned completion evidence")
			}

			_, path := paths(catalog.OSCancel)
			body := M{"plan": "expired-original-plan", "input": M{"from_version": "7.4.1", "to_version": "7.4.2"}}
			replay := check(t, f.req("POST", path, f.admin, f.record.RequestID, body), 200)
			if !reflect.DeepEqual(replay, got) || !reflect.DeepEqual(check(t, f.req("GET", "/runs/"+f.record.ID, f.admin, "", nil), 200), got) {
				t.Fatal("terminal receipt changed on replay or lookup")
			}
			if f.backend.calls != 1 || f.model.Calls["cancelOS"] != 0 || f.model.Calls["osCancelVersion"] != 0 {
				t.Fatal("lookup or replay repeated native cancellation")
			}
			check(t, f.req("GET", "/runs/"+f.record.ID, f.reader, "", nil), 403)
		})
	}
}

func TestOSCancelRecoveryRequiresMatchingRunAndLease(t *testing.T) {
	for _, scenario := range []string{"held lease", "wrong action", "wrong owner", "wrong target", "input hash mismatch", "foreign journal", "missing receipt"} {
		t.Run(scenario, func(t *testing.T) {
			f := newCancelRecoveryFixture(t, "committed")
			id := f.record.ID
			switch scenario {
			case "held lease":
				lease, err := f.s.runs.TryLease(id)
				if err != nil || lease == nil {
					t.Fatal("fixture could not claim the request", err)
				}
				defer lease.Close()
			case "wrong action":
				f.record.Action = "software.os_rollback"
			case "wrong owner":
				f.record.Owner = "unrelated-fixture-owner"
			case "wrong target":
				f.record.Targets = []string{"plugin:sample"}
			case "input hash mismatch":
				f.record.InputHash = disk.Hash([]byte(`{"from_version":"7.4.3","to_version":"7.4.2"}`))
			case "foreign journal":
				f.header["run_id"] = runs.ID(f.record.Owner, disk.ID())
				f.saveHeader()
			}
			if scenario == "missing receipt" {
				p := filepath.Join(f.s.Dir, "runs", disk.Hash([]byte(id))+".json")
				if err := os.Remove(p); err != nil {
					t.Fatal(err)
				}
			} else if err := f.s.runs.Save(f.record); err != nil {
				t.Fatal(err)
			}
			before, fixtureReadErr := f.s.runs.Get(id)
			if scenario != "missing receipt" && fixtureReadErr != nil {
				t.Fatal(fixtureReadErr)
			}
			// One invalid journal cannot make the service unavailable or
			// authorize edits to a different receipt.
			f.restartForRecovery()
			if f.backend.calls != 0 {
				t.Fatal("unclaimed or unrelated run reached the native recovery backend")
			}
			if scenario == "held lease" {
				receipt := f.publicReceipt()
				if receipt["status"] != "pending" || f.backend.calls != 0 {
					t.Fatal("live lease allowed public lookup to recover the active writer")
				}
			}
			after, err := f.s.runs.Get(id)
			if scenario == "missing receipt" {
				if !errors.Is(err, os.ErrNotExist) {
					t.Fatal("missing owner receipt was created")
				}
				return
			}
			if err != nil || !reflect.DeepEqual(before, after) {
				t.Fatal("unclaimed or unrelated receipt was changed", err)
			}
		})
	}
}

func TestOSCancelRecoverySuppressesUnverifiedEvidence(t *testing.T) {
	for _, scenario := range []string{"backend error", "wrong generation", "wrong release", "wrong boot", "wrong restored digest", "wrong registration digest", "success with open journal", "refusal with committed journal", "unexpected private field"} {
		t.Run(scenario, func(t *testing.T) {
			f := newCancelRecoveryFixture(t, "committed")
			switch scenario {
			case "backend error":
				f.backend.err = errors.New(cancelRecoveryPrivate)
			case "wrong generation":
				f.backend.ref.Ref = "os-cancel:" + strings.Repeat("d", 64)
			case "wrong release":
				f.backend.ref.Values["to_version"] = "7.4.3"
			case "wrong boot":
				f.backend.ref.Values["boot_id"] = disk.ID()
			case "wrong restored digest":
				f.backend.ref.Values["restored_sha256"] = strings.Repeat("f", 64)
			case "wrong registration digest":
				f.backend.ref.Values["registration_sha256"] = strings.Repeat("e", 64)
			case "success with open journal":
				f.header["phase"] = "open"
				f.saveHeader()
			case "refusal with committed journal":
				f.backend.err = adapters.ErrNotApplied
			case "unexpected private field":
				f.backend.ref.Values["sensitive"] = cancelRecoveryPrivate
			}
			f.restartForRecovery()
			got := f.publicReceipt()
			if got["status"] != "unknown" {
				t.Fatal("unverified recovery did not retain an uncertain disposition")
			}
			if _, err := os.Stat(f.path); err != nil {
				t.Fatal("uncertain recovery lost its WAL", err)
			}
			for _, row := range got["results"].([]any) {
				if row.(M)["evidence"] != nil {
					t.Fatal("unverified recovered evidence escaped")
				}
			}
			if f.model.Calls["cancelOS"] != 0 {
				t.Fatal("uncertain recovery reran native cancellation")
			}
		})
	}
}

// Simulate a crash after durable receipt replacement and before journal unlink.
// The next boot may no longer have the old mounts to inspect.
func TestOSCancelRecoveryKeepsSavedTerminalReceipt(t *testing.T) {
	for _, phase := range []string{"committed", "rolled_back"} {
		t.Run(phase, func(t *testing.T) {
			f := newCancelRecoveryFixture(t, phase)
			row := runs.Result{Target: "host", Status: "succeeded", Evidence: f.backend.ref}
			if phase == "rolled_back" {
				row = runs.Result{Target: "host", Status: "failed"}
			}
			f.record.Results, f.record.Status = []runs.Result{row}, row.Status
			if err := f.s.runs.Save(f.record); err != nil {
				t.Fatal(err)
			}
			var expected M
			raw, err := json.Marshal(f.record)
			if err != nil || json.Unmarshal(raw, &expected) != nil {
				t.Fatal("invalid saved terminal fixture")
			}
			f.backend.ref, f.backend.err = adapters.Reference{}, errors.New(cancelRecoveryPrivate)
			f.restartForRecovery()
			got := f.publicReceipt()
			if !reflect.DeepEqual(got, expected) || f.backend.calls != 0 || f.model.Calls["cancelOS"] != 0 {
				t.Fatal("restart repeated a resolved native operation or changed its saved receipt")
			}
			if _, err := os.Lstat(f.path); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("matching terminal WAL was not retired", err)
			}
			f.restartForRecovery()
			if got := f.publicReceipt(); !reflect.DeepEqual(got, expected) || f.backend.calls != 0 {
				t.Fatal("second restart changed the durable receipt")
			}
		})
	}
}

func TestOSCancelRecoveryDoesNotTrustMismatchedTerminalEvidence(t *testing.T) {
	for _, field := range []string{"ref", "boot_id", "restored_sha256", "registration_sha256", "unexpected private field"} {
		t.Run(field, func(t *testing.T) {
			f := newCancelRecoveryFixture(t, "committed")
			ref := f.backend.ref
			switch field {
			case "ref":
				ref.Ref = "os-cancel:" + strings.Repeat("e", 64)
			case "boot_id":
				ref.Values[field] = disk.ID()
			case "unexpected private field":
				ref.Values["private"] = cancelRecoveryPrivate
			default:
				ref.Values[field] = strings.Repeat("e", 64)
			}
			f.record.Status, f.record.Results = "succeeded", []runs.Result{{Target: "host", Status: "succeeded", Evidence: ref}}
			if err := f.s.runs.Save(f.record); err != nil {
				t.Fatal(err)
			}
			f.backend.ref, f.backend.err = adapters.Reference{}, errors.New(cancelRecoveryPrivate)
			f.restartForRecovery()
			got := f.publicReceipt()
			if got["status"] != "unknown" || f.model.Calls["cancelOS"] != 0 {
				t.Fatal("mismatched durable evidence reported success or reran dispatch")
			}
			if _, err := os.Lstat(f.path); err != nil {
				t.Fatal("mismatched receipt discarded native recovery evidence", err)
			}
		})
	}
}
