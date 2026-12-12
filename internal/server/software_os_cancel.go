package server

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"syscall"

	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/catalog"
	"github.com/lrvy/unraid-cli/internal/disk"
	"github.com/lrvy/unraid-cli/internal/runs"
)

// The adapter owns the remaining journal fields, including native file identities.
// Only these public selectors are needed to match a journal to the gateway run.
type osCancelHeader struct {
	ID           string `json:"run_id"`
	From         string `json:"from_version"`
	To           string `json:"to_version"`
	Generation   string `json:"generation"`
	Boot         string `json:"boot_id"`
	Phase        string `json:"phase"`
	Restored     string `json:"restored_sha256"`
	Registration string `json:"registration_sha256"`
}

var cancelBootID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func cancelDigest(s string) bool {
	b, e := hex.DecodeString(s)
	return len(b) == 32 && e == nil && strings.ToLower(s) == s
}

func (s *Server) osCancelDir() (*os.Root, error) {
	root, e := os.OpenRoot(s.Dir)
	if e != nil {
		return nil, e
	}
	defer root.Close()
	st, e := root.Lstat("os-cancel")
	if e != nil {
		return nil, e
	}
	if !st.IsDir() || st.Mode().Perm()&0077 != 0 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return nil, os.ErrPermission
	}
	dir, e := root.OpenRoot("os-cancel")
	if e != nil {
		return nil, e
	}
	now, e := dir.Stat(".")
	if e != nil || !os.SameFile(st, now) {
		dir.Close()
		return nil, os.ErrPermission
	}
	return dir, nil
}

func cancelJournal(dir *os.Root, id string) (osCancelHeader, os.FileInfo, error) {
	var h osCancelHeader
	if !cancelDigest(id) {
		return h, nil, os.ErrInvalid
	}
	f, e := dir.OpenFile(id+".json", os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if e != nil {
		return h, nil, e
	}
	defer f.Close()
	st, e := f.Stat()
	if e != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) || st.Sys().(*syscall.Stat_t).Nlink != 1 || st.Size() > 8<<20 {
		return h, nil, os.ErrPermission
	}
	b, e := io.ReadAll(io.LimitReader(f, 8<<20+1))
	if e != nil || int64(len(b)) != st.Size() || json.Unmarshal(b, &h) != nil {
		return h, nil, os.ErrInvalid
	}
	if h.ID != id || !cancelDigest(h.Generation) || !cancelBootID.MatchString(h.Boot) || !cancelDigest(h.Restored) || !cancelDigest(h.Registration) || !slices.Contains([]string{"preparing", "open", "committed", "rolled_back"}, h.Phase) {
		return h, nil, os.ErrInvalid
	}
	return h, st, nil
}

func (h osCancelHeader) matches(rec runs.Run) bool {
	if rec.Action != catalog.OSCancel || rec.Owner == "" || rec.RequestID == "" || rec.ID != h.ID || rec.ID != runs.ID(rec.Owner, rec.RequestID) || !slices.Equal(rec.Targets, []string{"host"}) {
		return false
	}
	input := M{"from_version": h.From, "to_version": h.To}
	b, _ := json.Marshal(input)
	action, ok := actionID(catalog.OSCancel)
	return ok && h.From != h.To && action.Input.Valid(input) && disk.Hash(b) == rec.InputHash
}

func cancelResult(ref adapters.Reference, err error, from, to, gen string) runs.Result {
	row := runs.Result{Target: "host", Status: "unknown"}
	if errors.Is(err, adapters.ErrNotApplied) {
		row.Status = "failed"
		return row
	}
	if err != nil {
		return row
	}
	vals := M{}
	for k, v := range ref.Values {
		vals[k] = v
	}
	if ref.Ref != "os-cancel:"+gen || ref.KeyID != "" || ref.VMState != "" || ref.ExpiresAt != nil || ref.Values["from_version"] != from || ref.Values["to_version"] != to || !catalog.OSCancelEvidence().Valid(M{"ref": ref.Ref, "values": vals}) {
		return row
	}
	row.Status, row.Evidence = "succeeded", ref
	return row
}

// Each terminal state needs the corresponding durable native disposition.
// A successful receipt also binds the exact restored bytes and running boot.
func (h osCancelHeader) confirms(row runs.Result) bool {
	if row.Status == "failed" {
		return h.Phase == "rolled_back"
	}
	ref, ok := row.Evidence.(adapters.Reference)
	return row.Status == "succeeded" && h.Phase == "committed" && ok && ref.Values["boot_id"] == h.Boot && ref.Values["restored_sha256"] == h.Restored && ref.Values["registration_sha256"] == h.Registration
}

// A crash can occur between saving the terminal receipt and removing the WAL.
// Preserve that receipt even if the machine has since booted another kernel.
func (h osCancelHeader) savedRow(rec runs.Run) runs.Result {
	if len(rec.Results) != 1 {
		return runs.Result{}
	}
	row := rec.Results[0]
	if rec.Status != row.Status || row.Target != "host" {
		return runs.Result{}
	}
	if row.Status == "failed" && row.Evidence == nil {
		return row
	}
	if row.Status != "succeeded" || !catalog.OSCancelEvidence().Valid(row.Evidence) {
		return runs.Result{}
	}
	var ref adapters.Reference
	raw, err := json.Marshal(row.Evidence)
	if err != nil || json.Unmarshal(raw, &ref) != nil {
		return runs.Result{}
	}
	return cancelResult(ref, nil, h.From, h.To, h.Generation)
}

func (s *Server) executeOSCancel(w http.ResponseWriter, ctx context.Context, op operation, rec runs.Run) {
	from, to := op.input["from_version"].(string), op.input["to_version"].(string)
	gen, ok := strings.CutPrefix(op.versions["host"], s.Backend+":")
	var ref adapters.Reference
	err := adapters.ErrNotApplied
	if ok && cancelDigest(gen) {
		ref, err = s.Software.CancelOS(adapters.WithGrant(ctx, catalog.OSCancel, op.targets), from, to, gen, s.Dir, rec.ID)
	}
	row := cancelResult(ref, err, from, to, gen)
	dir, dirErr := s.osCancelDir()
	if dirErr == nil {
		defer dir.Close()
		h, st, journalErr := cancelJournal(dir, rec.ID)
		switch {
		case journalErr == nil && h.matches(rec) && h.Generation == gen:
			rec, err = s.finishOSCancel(ctx, dir, rec, h, st, row)
			if err != nil {
				internal(w)
				return
			}
			actionReply(w, op.a, rec)
			return
		case !errors.Is(journalErr, os.ErrNotExist):
			row = runs.Result{Target: "host", Status: "unknown"}
		}
	} else if !errors.Is(dirErr, os.ErrNotExist) {
		row = runs.Result{Target: "host", Status: "unknown"}
	}
	rec.Status, rec.Results = row.Status, []runs.Result{row}
	if s.runs.Save(rec) != nil {
		internal(w)
		return
	}
	actionReply(w, op.a, rec)
}

// Roll back an incomplete native exchange, or read back the committed one.
// Never redispatch the original cancellation. Only remove a resolved journal
// after the matching public receipt is durable.
func (s *Server) finishOSCancel(ctx context.Context, dir *os.Root, rec runs.Run, h osCancelHeader, st os.FileInfo, row runs.Result) (runs.Run, error) {
	if !h.confirms(row) {
		ref, err := s.Software.RecoverOSCancel(adapters.WithGrant(ctx, catalog.OSCancel, []string{"host"}), s.Dir, rec.ID)
		row = cancelResult(ref, err, h.From, h.To, h.Generation)
		fresh, info, err := cancelJournal(dir, rec.ID)
		expected := h
		expected.Phase = fresh.Phase
		if err != nil || fresh != expected || !fresh.confirms(row) {
			row = runs.Result{Target: "host", Status: "unknown"}
		} else {
			h, st = fresh, info
		}
	}
	rec.Status, rec.Results = row.Status, []runs.Result{row}
	if err := s.runs.Save(rec); err != nil {
		return rec, err
	}
	if !h.confirms(row) {
		return rec, nil
	}
	named, err := dir.Lstat(rec.ID + ".json")
	if err != nil || !os.SameFile(st, named) {
		return rec, nil
	}
	if err = dir.Remove(rec.ID + ".json"); err != nil {
		return rec, err
	}
	d, err := dir.Open(".")
	if err != nil {
		return rec, err
	}
	defer d.Close()
	return rec, d.Sync()
}

// Restore only already-dispatched operations belonging to this private state.
// Another live agent can hold the same request lease while this one starts.
func (s *Server) recoverOSCancellations(ctx context.Context) error {
	dir, err := s.osCancelDir()
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer dir.Close()
	d, e := dir.Open(".")
	if e != nil {
		return e
	}
	defer d.Close()
	names, e := d.Readdirnames(-1)
	if e != nil {
		return e
	}
	for _, name := range names {
		id, ok := strings.CutSuffix(name, ".json")
		if !ok || !cancelDigest(id) {
			continue
		}
		h, _, err := cancelJournal(dir, id)
		if err != nil {
			continue
		}
		rec, err := s.runs.Get(id)
		if err != nil || !h.matches(rec) {
			continue
		}
		lease, err := s.runs.TryLease(id)
		if err != nil {
			return err
		}
		if lease == nil {
			continue
		}
		rec, err = s.runs.Get(id)
		if err == nil {
			fresh, st, readErr := cancelJournal(dir, id)
			if readErr == nil && fresh.matches(rec) {
				_, err = s.finishOSCancel(ctx, dir, rec, fresh, st, fresh.savedRow(rec))
			}
		}
		lease.Close()
		if err != nil {
			return err
		}
	}
	return nil
}
