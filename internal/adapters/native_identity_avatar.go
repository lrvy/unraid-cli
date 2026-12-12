package adapters

import (
	"bytes"
	"context"
	"errors"
	"image/png"
	"os"
	"path/filepath"

	"github.com/lrvy/unraid-cli/internal/disk"
)

const AvatarLimit = 512 << 10

func ValidUserAvatar(b []byte) bool {
	if len(b) == 0 || len(b) > AvatarLimit {
		return false
	}
	config, err := png.DecodeConfig(bytes.NewReader(b))
	if err != nil || config.Width <= 0 || config.Height <= 0 || int64(config.Width)*int64(config.Height) > 4096*4096 {
		return false
	}
	_, err = png.Decode(bytes.NewReader(b))
	return err == nil
}
func (n *NativeIdentity) avatarVersion(user string) (string, error) {
	path := n.path("/boot/config/plugins/dynamix/users/" + user + ".png")
	st, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "absent", nil
	}
	if err != nil || !st.Mode().IsRegular() || st.Size() > AvatarLimit {
		return "", errTarget
	}
	b, err := regular(path)
	if err != nil {
		return "", errTarget
	}
	return disk.Hash(b), nil
}
func (n *NativeIdentity) Avatar(ctx context.Context, user string, b []byte, reset bool) (Reference, error) {
	if err := authorize(ctx, userUpdate, "user:"+user); err != nil {
		return Reference{}, err
	}
	if _, err := n.UserVersion(ctx, userUpdate, "user:"+user); err != nil || (!reset && !ValidUserAvatar(b)) {
		return Reference{}, ErrNotApplied
	}
	path := n.path("/boot/config/plugins/dynamix/users/" + user + ".png")
	dir := filepath.Dir(path)
	if !reset {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return Reference{}, ErrNotApplied
		}
		real, err := filepath.EvalSymlinks(dir)
		if err != nil || real != dir {
			return Reference{}, ErrNotApplied
		}
		if err = disk.Write(path, b); err != nil {
			return Reference{}, err
		}
	} else {
		real, err := filepath.EvalSymlinks(dir)
		if !errors.Is(err, os.ErrNotExist) && (err != nil || real != dir) {
			return Reference{}, ErrNotApplied
		}
		if err = os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return Reference{}, err
		}
	}
	version, err := n.avatarVersion(user)
	if err != nil || reset && version != "absent" || !reset && version != disk.Hash(b) {
		return Reference{}, errTarget
	}
	return Reference{Ref: "avatar:" + version}, nil
}
func (f FakeIdentity) Avatar(ctx context.Context, user string, b []byte, reset bool) (Reference, error) {
	if err := authorize(ctx, userUpdate, "user:"+user); err != nil {
		return Reference{}, err
	}
	defer f.locked("avatar")()
	if !reset && !ValidUserAvatar(b) {
		return Reference{}, ErrNotApplied
	}
	return f.change("user:"+user, func() { f.Versions["avatar:"+user] = disk.Hash(b) })
}
