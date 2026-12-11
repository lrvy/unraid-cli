package server

import (
	"context"
	"errors"
	"io"
	"os"

	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/disk"
)

func (s *Server) userAvatarInput(op operation) ([]byte, error) {
	ref, ok := op.input["avatar_ref"].(string)
	if !ok {
		return nil, nil
	}
	m, err := s.artifacts.Get(ref)
	if err != nil || m.ID != ref || m.Action != op.a.ID || m.Owner != op.sub.ID || m.Target != op.targets[0] || !s.Now().Before(m.Expires) {
		return nil, adapters.ErrNotApplied
	}
	f, err := os.Open(s.artifacts.BytesPath(ref))
	if err != nil {
		return nil, adapters.ErrNotApplied
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, adapters.AvatarLimit+1))
	if err != nil || !adapters.ValidUserAvatar(b) {
		return nil, adapters.ErrNotApplied
	}
	return b, nil
}
func (s *Server) userUpdateVersion(ctx context.Context, op operation, key string) (string, error) {
	version, err := s.Identity.UserVersion(ctx, op.a.ID, key)
	if err != nil {
		return "", err
	}
	b, err := s.userAvatarInput(op)
	if err != nil {
		return "", err
	}
	return version + ":" + disk.Hash(b), nil
}
func (s *Server) updateUser(ctx context.Context, op operation, user string) (adapters.Reference, error) {
	b, err := s.userAvatarInput(op)
	if err != nil {
		return adapters.Reference{}, err
	}
	var r adapters.Reference
	desc, updateDesc := op.input["description"].(string)
	if updateDesc {
		r, err = s.Identity.ChangeUser(ctx, op.a.ID, user, desc, "")
		if err != nil {
			return adapters.Reference{}, err
		}
	}
	reset, _ := op.input["reset_avatar"].(bool)
	if len(b) > 0 || reset {
		r, err = s.Identity.Avatar(ctx, user, b, reset)
		if err != nil && updateDesc {
			return adapters.Reference{}, errors.New("description applied; avatar unconfirmed")
		}
	}
	return r, err
}
