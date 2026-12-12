package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"

	"github.com/lrvy/unraid-cli/internal/catalog"
)

const ignoredPHP = "/usr/local/emhttp/plugins/dynamix.plugin.manager/include/UnraidCheck.php"

func ignoredList(doc ignoredDocument, target string) (List[string], error) {
	out := List[string]{Items: []string{}}
	if target != "" && !ignoredVersionSyntax.MatchString(target) {
		return out, errTarget
	}
	for _, v := range doc.versions {
		if target == "" || v == target {
			out.Items = append(out.Items, v)
		}
	}
	return out, nil
}

func (n NativeSoftware) IgnoredReleases(_ context.Context, target string) (List[string], error) {
	f, err := n.readIgnoredFile()
	if err != nil {
		return List[string]{}, err
	}
	doc, err := parseIgnoredDocument(f.raw, f.present)
	if err != nil {
		return List[string]{}, err
	}
	return ignoredList(doc, target)
}

func ignoredGrant(ctx context.Context, action string, versions []string) error {
	if len(versions) == 0 {
		if action != catalog.IgnoredReleaseClear {
			return errTarget
		}
		return authorize(ctx, action, "host")
	}
	keys := make([]string, 0, len(versions))
	for _, v := range versions {
		if !ignoredVersionSyntax.MatchString(v) {
			return errTarget
		}
		keys = append(keys, "release:"+v)
	}
	return authorize(ctx, action, keys...)
}

func (n NativeSoftware) IgnoredVersion(ctx context.Context, action string, versions []string) (string, error) {
	if err := ignoredGrant(ctx, action, versions); err != nil {
		return "", err
	}
	f, err := n.readIgnoredFile()
	if err != nil {
		return "", err
	}
	doc, err := parseIgnoredDocument(f.raw, f.present)
	if err != nil {
		return "", err
	}
	if _, _, err = doc.change(action, versions, f.raw); err != nil {
		return "", err
	}
	return f.generation, nil
}

const ignoredStageShell = `set -eu
/sbin/mount --bind "$1" /tmp
exec /usr/bin/php -d short_open_tag=1 -r "$2" -- "$3" "$4"`
const ignoredStagePHP = `
$_SERVER['DOCUMENT_ROOT']='/usr/local/emhttp';
$_SERVER['REQUEST_METHOD']='POST';
$_POST=['action'=>$argv[1],'version'=>$argv[2]];
http_response_code(200); ob_start();
require '/usr/local/emhttp/plugins/dynamix.plugin.manager/include/UnraidCheck.php';
ob_end_clean();
if (http_response_code()!==200) exit(1);`

// Stage the stock PHP action on a private /tmp mount. Its clear operation
// deletes the whole file. Apply its resulting selected values to the original
// bytes with a generation check so other JSON properties remain intact.
func (n NativeSoftware) stageIgnored(ctx context.Context, action string, versions []string, f softwareCacheSnapshot, after []byte, remove bool) error {
	dir, err := os.MkdirTemp("", "unraid-cli-ignored-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	sub := filepath.Join(dir, "unraidcheck")
	if err = os.Mkdir(sub, 0700); err != nil {
		return err
	}
	file := filepath.Join(sub, "ignored.json")
	if f.present {
		if err = os.WriteFile(file, f.raw, 0600); err != nil {
			return err
		}
	}
	var method, version string
	switch action {
	case catalog.IgnoredReleaseAdd:
		method = "ignoreVersion"
		version = versions[0]
	case catalog.IgnoredReleaseRemove:
		method = "removeIgnoredVersion"
		version = versions[0]
	case catalog.IgnoredReleaseClear:
		method = "removeAllIgnored"
	default:
		return errTarget
	}
	if err = n.runSoftwareChange(ctx, "/usr/bin/unshare", "--mount", "--propagation", "private", "--", "/bin/sh", "-c", ignoredStageShell, "unraid-ignored", dir, ignoredStagePHP, method, version); err != nil {
		return err
	}
	if action == catalog.IgnoredReleaseClear {
		if _, e := os.Lstat(file); !errors.Is(e, os.ErrNotExist) {
			return errTarget
		}
		return nil
	}
	raw, err := regular(file)
	if err != nil {
		return err
	}
	native, err := parseIgnoredDocument(raw, true)
	if err != nil {
		return err
	}
	want, err := parseIgnoredDocument(after, !remove)
	if err != nil || !slices.Equal(native.versions, want.versions) {
		return errTarget
	}
	return nil
}

func ignoredReceipt(action string, versions []string) Reference {
	data, _ := json.Marshal(versions)
	return Reference{Ref: action + ":" + hash(string(data))}
}

func (n NativeSoftware) ChangeIgnored(ctx context.Context, action string, versions []string, expected string) (Reference, error) {
	if err := ignoredGrant(ctx, action, versions); err != nil {
		return Reference{}, err
	}
	f, err := n.readIgnoredFile()
	if err != nil || expected == "" || f.generation != expected {
		return Reference{}, ErrNotApplied
	}
	doc, err := parseIgnoredDocument(f.raw, f.present)
	if err != nil {
		return Reference{}, ErrNotApplied
	}
	after, remove, err := doc.change(action, versions, f.raw)
	if err != nil {
		return Reference{}, ErrNotApplied
	}
	if err = n.stageIgnored(ctx, action, versions, f, after, remove); err != nil {
		return Reference{}, ErrNotApplied
	}
	if err = n.commitIgnoredFile(f, after, remove); err != nil {
		return Reference{}, err
	}
	now, err := n.readIgnoredFile()
	if err != nil || now.present == remove || !bytes.Equal(now.raw, after) {
		return Reference{}, errTarget
	}
	return ignoredReceipt(action, versions), nil
}
