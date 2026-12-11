package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/lrvy/unraid-cli/internal/catalog"
	"github.com/lrvy/unraid-cli/internal/disk"
)

type cancelJournalSlot struct {
	Slot         string `json:"slot"`
	Source       string `json:"source"`
	SourceDigest string `json:"source_digest"`
	Destination  string `json:"destination"`
}
type cancelJournal struct {
	Phase           string              `json:"phase"`
	RunID           string              `json:"run_id"`
	From            string              `json:"from_version"`
	To              string              `json:"to_version"`
	Generation      string              `json:"generation"`
	Boot            string              `json:"boot_id"`
	Mounts          string              `json:"mounts"`
	RestoredSHA     string              `json:"restored_sha256"`
	RegistrationSHA string              `json:"registration_sha256"`
	Slots           []cancelJournalSlot `json:"slots"`
}

func cancelJournalPath(state, runID string, create bool) (string, error) {
	if state == "" || !validPublisherSHA(runID) {
		return "", errTarget
	}
	base, err := filepath.EvalSymlinks(state)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(base, "os-cancel")
	if create {
		if e := os.Mkdir(dir, 0700); e != nil && !errors.Is(e, os.ErrExist) {
			return "", e
		}
	}
	st, err := os.Lstat(dir)
	if err != nil {
		return "", err
	}
	if !st.IsDir() || st.Mode().Perm()&0077 != 0 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return "", errTarget
	}
	return filepath.Join(dir, runID+".json"), nil
}

func (n NativeSoftware) lockCancel() (*os.File, error) {
	dir := n.path("/boot/previous")
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil || resolved != dir {
		return nil, errTarget
	}
	f, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func cancelTag(node cancelFile) string {
	if node.info == nil {
		return "-"
	}
	return hash(node.generation())
}
func (n NativeSoftware) cancelSlot(src, dst string) string {
	switch {
	case filepath.Dir(src) == n.path("/boot/previous"):
		return "boot:" + filepath.Base(src)
	case dst == n.path(cancelLivePLG):
		return "registration"
	case dst == n.path(cancelReadme):
		return "readme"
	case src == n.path(cancelFlashPLG):
		return "flash"
	case src == n.path(guiReleaseCache):
		return "report"
	}
	return ""
}
func (n NativeSoftware) cancelSlotNames(slot, temp string) (a, b string, removal bool) {
	if name, ok := strings.CutPrefix(slot, "boot:"); ok && cancelBootFile(name) {
		return n.path("/boot/previous/" + name), n.path("/boot/" + name), false
	}
	switch slot {
	case "registration":
		b = n.path(cancelLivePLG)
	case "readme":
		b = n.path(cancelReadme)
	case "flash":
		a = n.path(cancelFlashPLG)
	case "report":
		a = n.path(guiReleaseCache)
	default:
		return "", "", false
	}
	if b != "" {
		return filepath.Join(filepath.Dir(b), temp), b, false
	}
	return a, filepath.Join(filepath.Dir(a), temp), true
}
func (j cancelJournal) receipt() Reference {
	return Reference{Ref: "os-cancel:" + j.Generation, Values: map[string]string{"from_version": j.From, "to_version": j.To, "boot_id": j.Boot, "restored_sha256": j.RestoredSHA, "registration_sha256": j.RegistrationSHA}}
}

func (n NativeSoftware) recoveryPair(slot cancelJournalSlot, temp string) (cancelPair, bool, error) {
	a, b, removal := n.cancelSlotNames(slot.Slot, temp)
	if a == "" || !validPublisherSHA(slot.Source) || !(slot.Destination == "-" || validPublisherSHA(slot.Destination)) {
		return cancelPair{}, false, errTarget
	}
	s, err := cancelSnapshot(a, slot.Slot == "registration")
	if err != nil {
		return cancelPair{}, false, err
	}
	d, err := cancelSnapshot(b, slot.Slot == "registration")
	if err != nil {
		return cancelPair{}, false, err
	}
	return cancelPair{s, d}, removal, nil
}

// Infer each atomic exchange's disposition from both recorded identities and
// SHA-256s. This works if the process died just before or after its syscall.
func (n NativeSoftware) recoverCancel(ctx context.Context, j *cancelJournal, path string) (Reference, error) {
	boot, from, err := n.osBoot()
	if err != nil || j.Boot != boot || j.From != from || j.From == j.To || !osReleaseNumber.MatchString(j.To) || !validPublisherSHA(j.Generation) || !validPublisherSHA(j.RestoredSHA) || !validPublisherSHA(j.RegistrationSHA) {
		return Reference{}, errTarget
	}
	temp := ".unraid-cli-cancel-" + j.RunID
	if j.Phase == "preparing" || j.Phase == "rolled_back" && len(j.Slots) == 0 {
		// Only the two uniquely named staging files can exist before the first
		// open journal. No native registration or boot path has changed.
		for _, slot := range []string{"registration", "readme"} {
			name, _, _ := n.cancelSlotNames(slot, temp)
			node, err := cancelSnapshot(name, slot == "registration")
			if err != nil {
				return Reference{}, err
			}
			if node.info == nil {
				continue
			}
			if slot == "registration" {
				if node.digest != n.path(guiReleasePLG) {
					return Reference{}, errTarget
				}
			} else {
				data, e := readReleaseFile(name)
				if e != nil || !strings.HasPrefix(normalOSReadme, string(data)) {
					return Reference{}, errTarget
				}
			}
			if err = removeCancelFile(node); err != nil {
				return Reference{}, err
			}
		}
		if j.Phase == "preparing" {
			j.Phase = "rolled_back"
			if err = disk.Save(path, j); err != nil {
				return Reference{}, err
			}
		}
		return Reference{}, ErrNotApplied
	}
	tx := cancelTransaction{dirs: map[string]*os.Root{}}
	defer func() {
		for _, d := range tx.dirs {
			d.Close()
		}
	}()
	var restore []cancelPair
	var garbage []cancelFile
	p := osCancelPlan{boot: j.Boot, mounts: j.Mounts, restoredSHA: j.RestoredSHA, flash: cancelFile{path: n.path(cancelFlashPLG)}, report: cancelFile{path: n.path(guiReleaseCache)}, readme: cancelFile{path: n.path(cancelReadme)}, registration: cancelFile{path: n.path(cancelLivePLG)}, builtin: cancelFile{path: n.path(guiReleasePLG), digest: j.RegistrationSHA}}
	seen := map[string]bool{}
	for _, slot := range j.Slots {
		if seen[slot.Slot] {
			return Reference{}, errTarget
		}
		seen[slot.Slot] = true
		pair, removal, e := n.recoveryPair(slot, temp)
		if e != nil {
			return Reference{}, e
		}
		s, d := cancelTag(pair.from), cancelTag(pair.to)
		staging := slot.Slot == "registration" || slot.Slot == "readme"
		switch j.Phase {
		case "open":
			switch {
			case s == slot.Source && d == slot.Destination:
			case d == slot.Source && s == slot.Destination:
				restore = append(restore, cancelPair{pair.to, pair.from})
			default:
				return Reference{}, errTarget
			}
		case "rolled_back":
			if !((s == slot.Source || staging && s == "-") && d == slot.Destination) {
				return Reference{}, errTarget
			}
			if staging && s != "-" {
				garbage = append(garbage, pair.from)
			}
		case "committed":
			if removal {
				if s != "-" || d != "-" && d != slot.Source {
					return Reference{}, errTarget
				}
				if d != "-" {
					garbage = append(garbage, pair.to)
				}
			} else {
				if d != slot.Source || s != "-" && s != slot.Destination {
					return Reference{}, errTarget
				}
				if s != "-" {
					garbage = append(garbage, pair.from)
				}
			}
			if strings.HasPrefix(slot.Slot, "boot:") {
				if !validPublisherSHA(slot.SourceDigest) {
					return Reference{}, errTarget
				}
				pair.from.digest = slot.SourceDigest
				p.files = append(p.files, pair)
			}
		default:
			return Reference{}, errTarget
		}
	}
	for _, required := range []string{"registration", "readme", "flash", "boot:changes.txt"} {
		if !seen[required] {
			return Reference{}, errTarget
		}
	}
	for _, name := range osBootImages {
		if !seen["boot:"+name] || !seen["boot:"+name+".sha256"] {
			return Reference{}, errTarget
		}
	}
	if j.Phase == "open" {
		for i := len(restore) - 1; i >= 0; i-- {
			if e := tx.move(restore[i]); e != nil {
				return Reference{}, e
			}
		}
		if err = tx.sync(); err != nil {
			return Reference{}, err
		}
		j.Phase = "rolled_back"
		if err = disk.Save(path, j); err != nil {
			return Reference{}, err
		}
		return n.recoverCancel(ctx, j, path)
	}
	if j.Phase == "committed" {
		if err = n.cancelReadback(ctx, p, j.From); err != nil {
			return Reference{}, err
		}
	}
	for _, old := range garbage {
		if _, err := tx.endpoint(old.path); err != nil {
			return Reference{}, err
		}
		if err = removeCancelFile(old); err != nil {
			return Reference{}, err
		}
	}
	if err = tx.sync(); err != nil {
		return Reference{}, err
	}
	if j.Phase == "rolled_back" {
		original, e := n.cancelPlan(ctx, j.From, j.To)
		if e != nil || original.generation != j.Generation {
			return Reference{}, errTarget
		}
		return Reference{}, ErrNotApplied
	}
	left, err := os.ReadDir(n.path("/boot/previous"))
	if err != nil || len(left) != 0 {
		return Reference{}, errTarget
	}
	return j.receipt(), nil
}

func (n NativeSoftware) RecoverOSCancel(ctx context.Context, state, runID string) (Reference, error) {
	if err := authorize(ctx, catalog.OSCancel, "host"); err != nil {
		return Reference{}, err
	}
	path, err := cancelJournalPath(state, runID, false)
	if err != nil {
		return Reference{}, err
	}
	f, err := n.lockCancel()
	if err != nil {
		return Reference{}, err
	}
	defer f.Close()
	data, err := readReleaseFile(path)
	if err != nil {
		return Reference{}, err
	}
	var journal cancelJournal
	if err = json.Unmarshal(data, &journal); err != nil || journal.RunID != runID || len(journal.Slots) > 64 {
		return Reference{}, errTarget
	}
	return n.recoverCancel(ctx, &journal, path)
}
