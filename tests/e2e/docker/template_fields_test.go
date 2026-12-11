//go:build linux && amd64 && integration

package docker_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func testTypedTemplate(t *testing.T, s managementSession) {
	const name = "acceptance-typed-template"
	const scope = "template:" + name
	path := filepath.Join("/boot/config/plugins/dockerMan/templates-user", "my-"+name+".xml")
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatal("typed template fixture name already exists")
	}
	reg := newDeploymentRegistry(t)
	pull := s.issue(t, []string{"docker.image.pull"}, []string{"image:" + reg.ref})
	image := deploymentReceipt(t, pull(t, 0, "docker.image", "pull", map[string]any{"target": reg.ref}, true), "docker.image.pull", "image:"+reg.ref)
	if image != reg.revisions[0].config.digest {
		t.Fatal("unexpected guest-local image ID")
	}
	save := s.issue(t, []string{"docker.template.save", "docker.template.delete", "docker.container.create"}, []string{scope})
	edit := func(fields map[string]any) []byte {
		t.Helper()
		fields["target"] = name
		raw := save(t, 0, "docker.template", "save", fields, true)
		b, err := os.ReadFile(path)
		mustLive(t, err)
		dockermanReceipt(t, raw, "docker.template.save", scope, fmt.Sprintf("%x", sha256.Sum256(b)))
		return b
	}
	row := func(kind, target, value string) map[string]any {
		return map[string]any{"type": kind, "target": target, "value": value}
	}
	const webui = "http://[IP]:[PORT:8080]/ui"
	const icon = "https://example.invalid/unused.png"
	port := row("port", "8080", "18080")
	port["mode"] = "udp"
	raw := edit(map[string]any{"repository": reg.ref, "network": "bridge", "cpuset": "0", "memory": "32m", "webui": webui, "icon": icon, "config": []any{
		row("variable", "FIXTURE_FLAG", "before"), row("label", "example.role", "test"), port,
	}})
	var native struct {
		Name, Repository, Network, CPUset, Memory, WebUI, Icon string
		Config                                                 []struct {
			Kind   string `xml:"Type,attr"`
			Target string `xml:"Target,attr"`
			Mode   string `xml:"Mode,attr"`
			Mask   string `xml:"Mask,attr"`
			Value  string `xml:",chardata"`
		}
	}
	mustLive(t, xml.Unmarshal(raw, &native))
	if native.Name != name || native.Repository != reg.ref || native.Network != "bridge" || native.CPUset != "0" || native.Memory != "32m" || native.WebUI != webui || native.Icon != icon ||
		len(native.Config) != 3 || native.Config[0].Kind != "Variable" || native.Config[0].Target != "FIXTURE_FLAG" || native.Config[0].Mask != "true" || native.Config[0].Value != "before" ||
		native.Config[1].Kind != "Label" || native.Config[1].Target != "example.role" || native.Config[1].Value != "test" ||
		native.Config[2].Kind != "Port" || native.Config[2].Target != "8080" || native.Config[2].Mode != "udp" || native.Config[2].Value != "18080" {
		t.Fatal("saved DockerMan fields differ from the CLI request")
	}
	// Model an independent DockerMan edit without exposing the test to any
	// host filesystem, UI or external registry.
	const keep = "<!-- native extension comment --><Category keep='yes'>Tools:</Category>"
	data := bytes.Replace(raw, []byte("</Container>"), []byte(keep+"</Container>"), 1)
	mustLive(t, os.WriteFile(path, data, 0600))
	changed := edit(map[string]any{"network": "none", "config": []any{row("variable", "FIXTURE_FLAG", "after & kept")}})
	if !bytes.Contains(changed, []byte(keep)) {
		t.Fatal("typed edit changed unselected XML")
	}
	if _, err := os.Stat("/run/unraid-cli-private-engine"); err == nil {
		t.Run("installed_xmlToVar", func(t *testing.T) {
			// Exercise the installed release reader with the private template.
			// xmlToVar uses the supplied DockerMan network-name inventory.
			const reader = `
if (!function_exists("simplexml_load_file") && !dl("simplexml.so")) exit(2);
require "/usr/local/emhttp/plugins/dynamix.docker.manager/include/Helpers.php";
$subnet = ["bridge" => "", "none" => ""];
$t = xmlToVar($argv[1]);
if ($t["Name"] !== $argv[2] || $t["Repository"] !== $argv[3] ||
    $t["Network"] !== "none" || $t["CPUset"] !== "0" || $t["Memory"] !== "32m" ||
    $t["WebUI"] !== $argv[4] || $t["Icon"] !== $argv[5] || count($t["Config"]) !== 3) exit(3);
[$v, $l, $p] = $t["Config"];
if ($v["Type"] !== "Variable" || $v["Target"] !== "FIXTURE_FLAG" || $v["Value"] !== "after & kept" || $v["Mask"] !== "true" ||
    $l["Type"] !== "Label" || $l["Target"] !== "example.role" || $l["Value"] !== "test" ||
    $p["Type"] !== "Port" || $p["Target"] !== "8080" || $p["Mode"] !== "udp" || $p["Value"] !== "18080") exit(4);
echo "native fields matched";
`
			out, _ := liveCommand(t, nil, 0, "/usr/bin/php", "-n", "-d", "short_open_tag=1", "-d", "display_errors=0", "-r", reader, "--", path, name, reg.ref, webui, icon)
			if string(out) != "native fields matched" {
				t.Fatal("installed DockerMan reader did not confirm the saved fields")
			}
		})
	} else if !os.IsNotExist(err) {
		t.Fatal("could not identify private Engine test mode")
	}
	// This daemon has its default bridge disabled. None networking must keep
	// the native Port entry in XML, with no published Engine binding.
	id := deploymentReceipt(t, save(t, 0, "docker.container", "create", map[string]any{"target": name, "start": false}, true), "docker.container.create", scope)
	if !containerID.MatchString(id) {
		t.Fatal("missing created container ID")
	}
	var document struct {
		ID, Name, Image string
		Config          struct {
			Env    []string
			Labels map[string]string
		}
		HostConfig struct {
			CpusetCpus, NetworkMode string
			Memory                  int64
			PortBindings            map[string]any
		}
	}
	got := s.docker(t, "inspect", "--type", "container", "--format", "{{json .}}", id)
	mustLive(t, json.Unmarshal([]byte(got), &document))
	if document.ID != id || document.Name != "/"+name || document.Image != image || document.HostConfig.NetworkMode != "none" || document.HostConfig.CpusetCpus != "0" ||
		document.HostConfig.Memory != 32<<20 || len(document.HostConfig.PortBindings) != 0 || !slices.Contains(document.Config.Env, "FIXTURE_FLAG=after & kept") ||
		document.Config.Labels["net.unraid.docker.webui"] != webui || document.Config.Labels["net.unraid.docker.icon"] != icon || document.Config.Labels["example.role"] != "test" {
		t.Fatal("Engine inspect differs from saved typed template")
	}
	s.docker(t, "rm", id)
	cleared := edit(map[string]any{"cpuset": "", "memory": "", "webui": "", "icon": ""})
	if !bytes.Contains(cleared, []byte(keep)) || !bytes.Contains(cleared, []byte("<Memory></Memory>")) {
		t.Fatal("explicit clear or preservation failed")
	}
	dockermanReceipt(t, save(t, 0, "docker.template", "delete", map[string]any{"target": name}, true), "docker.template.delete", scope, "absent:"+name)
	s.docker(t, "image", "rm", reg.ref)
}
