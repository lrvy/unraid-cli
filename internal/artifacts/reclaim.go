package artifacts

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/lrvy/unraid-cli/internal/disk"
)

func removeIfPresent(path string) error {
	if err := os.Remove(path); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (s Store) RemoveExpired(id string, now time.Time) error {
	lock, err := s.lock(syscall.LOCK_EX)
	if err != nil {
		return err
	}
	defer lock.Close()
	m, err := s.Get(id)
	if errors.Is(err, os.ErrNotExist) { // already swept
		return nil
	}
	if err != nil || now.Before(m.Expires) {
		return err
	}
	path := s.path(id)
	return errors.Join(removeIfPresent(path+".bin"), removeIfPresent(path+".json"))
}

// Maintenance never waits behind a slow upload. Every publisher runs the same
// sweep on admission; any other contention can be retried on the next tick.
func (s Store) Sweep(now time.Time) error {
	lock, err := s.lock(syscall.LOCK_EX | syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return nil
	}
	if err != nil {
		return err
	}
	defer lock.Close()
	_, err = s.sweepLocked(now, "")
	return err
}

type usage struct{ subject, total int64 }

// Keep only complete, unexpired publications. Never follow links or descend
// into other directories; durable plans, receipts and flash have other owners.
func (s Store) sweepLocked(now time.Time, owner string) (used usage, err error) {
	dir := s.directory()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return used, err
	}
	// Unmatched byte files (including invalid or expired pairs) are orphans.
	bins := make(map[string]os.DirEntry)
	for _, e := range entries {
		if key, ok := strings.CutSuffix(e.Name(), ".bin"); ok && !e.IsDir() {
			bins[key] = e
		}
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		path := filepath.Join(dir, e.Name())
		if strings.HasPrefix(e.Name(), ".tmp-") { // crashed disk.Write
			if err := os.Remove(path); err != nil {
				return used, err
			}
			continue
		}
		key, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok {
			continue
		}
		b := bins[key]
		if b != nil && b.Type().IsRegular() && e.Type().IsRegular() {
			data, err := os.ReadFile(path)
			if err != nil {
				return used, err
			}
			var m Meta
			if json.Unmarshal(data, &m) == nil && now.Before(m.Expires) && m.Owner != "" && disk.Hash([]byte(m.ID)) == key {
				st, err := b.Info()
				if err != nil {
					return used, err
				}
				size := st.Size() + int64(len(data))
				used.total += size
				if m.Owner == owner {
					used.subject += size
				}
				delete(bins, key)
				continue
			}
		}
		if err := os.Remove(path); err != nil {
			return used, err
		}
	}
	for _, b := range bins {
		if err := removeIfPresent(filepath.Join(dir, b.Name())); err != nil {
			return used, err
		}
	}
	return used, nil
}
