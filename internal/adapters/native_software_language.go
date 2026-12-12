package adapters

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/lrvy/unraid-cli/internal/disk"
)

const languageManager = "/usr/local/emhttp/plugins/dynamix.plugin.manager/scripts/language"

func (n NativeSoftware) languageInputs(id string) (manifest, archive []byte, err error) {
	if !languageID.MatchString(id) || id == "lang-en_US" {
		return nil, nil, errTarget
	}
	p, manifest, err := n.approved(id)
	if err != nil || filepath.Base(p) != id+".xml" {
		return nil, nil, errTarget
	}
	if _, err = readLanguageMetadata(manifest, id); err != nil {
		return nil, nil, errTarget
	}
	_, archive, err = n.approved(id + ".zip")
	return manifest, archive, err
}
func (n NativeSoftware) languageVersion(id string) (string, error) {
	b, z, e := n.languageInputs(id)
	if e != nil {
		return "", e
	}
	// The stock installer clears translations and unlinks any registration.
	// Never turn a local developer pack or an unregistered directory into a
	// persistent registration via an ordinary approved-pack install.
	pack, err := n.installedLanguage(id)
	if err == nil {
		current, e := regular(n.path(installed + "/" + id + ".xml"))
		if pack.Source != "registered" || e != nil || !bytes.Equal(b, current) {
			return "", errTarget
		}
		cached, e := regular(n.path(installed + "/dynamix/" + id + ".zip"))
		if e != nil || !bytes.Equal(z, cached) {
			return "", errTarget
		}
		files, e := languageFiles(z)
		if e != nil || n.ownedLanguageFiles(pack, files) != nil {
			return "", errTarget
		}
		return hash("registered:" + disk.Hash(b) + ":" + disk.Hash(z)), nil
	}
	for _, path := range []string{
		languagesDir + "/" + strings.TrimPrefix(id, "lang-"), registered + "/" + id + ".xml",
		installed + "/" + id + ".xml",
	} {
		if _, e := os.Lstat(n.path(path)); !errors.Is(e, os.ErrNotExist) {
			return "", errTarget
		}
	}
	cache := n.path(installed + "/dynamix/" + id + ".zip")
	state := "absent"
	if _, err = os.Lstat(cache); err == nil {
		cached, e := regular(cache)
		if e != nil || !bytes.Equal(cached, z) {
			return "", errTarget
		}
		state = "cached"
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	return hash(state + ":" + disk.Hash(b) + ":" + disk.Hash(z)), nil
}

func (n NativeSoftware) installLanguage(ctx context.Context, id string) (Reference, error) {
	b, z, e := n.languageInputs(id)
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	files, e := languageFiles(z)
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	// The native installer preferentially consumes this persistent ZIP. Create
	// the cache exclusively and verify its bytes before invoking the manager.
	cache := n.path(installed + "/dynamix/" + id + ".zip")
	if _, e = os.Lstat(cache); errors.Is(e, os.ErrNotExist) {
		if e = publishSoftwareFile(cache, z); e != nil {
			return Reference{}, e
		}
	}
	cacheBytes, e := regular(cache)
	if e != nil || !bytes.Equal(cacheBytes, z) {
		return Reference{}, errTarget
	}
	if e = n.stageManifest(ctx, id+".xml", b, languageManager); e != nil {
		return Reference{}, e
	}
	reg := n.path(installed + "/" + id + ".xml")
	to, e := os.Readlink(n.path(registered + "/" + id + ".xml"))
	if e != nil || to != reg {
		return Reference{}, errTarget
	}
	actual, e := regular(reg)
	if e != nil || !bytes.Equal(b, actual) {
		return Reference{}, errTarget
	}
	finalArchive, e := regular(cache)
	if e != nil || !bytes.Equal(finalArchive, z) {
		return Reference{}, errTarget
	}
	for file, digest := range files {
		payload, e := regular(n.path("/usr/local/emhttp/languages/" + strings.TrimPrefix(id, "lang-") + "/" + file))
		if e != nil || disk.Hash(payload) != digest {
			return Reference{}, errTarget
		}
	}
	return Reference{Ref: id + ":" + disk.Hash(b) + ":" + disk.Hash(z)}, nil
}

func languageFiles(z []byte) (map[string]string, error) {
	zr, e := zip.NewReader(bytes.NewReader(z), int64(len(z)))
	if e != nil {
		return nil, ErrNotApplied
	}
	files := map[string]string{}
	total := int64(0)
	if len(zr.File) > 4096 {
		return nil, ErrNotApplied
	}
	for _, f := range zr.File {
		// The stock PHP manager inflates every non-directory entry before
		// filtering its suffix. Enforce the bounds for those entries as well.
		if f.UncompressedSize64 > 8<<20 {
			return nil, ErrNotApplied
		}
		total += int64(f.UncompressedSize64)
		if total > 64<<20 {
			return nil, ErrNotApplied
		}
		if f.FileInfo().IsDir() {
			continue
		}
		base := strings.ToLower(filepath.Base(f.Name))
		switch filepath.Ext(base) {
		case ".txt", ".json", ".dot":
		default:
			continue
		}
		if len(files) >= 2048 || !safe(base) {
			return nil, ErrNotApplied
		}
		r, e := f.Open()
		if e != nil {
			return nil, ErrNotApplied
		}
		data, e := io.ReadAll(io.LimitReader(r, 8<<20+1))
		r.Close()
		if e != nil || len(data) > 8<<20 {
			return nil, ErrNotApplied
		}
		files[base] = disk.Hash(data)
	}
	if len(files) == 0 {
		return nil, ErrNotApplied
	}
	return files, nil
}
