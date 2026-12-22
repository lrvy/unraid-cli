package adapters

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/lrvy/unraid-cli/internal/catalog"
	"github.com/lrvy/unraid-cli/internal/disk"
)

const caRefresh = `$_SERVER["DOCUMENT_ROOT"]="/usr/local/emhttp"; $_POST["action"]="force_update"; require "/usr/local/emhttp/plugins/community.applications/include/exec.php";`

const caCache = "/tmp/community.applications/tempFiles/templates_new.json"

// Community Applications helpers.php writeJsonFile uses either PHP serialized
// arrays or JSON at this path. Decode data only, project public fields, and
// filter before returning from PHP to keep memory and stdout bounded.
const caQuery = `
$d=file_get_contents($argv[1]); if ($d===false || strlen($d)>134217728) exit(2);
$a=json_decode($d,true); if (!is_array($a)) $a=@unserialize($d,["allowed_classes"=>false,"max_depth"=>64]);
if (!is_array($a)) exit(2);
$out=[];
foreach ($a as $r) {
 if (!is_array($r) || empty($r["Name"]) || !empty($r["Blacklist"]) || !empty($r["UninstallOnly"]) || isset($r["Compatible"]) && !$r["Compatible"]) continue;
 $kind=!empty($r["PluginURL"])?"plugin":(!empty($r["LanguageURL"])?"language":"container");
 $source=$kind==="plugin"?(string)$r["PluginURL"]:($kind==="language"?(string)$r["LanguageURL"]:""); $name=(string)$r["Name"];
 $repo=(string)($r["Repository"]??""); $author=(string)($r["RepoName"]??"");
 if (!$repo && !$source) continue;
 $identity=[$kind,$name,$repo,$source,$author];
 if($kind==="language") {
   $language_pack=(string)($r["LanguagePack"]??""); $template_url=(string)($r["TemplateURL"]??"");
   $identity[]=$language_pack; $identity[]=$template_url;
 }
 $id=hash("sha256",json_encode($identity,JSON_UNESCAPED_SLASHES));
 if ($argv[2]!=="" && $id!==$argv[2]) continue;
 if ($argv[3]!=="" && stripos($name." ".$author." ".$repo,$argv[3])===false) continue;
 $app=compact("id","kind","name","repo","source","author");
 if($kind==="language") $app+=compact("language_pack","template_url");
 $out[]=$app; if(count($out)>=100) break;
}
echo json_encode($out,JSON_THROW_ON_ERROR);`

type CommunityApp struct {
	LanguagePack string `json:"language_pack,omitempty"`
	TemplateURL  string `json:"template_url,omitempty"`
	ID           string `json:"id"`
	Kind         string `json:"kind"`
	Name         string `json:"name"`
	Repository   string `json:"repo"`
	Source       string `json:"source"`
	Author       string `json:"author"`
}

func (n NativeSoftware) CommunitySearch(ctx context.Context, id, term string) (List[CommunityApp], error) {
	if _, e := n.registration("community.applications"); e != nil {
		return List[CommunityApp]{}, e
	}
	cache := n.path(caCache)
	st, e := os.Lstat(cache)
	if errors.Is(e, os.ErrNotExist) {
		if e = n.runSoftwareChange(ctx, osPHP, "-d", "short_open_tag=1", "-r", caRefresh); e != nil {
			return List[CommunityApp]{}, e
		}
		st, e = os.Lstat(cache)
	}
	resolved, resolveErr := filepath.EvalSymlinks(cache)
	if e != nil || resolveErr != nil || resolved != cache || !st.Mode().IsRegular() || st.Size() > 128<<20 {
		return List[CommunityApp]{}, errTarget
	}
	row, e := n.Tool.run(ctx, osPHP, "-d", "memory_limit=512M", "-r", caQuery, "--", cache, id, term)
	if e != nil {
		return List[CommunityApp]{}, e
	}
	var apps []CommunityApp
	if json.Unmarshal([]byte(row), &apps) != nil || apps == nil || len(apps) > 100 {
		return List[CommunityApp]{}, errTarget
	}
	for _, a := range apps {
		if len(a.ID) != 64 || a.Name == "" || id != "" && a.ID != id {
			return List[CommunityApp]{}, errTarget
		}
	}
	return List[CommunityApp]{apps}, nil
}

const caDeploy = `
$docroot="/usr/local/emhttp"; $_SERVER["DOCUMENT_ROOT"]=$docroot;
require $docroot."/plugins/dynamix.docker.manager/include/DockerClient.php";
$var=parse_ini_file("/var/local/emhttp/var.ini"); $subnet=DockerUtil::network(DockerUtil::custom());
[$cmd,$name,$repo]=xmlToCommand($argv[1],true);
if ($name!==$argv[2] || $repo!==$argv[3]) exit(1);
exec($cmd,$out,$status); if ($status!==0) exit(1);
$template=simplexml_load_file($argv[1]);
if (!$template || !connectExtraNetworks($name,(string)$template->ExtraNetworks,(string)$template->Network)) exit(1);
passthru("/usr/bin/docker start ".escapeshellarg($name),$status); exit($status);`

type caContainer struct {
	XMLName    xml.Name `xml:"Container"`
	Name       string   `xml:"Name"`
	Repository string   `xml:"Repository"`
}

func (n NativeSoftware) caInputs(ctx context.Context, id string) (CommunityApp, []byte, string, error) {
	var a CommunityApp
	// CA disables installations until the local administrator accepts its warning.
	if _, e := regular(n.path(installed + "/community.applications/accepted")); e != nil {
		return a, nil, "", errors.New("Community Applications installation warning is outstanding")
	}
	list, e := n.CommunitySearch(ctx, id, "")
	if e != nil || len(list.Items) != 1 {
		return a, nil, "", errTarget
	}
	a = list.Items[0]
	row, _ := json.Marshal(a)
	switch a.Kind {
	case "plugin":
		// Apps.page separately asks the local administrator to acknowledge
		// the full host privileges of a plugin before opening the catalog.
		if _, err := regular(n.path(installed + "/community.applications/plugins_accepted")); err != nil {
			return a, nil, "", errors.New("Community Applications plugin privilege warning is outstanding")
		}
		name := strings.TrimSuffix(filepath.Base(a.Source), ".plg")
		_, b, e := n.manifest(name)
		if e != nil {
			return a, nil, "", e
		}
		meta, e := parsePlugin(b)
		if e != nil || meta.Source != a.Source || !catalog.ValidPluginSourceURL(a.Source, name) {
			return a, nil, "", errTarget
		}
		v, e := n.Version(ctx, "plugin:"+name)
		if e != nil {
			return a, nil, "", e
		}
		return a, b, hash(string(row) + ":" + v), nil
	case "container":
		if !pluginID.MatchString(a.Name) {
			return a, nil, "", errTarget
		}
		_, b, e := n.approved("template:" + a.Name)
		if e != nil {
			return a, nil, "", e
		}
		var c caContainer
		if xml.Unmarshal(b, &c) != nil || c.Name != a.Name || c.Repository != a.Repository {
			return a, nil, "", errTarget
		}
		target := n.path(filepath.Join(dockerTemplates, "my-"+a.Name+".xml"))
		if _, e = os.Lstat(target); !errors.Is(e, os.ErrNotExist) {
			return a, nil, "", errTarget
		}
		names, e := n.Tool.run(ctx, "/usr/bin/docker", "container", "ls", "--all", "--format", "{{.Names}}")
		if e != nil {
			return a, nil, "", e
		}
		for _, name := range strings.Fields(names) {
			if name == a.Name {
				return a, nil, "", errTarget
			}
		}
		return a, b, hash(string(row) + ":" + disk.Hash(b)), nil
	case "language":
		name := "lang-" + a.LanguagePack
		xml, _, e := n.languageInputs(name)
		if e != nil {
			return a, nil, "", e
		}
		meta, e := releaseLanguage(xml, name)
		if e != nil || meta.TemplateURL != a.TemplateURL || meta.LanguageURL != a.Source || !languageHTTPS(a.Source) {
			return a, nil, "", errTarget
		}
		v, e := n.languageVersion(name)
		if e != nil {
			return a, nil, "", e
		}
		return a, xml, hash(string(row) + ":" + v), nil
	}
	return a, nil, "", errTarget
}
func (n NativeSoftware) CommunityVersion(ctx context.Context, id string) (string, error) {
	_, _, v, e := n.caInputs(ctx, id)
	return v, e
}

func (n NativeSoftware) CommunityInstall(ctx context.Context, id string) (Reference, error) {
	if e := authorize(ctx, "software.community_apps.install", "package:"+id); e != nil {
		return Reference{}, e
	}
	a, b, _, e := n.caInputs(ctx, id)
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	switch a.Kind {
	case "plugin":
		name := strings.TrimSuffix(filepath.Base(a.Source), ".plg")
		if e = n.pluginSource(ctx, a.Source, name, b); e != nil {
			return Reference{}, e
		}
		if e = n.stageManifest(ctx, name+".plg", b, pluginTool); e != nil {
			return Reference{}, e
		}
		actual, e := n.registration(name)
		if e != nil || disk.Hash(actual) != disk.Hash(b) {
			return Reference{}, errTarget
		}
		m, e := parsePlugin(actual)
		if e != nil {
			return Reference{}, e
		}
		return Reference{Ref: name + ":" + m.Version + ":" + disk.Hash(actual)}, nil
	case "language":
		name := "lang-" + a.LanguagePack
		_, archive, err := n.approved(name + ".zip")
		if err != nil {
			return Reference{}, ErrNotApplied
		}
		if err = n.pinnedSoftwareSource(ctx, a.TemplateURL, b); err != nil {
			return Reference{}, err
		}
		if err = n.pinnedSoftwareSource(ctx, a.Source, archive); err != nil {
			return Reference{}, err
		}
		return n.installLanguage(ctx, name)
	}
	target := n.path(filepath.Join(dockerTemplates, "my-"+a.Name+".xml"))
	if e = publishSoftwareFile(target, b); e != nil {
		return Reference{}, e
	}
	// Any failure after the template is published must undo both the template
	// and the container caDeploy created; otherwise caInputs sees a template
	// and refuses the retry forever.
	undo := func() {
		_, _ = n.Tool.run(ctx, "/usr/bin/docker", "container", "rm", "-f", a.Name)
		_ = os.Remove(target)
	}
	if e = n.runSoftwareChange(ctx, osPHP, "-d", "short_open_tag=1", "-r", caDeploy, "--", target, a.Name, a.Repository); e != nil {
		undo()
		return Reference{}, e
	}
	out, e := n.Tool.run(ctx, "/usr/bin/docker", "container", "inspect", "--format", `{{.Id}} {{.Name}} {{.Config.Image}} {{.State.Running}} {{index .Config.Labels "net.unraid.docker.managed"}}`, a.Name)
	parts := strings.Fields(out)
	if e != nil || len(parts) != 5 || len(parts[0]) != 64 || parts[1] != "/"+a.Name || parts[2] != a.Repository || parts[3] != "true" || parts[4] != "dockerman" {
		undo()
		return Reference{}, errTarget
	}
	actual, e := regular(target)
	if e != nil || disk.Hash(actual) != disk.Hash(b) {
		undo()
		return Reference{}, errTarget
	}
	return Reference{Ref: parts[0] + ":" + disk.Hash(b)}, nil
}
