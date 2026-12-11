package adapters

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/lrvy/unraid-cli/internal/disk"
)

const (
	localLanguageAdd    = "software.language.local.add"
	localLanguageRemove = "software.language.local.remove"
)

// Supply the same POST fields as Language.page. The stock handler writes the
// XML as a regular file in /var/log/plugins instead of installing on flash.
const developerLanguagePHP = `
$docroot=$_SERVER["DOCUMENT_ROOT"]="/usr/local/emhttp";
$_SERVER["HTTP_HOST"]=gethostname();
$_POST=["cmd"=>$argv[1],"filename"=>$argv[2]];
if ($argv[1]==="add") {
  $z=file_get_contents($argv[4]); if ($z===false || hash("sha256",$z)!==$argv[5]) exit(1);
  $_POST["name"]=rawurlencode($argv[3]); $_POST["filedata"]=base64_encode($z);
} elseif ($argv[1]!=="rm") exit(1);
umask(0022);
require $docroot."/webGui/include/FileUpload.php";`

type localLanguage struct {
	locale, label, approvedPath, zipHash, generation string
	current, uploaded                                map[string]string
}

func protectedLanguageDir(path string) error {
	actual, e := filepath.EvalSymlinks(path)
	if e != nil || actual != path {
		return errTarget
	}
	st, e := os.Stat(path)
	if e != nil || !st.IsDir() || st.Mode().Perm()&0022 != 0 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return errTarget
	}
	return nil
}

func localLanguageFile(path string, max int64) ([]byte, error) {
	st, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	stat := st.Sys().(*syscall.Stat_t)
	if !st.Mode().IsRegular() || st.Size() > max || stat.Uid != uint32(os.Geteuid()) || stat.Nlink != 1 || st.Mode().Perm()&0022 != 0 {
		return nil, errTarget
	}
	return regular(path)
}

func (n NativeSoftware) languageGUIPath(relative string) (string, error) {
	path := n.path("/usr/local/emhttp/webGui/" + relative)
	actual, err := filepath.EvalSymlinks(path)
	if err != nil || actual != path && actual != n.path("/usr/local/emhttp/plugins/dynamix/"+relative) {
		return "", errTarget
	}
	return actual, nil
}

func (n NativeSoftware) localLanguageLabel(locale string) (string, error) {
	keys, e := n.languageGUIPath("include/languages.key")
	if e != nil {
		return "", e
	}
	b, e := regular(keys)
	if e != nil {
		return "", e
	}
	label := parseINI(string(b))[""][locale]
	home, name, ok := strings.Cut(label, " (")
	if !ok || home == "" || !strings.HasSuffix(name, ")") || len(name) < 2 {
		return "", errTarget
	}
	return label, nil
}

func localPackDocument(doc []byte, id, label string) (string, error) {
	m, e := readLanguageMetadata(doc, id)
	if e != nil || m.LanguageURL != "" || m.TemplateURL != registered+"/"+id+".xml" {
		return "", errTarget
	}
	if _, e = time.Parse("2006.01.02", m.Version); e != nil {
		return "", errTarget
	}
	var reg struct {
		XMLName                               xml.Name `xml:"Language"`
		Language, LanguageLocal, Author, Name []string
	}
	local, english, _ := strings.Cut(label, " (")
	english = strings.TrimSuffix(english, ")")
	if xml.Unmarshal(doc, &reg) != nil || len(reg.Language) != 1 || reg.Language[0] != english || len(reg.LanguageLocal) != 1 || reg.LanguageLocal[0] != local ||
		len(reg.Name) != 1 || reg.Name[0] != english+" translation" || len(reg.Author) != 1 || reg.Author[0] == "" {
		return "", errTarget
	}
	return reg.Author[0], nil
}

// The developer form overwrites selected translations, keeps older .txt/.json
// files, and unlinks .dot caches. Refuse unrelated or linked filesystem entries
// before allowing the handler to write or recursively remove the directory.
func localLanguagePayloads(dir string) (map[string]string, error) {
	if err := protectedLanguageDir(dir); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) > 4096 {
		return nil, errTarget
	}
	files := make(map[string]string, len(entries))
	total := 0
	for _, entry := range entries {
		name := entry.Name()
		if !safe(name) || name != strings.ToLower(name) {
			return nil, errTarget
		}
		switch filepath.Ext(name) {
		case ".txt", ".json", ".dot":
		default:
			return nil, errTarget
		}
		b, e := localLanguageFile(filepath.Join(dir, name), 8<<20)
		if e != nil {
			return nil, e
		}
		total += len(b)
		if total > 64<<20 {
			return nil, errTarget
		}
		files[name] = disk.Hash(b)
	}
	return files, nil
}

func absentLanguagePath(path string) bool {
	_, err := os.Lstat(path)
	return errors.Is(err, os.ErrNotExist)
}

func (n NativeSoftware) localLanguageState(ctx context.Context, action, id string) (v localLanguage, err error) {
	if !languageID.MatchString(id) || id == "lang-en_US" || action != localLanguageAdd && action != localLanguageRemove {
		return v, errTarget
	}
	v.locale = strings.TrimPrefix(id, "lang-")
	v.label, err = n.localLanguageLabel(v.locale)
	if err != nil {
		return v, err
	}
	if err = n.inactiveLanguage(ctx, v.locale); err != nil {
		return v, err
	}
	var archive []byte
	v.approvedPath, archive, err = n.approved(id + ".zip")
	if err != nil || filepath.Base(v.approvedPath) != id+".zip" || len(archive) > 64<<20 {
		return v, errTarget
	}
	v.zipHash = disk.Hash(archive)
	v.uploaded, err = languageFiles(archive)
	if err != nil {
		return v, err
	}
	js, err := n.languageGUIPath("javascript")
	if err != nil {
		return v, err
	}
	for _, dir := range []string{js, n.path(languagesDir), n.path(registered), n.path("/tmp/plugins")} {
		if err = protectedLanguageDir(dir); err != nil {
			return v, err
		}
	}
	for _, p := range []string{installed + "/" + id + ".xml", installed + "/dynamix/" + id + ".zip", "/tmp/plugins/" + id + ".xml", "/tmp/" + id + ".zip"} {
		if !absentLanguagePath(n.path(p)) {
			return v, errTarget
		}
	}
	// Do not traverse a substituted persistent directory even when the selected
	// leaf is absent. A native rm would also unlink these paths.
	for _, p := range []string{installed, installed + "/dynamix"} {
		path := n.path(p)
		if actual, e := filepath.EvalSymlinks(path); e != nil || actual != path {
			return v, errTarget
		}
	}
	reg := n.path(registered + "/" + id + ".xml")
	dir := n.path(languagesDir + "/" + v.locale)
	jsCache := filepath.Join(js, "translate."+v.locale+".js")
	regHash, cacheHash := "absent", "absent"
	if absentLanguagePath(reg) {
		if action == localLanguageRemove || !absentLanguagePath(dir) || !absentLanguagePath(jsCache) {
			return v, errTarget
		}
		v.current = map[string]string{}
	} else {
		doc, e := localLanguageFile(reg, maxManifest)
		if e != nil {
			return v, e
		}
		if _, e = localPackDocument(doc, id, v.label); e != nil {
			return v, e
		}
		regHash = disk.Hash(doc)
		v.current, err = localLanguagePayloads(dir)
		if err != nil {
			return v, err
		}
		if !absentLanguagePath(jsCache) {
			b, e := localLanguageFile(jsCache, 8<<20)
			if e != nil {
				return v, e
			}
			cacheHash = disk.Hash(b)
		}
		if action == localLanguageRemove {
			for name, digest := range v.uploaded {
				if v.current[name] != digest {
					return v, errTarget
				}
			}
		}
	}
	snapshot, _ := json.Marshal(v.current)
	v.generation = hash(strings.Join([]string{action, id, v.label, v.zipHash, regHash, cacheHash, string(snapshot)}, "\x00"))
	return v, nil
}

func (n NativeSoftware) changeLocalLanguage(ctx context.Context, action, id string) (Reference, error) {
	v, err := n.localLanguageState(ctx, action, id)
	if err != nil {
		return Reference{}, ErrNotApplied
	}
	if action == localLanguageRemove {
		if err = n.runSoftwareChange(ctx, osPHP, "-d", "short_open_tag=1", "-r", developerLanguagePHP, "--", "rm", v.locale); err != nil {
			return Reference{}, err
		}
		for _, p := range n.languageRemovalPaths(id) {
			if !absentLanguagePath(p) {
				return Reference{}, errTarget
			}
		}
		return Reference{Ref: "removed:" + id + ":" + v.generation}, nil
	}
	// The stock PHP handler uses a fixed name in sticky /tmp. Reserve it
	// exclusively; preserve any prior or independently replaced file.
	tmp := n.path("/tmp/" + id + ".zip")
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return Reference{}, ErrNotApplied
	}
	info, err := f.Stat()
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return Reference{}, err
	}
	defer func() {
		if st, e := os.Lstat(tmp); e == nil && os.SameFile(st, info) {
			_ = os.Remove(tmp)
		}
	}()
	if err = n.runSoftwareChange(ctx, osPHP, "-d", "short_open_tag=1", "-r", developerLanguagePHP, "--", "add", v.locale, v.label, v.approvedPath, v.zipHash); err != nil {
		return Reference{}, err
	}
	for _, p := range []string{tmp, n.path(installed + "/" + id + ".xml"), n.path(installed + "/dynamix/" + id + ".zip"), n.path("/tmp/plugins/" + id + ".xml"), n.path("/usr/local/emhttp/webGui/javascript/translate." + v.locale + ".js")} {
		if !absentLanguagePath(p) {
			return Reference{}, errTarget
		}
	}
	doc, err := localLanguageFile(n.path(registered+"/"+id+".xml"), maxManifest)
	if err != nil {
		return Reference{}, err
	}
	author, err := localPackDocument(doc, id, v.label)
	host, e := os.Hostname()
	if err != nil || e != nil || author != host {
		return Reference{}, errTarget
	}
	files, err := localLanguagePayloads(n.path(languagesDir + "/" + v.locale))
	if err != nil {
		return Reference{}, err
	}
	maps.DeleteFunc(v.current, func(name, digest string) bool { return filepath.Ext(name) == ".dot" })
	maps.Copy(v.current, v.uploaded)
	if !maps.Equal(files, v.current) {
		return Reference{}, errTarget
	}
	return Reference{Ref: id + ":" + disk.Hash(doc) + ":" + v.zipHash}, nil
}
