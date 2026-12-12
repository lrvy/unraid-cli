package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"
)

// Resolve the existing prefix, including share symlinks. A remaining suffix
// may be absent before a queued mkdir or copy. A dangling link, ".." through a
// symlink, or a non-directory ancestor cannot prove disjointness.
func mkdirQueuePath(name string) (string, error) {
	if !filepath.IsAbs(name) || len(name) > 4096 || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return "", errTarget
	}
	current := "/"
	absent := false
	for part := range strings.SplitSeq(name, "/") {
		switch part {
		case "", ".":
			continue
		case "..":
			return "", errTarget
		}
		current = filepath.Join(current, part)
		if absent {
			continue
		}
		st, err := os.Lstat(current)
		if errors.Is(err, fs.ErrNotExist) {
			absent = true
			continue
		}
		if err != nil {
			return "", err
		}
		if st.Mode()&os.ModeSymlink != 0 {
			current, err = filepath.EvalSymlinks(current)
			if err != nil {
				return "", err
			}
		}
	}
	return current, nil
}

type mkdirQueueGuard struct {
	id        string
	paths     []string
	private   map[[2]uint64]bool
	ancestors map[[2]uint64]bool
}

func mkdirQueueInode(st fs.FileInfo) [2]uint64 {
	s := st.Sys().(*syscall.Stat_t)
	return [2]uint64{uint64(s.Dev), s.Ino}
}

func (d *durableQueuedMkdir) queueGuard() (*mkdirQueueGuard, error) {
	m := d.j.rec
	p, err := d.bound()
	if err != nil {
		return nil, err
	}
	defer p.dir.Close()
	g := &mkdirQueueGuard{id: m.ID, private: make(map[[2]uint64]bool), ancestors: make(map[[2]uint64]bool)}
	for _, obj := range []mkdirObject{m.AnchorJob, m.AnchorWork, m.Clone, m.Stage, m.SpoolJob, m.Prepared} {
		if obj.Ino != 0 {
			g.private[[2]uint64{obj.Dev, obj.Ino}] = true
		}
	}
	stage := ".unraid-cli-" + m.ID
	for _, name := range []string{
		filepath.Join(d.r.anchors, m.ID),
		filepath.Join(d.r.spool, ".unraid-cli-mkdir-claims", m.ID),
		filepath.Join(p.dir.Name(), stage),
		filepath.Join(d.n.mountPath(), "user", m.Share, filepath.Dir(m.Relative), stage),
		filepath.Join(d.n.mountPath(), "user0", m.Share, filepath.Dir(m.Relative), stage),
	} {
		resolved, err := mkdirQueuePath(name)
		if err != nil {
			return nil, err
		}
		g.paths = append(g.paths, resolved)
		for parent := filepath.Dir(resolved); ; parent = filepath.Dir(parent) {
			st, err := os.Stat(parent)
			if err == nil {
				g.ancestors[mkdirQueueInode(st)] = true
			} else if !errors.Is(err, fs.ErrNotExist) {
				return nil, err
			}
			if parent == "/" {
				break
			}
		}
	}
	return g, nil
}

func mkdirQueueContains(parent, child string) bool {
	return parent == "/" || child == parent || strings.HasPrefix(child, parent+"/")
}

func (g *mkdirQueueGuard) disjoint(name string, recursive bool) error {
	resolved, err := mkdirQueuePath(name)
	if err != nil {
		return err
	}
	if strings.Contains(resolved, g.id) {
		return errTarget
	}
	for _, path := range g.paths {
		if mkdirQueueContains(path, resolved) || (recursive && mkdirQueueContains(resolved, path)) {
			return errTarget
		}
	}
	// A bind mount may use a different pathname for the same inode. Check
	// ancestors of a referenced child, and the root of a recursive operation.
	for current := resolved; ; current = filepath.Dir(current) {
		st, err := os.Stat(current)
		if err == nil {
			key := mkdirQueueInode(st)
			if g.private[key] || (recursive && current == resolved && g.ancestors[key]) {
				return errTarget
			}
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if current == "/" {
			return nil
		}
	}
}

// queueSnapshot already validated complete JSON lines. Inspect exact names
// and types because the native worker extracts every top-level JSON member.
func mkdirQueueRow(raw []byte, id string) (searchQueueRow, error) {
	var row searchQueueRow
	if !utf8.Valid(raw) {
		return row, errTarget
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return row, errTarget
	}
	seen := make(map[string]bool)
	for dec.More() {
		t, err := dec.Token()
		key, keyOK := t.(string)
		if err != nil || !keyOK || seen[key] {
			return row, errTarget
		}
		seen[key] = true
		val, err := dec.Token()
		if err != nil {
			return row, err
		}
		if key == "action" {
			num, ok := val.(json.Number)
			if !ok {
				return row, errTarget
			}
			a, err := num.Int64()
			if err != nil || a < 0 || a > 15 || fileManagerOps[int(a)] == "" {
				return row, errTarget
			}
			row.Action = int(a)
			continue
		}
		str, ok := val.(string)
		if !ok || strings.Contains(str, id) {
			return row, errTarget
		}
		switch key {
		case "source":
			row.Source = str
		case "target":
			row.Target = str
		case "title", "task":
		case "H":
			if str != "" && str != "H" {
				return row, errTarget
			}
		case "sparse":
			if str != "" && str != "--sparse" {
				return row, errTarget
			}
		case "exist":
			if str != "" && str != "--ignore-existing" {
				return row, errTarget
			}
		case "zfs":
			row.ZFS = str
		default:
			return row, errTarget
		}
	}
	if !seen["action"] || row.Source == "" {
		return row, errTarget
	}
	return row, nil
}

func (g *mkdirQueueGuard) checkRow(row searchQueueRow) error {
	// The worker excludes delete actions from its dataset-prefix sweep.
	// Other nonempty ZFS hints can select datasets with custom mountpoints.
	if row.ZFS != "" && row.Action != 1 && row.Action != 6 {
		return errTarget
	}
	for source := range strings.SplitSeq(row.Source, "\r") {
		if err := g.disjoint(source, row.Action != 0); err != nil {
			return err
		}
	}
	if filepath.IsAbs(row.Target) {
		if err := g.disjoint(row.Target, true); err != nil {
			return err
		}
	}
	switch row.Action {
	case 0, 2, 7:
		// Stock mkdir joins the first source and target; rename joins the
		// first source's parent and target. Use the worker's input spelling
		// before path cleaning so traversal cannot disappear during joining.
		base, _, _ := strings.Cut(row.Source, "\r")
		if row.Action != 0 {
			base = filepath.Dir(base)
		}
		if row.Target == "" {
			return errTarget
		}
		return g.disjoint(base+"/"+row.Target, true)
	default:
		if strings.Contains(row.Target, "/") && !filepath.IsAbs(row.Target) {
			return errTarget
		}
	}
	return nil
}

func (d *durableQueuedMkdir) publicQueueClear(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	path := filepath.Join(d.r.spool, queueFileName)
	spool := shareSearchSpool{dir: d.r.spool}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		dir, err := os.Stat(d.r.spool)
		if err != nil || !dir.IsDir() {
			return errTarget
		}
		if err = spool.idle(); err != nil {
			return err
		}
		if _, err = os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
			return errTarget
		}
		return ctx.Err()
	}
	if err != nil {
		return err
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil {
		return err
	}
	_, raw, err := queueSnapshot(f, path)
	if err != nil {
		return err
	}
	if len(raw) > 0 {
		guard, err := d.queueGuard()
		if err != nil {
			return err
		}
		for line := range bytes.SplitSeq(bytes.TrimSuffix(raw, []byte{'\n'}), []byte{'\n'}) {
			if err = ctx.Err(); err != nil {
				return err
			}
			row, err := mkdirQueueRow(line, d.j.rec.ID)
			if err != nil {
				return err
			}
			if err = guard.checkRow(row); err != nil {
				return err
			}
		}
	}
	now, err := os.Lstat(path)
	if err != nil || !os.SameFile(before, now) || fileGeneration(before) != fileGeneration(now) {
		return errTarget
	}
	// Control.php creates active before it removes the corresponding head.
	return spool.idle()
}
