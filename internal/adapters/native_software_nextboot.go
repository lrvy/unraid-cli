package adapters

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/lrvy/unraid-cli/internal/catalog"
	"github.com/lrvy/unraid-cli/internal/disk"
)

const nextbootAction = "software.plugin.download"
const nextbootDir = installed + "-nextboot"

type NextbootPlugin struct {
	ID      string `json:"id"`
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
}

func (f FakeSoftware) NextbootPlugins(_ context.Context, id string) (List[NextbootPlugin], error) {
	defer f.locked("nextbootList")()
	out := List[NextbootPlugin]{Items: []NextbootPlugin{}}
	for _, k := range slices.Sorted(maps.Keys(f.Nextboot)) {
		if id == "" || id == k {
			out.Items = append(out.Items, f.Nextboot[k])
		}
	}
	return out, nil
}

func nextbootDirectory(path string) error {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	st, err := os.Lstat(path)
	if err != nil || resolved != path || !st.IsDir() {
		return errTarget
	}
	return nil
}

func nextbootManifest(path, id string) (NextbootPlugin, []byte, error) {
	var out NextbootPlugin
	if !inactivePluginID(id) {
		return out, nil, errTarget
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return out, nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() > maxManifest {
		return out, nil, errTarget
	}
	data, err := io.ReadAll(io.LimitReader(f, maxManifest+1))
	if err != nil || len(data) > maxManifest {
		return out, nil, errTarget
	}
	meta, err := parsePlugin(data)
	if err != nil || meta.Name != id {
		return out, nil, errTarget
	}
	return NextbootPlugin{id, meta.Version, disk.Hash(data)}, data, nil
}

func (n NativeSoftware) NextbootPlugins(_ context.Context, id string) (List[NextbootPlugin], error) {
	out := List[NextbootPlugin]{Items: []NextbootPlugin{}}
	if id != "" && !inactivePluginID(id) {
		return out, errTarget
	}
	dir := n.path(nextbootDir)
	if err := nextbootDirectory(dir); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return out, nil
		}
		return out, err
	}
	forID := func(name string) error {
		item, _, err := nextbootManifest(filepath.Join(dir, name+".plg"), name)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err == nil {
			out.Items = append(out.Items, item)
		}
		return err
	}
	if id != "" {
		err := forID(id)
		return out, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return out, err
	}
	for _, entry := range entries {
		name, ok := strings.CutSuffix(entry.Name(), ".plg")
		if ok && inactivePluginID(name) {
			if err = forID(name); err != nil {
				return out, err
			}
		}
	}
	return out, nil
}

// Use the manager's XML library, entity expansion, PHP version ordering and
// per-file install/Min/Max filters to predict the exact persistent payload.
// The helper receives only a private copy of the administrator-approved PLG.
const nextbootLayoutPHP = `
$p=simplexml_load_file($argv[1], null, LIBXML_NONET|LIBXML_NOCDATA);
if ($p===false || (string)$p['name']!==$argv[2] || (string)$p['version']!==$argv[3]) exit(1);
$os=$argv[4]; $installed=$argv[5]; $queued=$argv[6]; $running=$argv[7];
if(version_compare($os,$running,'<') || !version_compare($argv[3],$installed,'>') ||
   ($queued!=='' && version_compare($argv[3],$queued,'<'))) exit(1);
$compatible=static function($min,$max) use ($os) {
  return (!$min || version_compare($os,(string)$min,'>=')) && (!$max || version_compare($os,(string)$max,'<='));
};
if(!$compatible($p['min'],$p['max'] ?: $p['Unraid'])) exit(1);
$base='/boot/config/plugins/'; $prefix=$base.$argv[2].'/'; $files=[];
foreach($p->FILE as $f) {
  if(isset($f['Method']) && !in_array('install',explode(' ',(string)$f['Method']),true)) continue;
  if(!$compatible($f['Min'],$f['Max'])) continue;
  $name=(string)$f['Name'];
  if(!str_starts_with($name,$base)) continue;
  if(!str_starts_with($name,$prefix)) exit(1);
  $rel=substr($name,strlen($base));
  if(isset($files[$rel])) exit(1);
  $sha=(string)$f->SHA256; $md5=(string)$f->MD5;
  $entry=['sha256'=>$sha,'md5'=>$md5];
  if($f->LOCAL) {
    $local=(string)$f->LOCAL;
    if(!str_starts_with($local,$prefix)) exit(1);
    $entry['local']=substr($local,strlen($base));
  } elseif($f->INLINE) {
    $data=trim((string)$f->INLINE).PHP_EOL;
    if((string)$f['Type']==='base64') $data=base64_decode($data);
    if($data===false || $data==='') exit(1);
    $digest=hash('sha256',$data);
    if(($sha!=='' && $digest!==$sha) || ($md5!=='' && md5($data)!==$md5)) exit(1);
    $entry['sha256']=$digest;
  } elseif($f->URL) {
    if($sha==='' && $md5==='') exit(1);
    $entry['url']=(string)$f->URL;
  } else exit(1);
  $files[$rel]=$entry;
}
echo json_encode((object)$files,JSON_THROW_ON_ERROR); `

type nextbootInput struct {
	item                      NextbootPlugin
	current, approved, queued []byte
	target, generation        string
	payload                   map[string]string
	queuedPayload             map[string]string
	sources                   map[string]nextbootPayloadFile
}

func (n NativeSoftware) nextbootInputs(ctx context.Context, id, target string) (nextbootInput, error) {
	var v nextbootInput
	if !inactivePluginID(id) {
		return v, errTarget
	}
	_, b, err := n.manifest(id)
	if err != nil {
		return v, err
	}
	cur, err := n.registration(id)
	if err != nil {
		return v, err
	}
	old, err := parsePlugin(cur)
	if err != nil {
		return v, err
	}
	next, err := parsePlugin(b)
	if err != nil || !catalog.ValidPluginSourceURL(next.Source, id) || old.Source != next.Source {
		return v, errTarget
	}
	cached := n.path("/tmp/plugins/" + id + ".plg")
	if err = protectedPluginCache(cached); err != nil {
		return v, err
	}
	cache, err := regular(cached)
	if err != nil || !bytes.Equal(cache, b) {
		return v, errTarget
	}
	if _, err = os.Lstat(cached + ".invalid"); !errors.Is(err, os.ErrNotExist) {
		return v, errTarget
	}
	release, err := file(n.path("/etc/unraid-version"))
	running := parseINI(release)[""]["version"]
	if target == "" {
		target = running
	}
	if err != nil || !osReleaseNumber.MatchString(running) || !osReleaseNumber.MatchString(target) {
		return v, errTarget
	}
	queue := n.path(nextbootDir)
	if err = nextbootDirectory(filepath.Dir(queue)); err != nil {
		return v, err
	}
	if err = nextbootDirectory(queue); err != nil && !errors.Is(err, os.ErrNotExist) {
		return v, err
	}
	prev, queued, err := nextbootManifest(filepath.Join(queue, id+".plg"), id)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return v, err
	}
	if len(queued) > 0 {
		meta, e := parsePlugin(queued)
		if e != nil || meta.Source != next.Source || prev.Version == next.Version && !bytes.Equal(queued, b) {
			return v, errTarget
		}
	}
	temp, err := os.MkdirTemp("", "unraid-nextboot-plan-*")
	if err != nil {
		return v, err
	}
	defer os.RemoveAll(temp)
	p := filepath.Join(temp, id+".plg")
	if err = os.WriteFile(p, b, 0600); err != nil {
		return v, err
	}
	raw, err := n.Tool.run(ctx, osPHP, "-r", nextbootLayoutPHP, "--", p, id, next.Version, target, old.Version, prev.Version, running)
	var sources map[string]nextbootPayloadFile
	if err != nil || json.Unmarshal([]byte(raw), &sources) != nil || sources == nil {
		return v, errTarget
	}
	payload, err := n.bindNextbootPayload(ctx, id, sources)
	if err != nil {
		return v, err
	}
	v = nextbootInput{item: NextbootPlugin{id, next.Version, disk.Hash(b)}, current: cur, approved: b, queued: queued, target: target, payload: payload, sources: sources, queuedPayload: make(map[string]string)}
	// Reject collisions with another queued file before invoking the manager.
	// Identical payloads may already exist after a prior staging attempt.
	gen := []string{target, running, v.item.SHA256, disk.Hash(cur), disk.Hash(queued)}
	for _, rel := range slices.Sorted(maps.Keys(payload)) {
		if err = nextbootDestination(n.path(installed), rel); err != nil {
			return v, err
		}
		if err = nextbootDestination(queue, rel); err != nil {
			return v, err
		}
		d, err := nextbootFileDigest(filepath.Join(queue, rel))
		if err != nil && !errors.Is(err, os.ErrNotExist) || err == nil && d != payload[rel] && (len(queued) == 0 || prev.Version == next.Version) {
			return v, errTarget
		}
		v.queuedPayload[rel] = d
		gen = append(gen, rel, payload[rel], d)
	}
	v.generation = hash(strings.Join(gen, "\x00"))
	return v, nil
}

// rc.local merges staged dependency trees into the persistent plugin
// directory. Existing symlinks, special files and hardlinked destinations
// cannot be treated as files owned exclusively by this plugin.
func nextbootDestination(root, rel string) error {
	p := root
	parts := strings.Split(rel, "/")
	for i, part := range parts {
		p = filepath.Join(p, part)
		st, err := os.Lstat(p)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if i+1 == len(parts) {
			if !st.Mode().IsRegular() || st.Sys().(*syscall.Stat_t).Nlink != 1 {
				return errTarget
			}
		} else if !st.IsDir() {
			return errTarget
		}
	}
	return nil
}

func nextbootFileDigest(p string) (string, error) {
	f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Sys().(*syscall.Stat_t).Nlink != 1 {
		return "", errTarget
	}
	h := sha256.New()
	if _, err = io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

const nextbootRun = `set -eu
/sbin/mount --bind "$1/cache" /tmp/plugins
/sbin/mount -o remount,bind,ro /tmp/plugins
/sbin/mount --bind "$1/config" /boot/config
exec /usr/local/emhttp/plugins/dynamix.plugin.manager/scripts/plugin download "$2" "$3"`

func (n NativeSoftware) StageNextboot(ctx context.Context, id, target, expected string) (Reference, error) {
	if err := authorize(ctx, nextbootAction, "plugin:"+id); err != nil {
		return Reference{}, err
	}
	stageBase := n.path("/boot/config")
	if nextbootDirectory(stageBase) != nil {
		return Reference{}, ErrNotApplied
	}
	parent, err := os.Open(stageBase)
	if err != nil {
		return Reference{}, ErrNotApplied
	}
	defer parent.Close()
	if err = syscall.Flock(int(parent.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return Reference{}, ErrNotApplied
	}
	defer syscall.Flock(int(parent.Fd()), syscall.LOCK_UN)
	v, err := n.nextbootInputs(ctx, id, target)
	if err != nil || expected == "" || expected != v.generation {
		return Reference{}, ErrNotApplied
	}
	stage, err := os.MkdirTemp(stageBase, ".unraid-cli-nextboot-")
	if err != nil {
		return Reference{}, ErrNotApplied
	}
	retainStage := false
	defer func() {
		if !retainStage {
			_ = os.RemoveAll(stage)
		}
	}()
	out := filepath.Join(stage, "config", "plugins-nextboot")
	cache := filepath.Join(stage, "cache")
	active := filepath.Join(stage, "config", "plugins")
	for _, d := range []string{cache, active, out} {
		if err = os.MkdirAll(d, 0700); err != nil {
			return Reference{}, ErrNotApplied
		}
	}
	filename := id + ".plg"
	if os.WriteFile(filepath.Join(cache, filename), v.approved, 0600) != nil ||
		os.WriteFile(filepath.Join(active, filename), v.current, 0600) != nil {
		return Reference{}, ErrNotApplied
	}
	if err = n.stageNextbootInputs(ctx, active, out, v); err != nil {
		return Reference{}, ErrNotApplied
	}
	if err = n.runSoftwareChange(ctx, "/usr/bin/unshare", "--mount", "--propagation", "private", "--", "/bin/sh", "-c", nextbootRun, "unraid-nextboot", stage, filename, v.target); err != nil {
		return Reference{}, ErrNotApplied
	}
	actual, err := regular(filepath.Join(out, filename))
	if err != nil || !bytes.Equal(actual, v.approved) {
		return Reference{}, ErrNotApplied
	}
	matched := map[string]bool{}
	err = filepath.WalkDir(out, func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == out || e.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(out, path)
		if err != nil {
			return err
		}
		if rel == filename {
			return nil
		}
		want, ok := v.payload[rel]
		if !ok {
			return errTarget
		}
		got, err := nextbootFileDigest(path)
		if err != nil || want != got {
			return errTarget
		}
		matched[rel] = true
		return nil
	})
	if err != nil || len(matched) != len(v.payload) {
		return Reference{}, ErrNotApplied
	}
	latest, err := n.nextbootInputs(ctx, id, target)
	if err != nil || latest.generation != v.generation {
		return Reference{}, ErrNotApplied
	}
	dir := n.path(nextbootDir)
	retainStage, err = publishNextbootGeneration(stage, out, dir, v, disk.Exchange)
	if err != nil {
		return Reference{}, err
	}
	item, data, err := nextbootManifest(filepath.Join(dir, filename), id)
	if err != nil || !bytes.Equal(data, v.approved) {
		return Reference{}, errTarget
	}
	registered, err := n.registration(id)
	if err != nil || !bytes.Equal(registered, v.current) {
		return Reference{}, errTarget
	}
	return nextbootProof(item, v.target, v.payload), nil
}

// Keep the manifest digest independently recognizable and bind the receipt to
// the exact OS selection and verified dependency layout.
func nextbootProof(item NextbootPlugin, target string, payload map[string]string) Reference {
	h := sha256.New()
	for _, rel := range slices.Sorted(maps.Keys(payload)) {
		io.WriteString(h, rel+"\x00"+payload[rel]+"\x00")
	}
	return Reference{Ref: "nextboot:" + item.ID + ":" + item.Version + ":" + item.SHA256,
		Values: map[string]string{"target_version": target, "payload_count": strconv.Itoa(len(payload)), "payload_sha256": hex.EncodeToString(h.Sum(nil))}}
}
