package adapters

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/lrvy/unraid-cli/internal/disk"
)

const pluginArchiveRemover = "/usr/local/emhttp/plugins/dynamix.plugin.manager/scripts/plugin_rm"

type InactivePlugin struct {
	ID     string `json:"id"`
	State  string `json:"state"`
	SHA256 string `json:"sha256"`
}

func inactivePluginID(id string) bool {
	return pluginID.MatchString(id) && !strings.HasPrefix(strings.ToLower(id), "unraidserver")
}

func (n NativeSoftware) pluginArchiveDir(state string) (string, error) {
	if state != "error" && state != "stale" {
		return "", errTarget
	}
	dir := n.path(installed + "-" + state)
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err
	}
	if resolved != dir {
		return "", errTarget
	}
	return dir, nil
}

func inactivePluginDigest(path string) (string, error) {
	if err := protectedPluginCache(path); err != nil {
		return "", err
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() > maxManifest {
		return "", errTarget
	}
	b, err := io.ReadAll(io.LimitReader(f, maxManifest+1))
	if err != nil || len(b) > maxManifest {
		return "", errTarget
	}
	return disk.Hash(b), nil
}

func (n NativeSoftware) InactivePlugins(_ context.Context, id, state string) (List[InactivePlugin], error) {
	out := List[InactivePlugin]{Items: []InactivePlugin{}}
	if id != "" && !inactivePluginID(id) {
		return out, errTarget
	}
	dir, err := n.pluginArchiveDir(state)
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return out, err
	}
	for _, entry := range entries {
		name, ok := strings.CutSuffix(entry.Name(), ".plg")
		if !ok || !entry.Type().IsRegular() || !inactivePluginID(name) || (id != "" && id != name) {
			continue
		}
		digest, err := inactivePluginDigest(filepath.Join(dir, entry.Name()))
		if err != nil {
			return out, err
		}
		out.Items = append(out.Items, InactivePlugin{name, state, digest})
	}
	return out, nil
}

func (n NativeSoftware) inactiveRegistrationAbsent(id string) error {
	paths := []string{installed + "/" + id + ".plg", registered + "/" + id + ".plg", "/usr/local/emhttp/plugins/" + id}
	for _, path := range paths {
		if _, err := os.Lstat(n.path(path)); !errors.Is(err, os.ErrNotExist) {
			return errTarget
		}
	}
	return nil
}

func (n NativeSoftware) InactiveVersion(_ context.Context, id, state, digest string) (string, error) {
	if !inactivePluginID(id) || n.inactiveRegistrationAbsent(id) != nil {
		return "", errTarget
	}
	approved, manifest, err := n.approved(id)
	if err != nil || filepath.Base(approved) != id+".plg" || disk.Hash(manifest) != digest {
		return "", errTarget
	}
	dir, err := n.pluginArchiveDir(state)
	if err != nil {
		return "", err
	}
	actual, err := inactivePluginDigest(filepath.Join(dir, id+".plg"))
	if err != nil || actual != digest {
		return "", errTarget
	}
	return hash(state + ":" + id + ":" + digest), nil
}

func (n NativeSoftware) DeleteInactive(ctx context.Context, id, state, digest string) (Reference, error) {
	if err := authorize(ctx, "software.plugin.inactive.delete", "plugin:"+id); err != nil {
		return Reference{}, err
	}
	if _, err := n.InactiveVersion(ctx, id, state, digest); err != nil {
		return Reference{}, ErrNotApplied
	}
	dir, err := n.pluginArchiveDir(state)
	if err != nil {
		return Reference{}, ErrNotApplied
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return Reference{}, ErrNotApplied
	}
	defer root.Close()
	// Take the selected file out of the WebGUI's namespace, then verify its
	// bytes again. The manager never receives the name of a replacement.
	source := fileEndpoint{root, id + ".plg"}
	// The deterministic recovery name retains the original ID and digest
	// across process interruption. An unresolved stage cannot be replaced.
	staged := fileEndpoint{root, ".unraid-cli-delete-" + id + "." + digest + ".pending"}
	if err = renameShareFile(source, staged, true); err != nil {
		return Reference{}, ErrNotApplied
	}
	path := filepath.Join(dir, staged.name)
	if got, e := inactivePluginDigest(path); e != nil || got != digest || n.inactiveRegistrationAbsent(id) != nil {
		if err = renameShareFile(staged, source, true); err != nil {
			return Reference{}, err
		}
		return Reference{}, ErrNotApplied
	}
	if err = n.runSoftwareChange(ctx, pluginArchiveRemover, path); err != nil {
		// Restore only into a vacant name. A new archive at the old path
		// belongs to the other writer and must survive this failed operation.
		return Reference{}, errors.Join(err, renameShareFile(staged, source, true))
	}
	if _, err = root.Lstat(staged.name); !errors.Is(err, os.ErrNotExist) {
		return Reference{}, errors.Join(errTarget, renameShareFile(staged, source, true))
	}
	if _, err = root.Lstat(source.name); !errors.Is(err, os.ErrNotExist) {
		return Reference{}, errTarget
	}
	return Reference{Ref: "removed:" + state + ":" + id + ":" + digest}, nil
}
