package artifacts

import (
	"github.com/lrvy/unraid-cli/internal/disk"
	"path/filepath"
	"time"
)

type Meta struct {
	ID       string    `json:"id"`
	Owner    string    `json:"owner"`
	Filename string    `json:"filename"`
	Action   string    `json:"action"`
	Target   string    `json:"target"`
	Expires  time.Time `json:"expires"`
}
type Store struct{ Dir string }

func (s Store) path(id string) string {
	return filepath.Join(s.Dir, "artifacts", disk.Hash([]byte(id)))
}
func (s Store) Put(m Meta, b []byte) error {
	if e := disk.Write(s.path(m.ID)+".bin", b); e != nil {
		return e
	}
	return disk.Save(s.path(m.ID)+".json", m)
}
func (s Store) Get(id string) (m Meta, e error) { e = disk.Load(s.path(id)+".json", &m); return }
func (s Store) BytesPath(id string) string      { return s.path(id) + ".bin" }
