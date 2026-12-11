package adapters

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// A successful prepare can be used later by its owner. Keep its publisher
// subject out of public receipts. Only release identities verified on this
// boot under the same emhttp registration can authorize a selected install.
const publisherProofDirectory = ".unraid-cli-publisher"

func (n NativeSoftware) publisherProof(identity, version, releaseSHA, pluginSHA string, create bool) error {
	if !validPublisherSHA(identity) || !validPublisherVersion(version) || !validPublisherSHA(releaseSHA) || !validPublisherSHA(pluginSHA) {
		return ErrNotApplied
	}
	tmp, err := n.osPLGCache().openTmp()
	if err != nil {
		return ErrNotApplied
	}
	defer tmp.Close()
	if create {
		if err := tmp.Mkdir(publisherProofDirectory, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return ErrNotApplied
		}
	}
	st, err := tmp.Lstat(publisherProofDirectory)
	if err != nil || !st.IsDir() || st.Mode().Perm() != 0700 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return ErrNotApplied
	}
	dir, err := tmp.OpenRoot(publisherProofDirectory)
	if err != nil {
		return ErrNotApplied
	}
	defer dir.Close()
	pinned, err := dir.Stat(".")
	if err != nil || !os.SameFile(st, pinned) || sameShareMount(tmp, dir) != nil {
		return ErrNotApplied
	}
	name := hash(strings.Join([]string{identity, version, releaseSHA, pluginSHA}, "\x00"))
	if create {
		f, err := dir.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err == nil {
			if err = f.Close(); err != nil {
				return ErrNotApplied
			}
		} else if !errors.Is(err, os.ErrExist) {
			return ErrNotApplied
		}
	}
	marker, err := dir.Lstat(name)
	if err != nil || !marker.Mode().IsRegular() || marker.Mode().Perm() != 0600 || marker.Size() != 0 {
		return ErrNotApplied
	}
	id := marker.Sys().(*syscall.Stat_t)
	if id.Uid != uint32(os.Geteuid()) || id.Nlink != 1 {
		return ErrNotApplied
	}
	latest, err := os.Lstat(n.path(filepath.Join("/tmp", publisherProofDirectory)))
	if err != nil || !os.SameFile(pinned, latest) {
		return ErrNotApplied
	}
	return nil
}

func (n NativeSoftware) rememberPublisherRelease(identity, version, releaseSHA, pluginSHA string) error {
	return n.publisherProof(identity, version, releaseSHA, pluginSHA, true)
}
func (n NativeSoftware) preparedPublisherIdentity(version, releaseSHA, pluginSHA string) (string, error) {
	identity, err := n.osPublisherIdentity()
	if err != nil {
		return "", ErrNotApplied
	}
	if err = n.publisherProof(identity, version, releaseSHA, pluginSHA, false); err != nil {
		return "", err
	}
	return identity, nil
}
