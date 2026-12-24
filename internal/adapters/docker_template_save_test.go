package adapters

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lrvy/unraid-cli/internal/disk"
)

func TestDockerTemplateTypedEdits(t *testing.T) {
	d := fixtureDocker(t, nil)
	name := "demo"
	path, _ := d.templateFile(name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	const other = "<x:Extra keep='yes' xmlns:x='urn:test'><Config Type='Variable' Target='OPT'>nested</Config></x:Extra>"
	const edits = "<Config  Type='Variable' Target='OPT' Default='fallback' Custom='preserved'/>"
	const sibling = "<Config Type='Path' Target='/data' Mode='ro'>/mnt/data</Config>"
	const label = "<Config Type='Label' Target='keep'><!-- leave this alone -->original</Config>"
	original := "<Container version='2'><Name>demo</Name><Repository>image:old</Repository><!--keep--><Network>none</Network>" + other + edits + sibling + label + "</Container>"
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	ctx := WithGrant(t.Context(), "docker.template.save", []string{"template:demo"})
	set := func(in map[string]any) []byte {
		t.Helper()
		in["target"] = name
		v, err := d.TemplateSaveVersion(ctx, in, nil)
		if err != nil {
			t.Fatal(err)
		}
		r, err := d.SaveTemplateFields(ctx, in, nil, v)
		if err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(path)
		if err != nil || disk.Hash(b) != r.Ref {
			t.Fatal("file digest and receipt disagree")
		}
		return b
	}
	row := func(kind, target, value string) map[string]any {
		return map[string]any{"type": kind, "target": target, "value": value}
	}
	in := map[string]any{"cpuset": "0,2-3", "memory": "64m", "webui": "http://[IP]:[PORT:8123]/app", "icon": "https://example.test/icon.png", "config": []any{
		row("variable", "OPT", "a & b"), row("variable", "NEW_KEY", "new value"), row("label", "app.role", "reader"), row("port", "8123", "9000"),
	}}
	b := set(in)
	for _, s := range []string{other, sibling, label, strings.TrimSuffix(edits, "/>") + ">a &amp; b</Config>", "<!--keep-->", "<Repository>image:old</Repository>"} {
		if !bytes.Contains(b, []byte(s)) {
			t.Fatal("unselected XML or native attributes changed")
		}
	}
	if got := set(in); !bytes.Equal(got, b) {
		t.Fatal("repeat edit changed bytes")
	}
	b = set(map[string]any{"cpuset": "", "memory": "", "webui": "", "icon": "", "config": []any{row("variable", "OPT", "")}})
	var tmpl userTemplate
	if err := xml.Unmarshal(b, &tmpl); err != nil {
		t.Fatal(err)
	}
	if tmpl.CPUset == nil || *tmpl.CPUset != "" || tmpl.WebUI == nil || *tmpl.WebUI != "" || tmpl.Memory == nil || *tmpl.Memory != "" || tmpl.Icon == nil || *tmpl.Icon != "" {
		t.Fatal("lost explicit empty resource or URL setting")
	}
	// This fixture intentionally retains an unhandled Path entry. Exercise the
	// runtime conversion for the typed fields in isolation.
	tmpl.Configuration = []templateConfig{{Type: "Variable", Target: "OPT", Default: "fallback"}}
	cfg := map[string]json.RawMessage{}
	host := map[string]json.RawMessage{"Memory": json.RawMessage("1234"), "MemorySwap": json.RawMessage("5678")}
	labels := map[string]string{"net.unraid.docker.webui": "old", "net.unraid.docker.icon": "old"}
	if err := tmpl.engineConfig(cfg, host, labels); err != nil {
		t.Fatal(err)
	}
	if string(cfg["Env"]) != `["OPT=fallback"]` || string(host["CpusetCpus"]) != `""` || string(host["Memory"]) != "0" || string(host["MemorySwap"]) != "0" || len(labels) != 2 || labels["net.unraid.docker.webui"] != "" || labels["net.unraid.docker.icon"] != "" {
		t.Fatal("explicit clear or native Default fallback did not reach create fields")
	}

	in = map[string]any{"target": name, "cpuset": "1"}
	v, err := d.TemplateSaveVersion(ctx, in, nil)
	if err != nil {
		t.Fatal(err)
	}
	updated := append(bytes.Clone(b), []byte("<!--another editor-->")...)
	if err := os.WriteFile(path, updated, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := d.SaveTemplateFields(ctx, in, nil, v); !errors.Is(err, ErrNotApplied) {
		t.Fatal("stale byte generation accepted")
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, updated) {
		t.Fatal("stale save changed bytes")
	}
}

func TestDockerTemplateHostNetworkAndCommand(t *testing.T) {
	d := fixtureDocker(t, nil)
	name := "proxy"
	path, _ := d.templateFile(name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	ctx := WithGrant(t.Context(), "docker.template.save", []string{"template:" + name})
	in := map[string]any{
		"target": name, "repository": "alpine/socat:latest", "network": "host",
		"extra_params": "--restart=unless-stopped",
		"post_args":    "TCP-LISTEN:17890,fork,reuseaddr,bind=0.0.0.0 TCP:127.0.0.1:7890",
		"config": []any{
			map[string]any{"type": "path", "target": "/etc/localtime", "value": "/etc/localtime", "mode": "ro"},
			map[string]any{"type": "path", "target": "/var/run/docker.sock", "value": "/var/run/docker.sock"},
			map[string]any{"type": "device", "target": "/dev/dri", "value": "/dev/dri"},
			map[string]any{"type": "port", "target": "17890", "value": "17890"},
		},
	}
	v, err := d.TemplateSaveVersion(ctx, in, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = d.SaveTemplateFields(ctx, in, nil, v); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`<Network>host</Network>`,
		`<ExtraParams>--restart=unless-stopped</ExtraParams>`,
		`<PostArgs>TCP-LISTEN:17890,fork,reuseaddr,bind=0.0.0.0 TCP:127.0.0.1:7890</PostArgs>`,
		`Type="Path" Display="always" Required="false" Mask="false">/etc/localtime</Config>`,
		`Mode="ro"`,
		`Type="Device" Display="always" Required="false" Mask="false">/dev/dri</Config>`,
	} {
		if !bytes.Contains(b, []byte(want)) {
			t.Fatalf("saved template missing %q: %s", want, b)
		}
	}
	tmpl, _, err := d.deploymentTemplate(name)
	if err != nil {
		t.Fatal(err)
	}
	if tmpl.Network != "host" || tmpl.PostArgs == nil || tmpl.ExtraParams == nil {
		t.Fatal("deployment template lost host network, command or restart policy")
	}
	body := map[string]json.RawMessage{
		"ExposedPorts": json.RawMessage(`{"17890/tcp":{}}`),
	}
	host := map[string]json.RawMessage{
		"PortBindings": json.RawMessage(`{"17890/tcp":[{"HostIp":"","HostPort":"17890"}]}`),
	}
	labels := map[string]string{}
	if err = tmpl.engineConfig(body, host, labels); err != nil {
		t.Fatal(err)
	}
	if string(body["Cmd"]) != `["TCP-LISTEN:17890,fork,reuseaddr,bind=0.0.0.0","TCP:127.0.0.1:7890"]` {
		t.Fatalf("unexpected Cmd %s", body["Cmd"])
	}
	if string(host["RestartPolicy"]) != `{"MaximumRetryCount":0,"Name":"unless-stopped"}` {
		t.Fatalf("unexpected RestartPolicy %s", host["RestartPolicy"])
	}
	if !bytes.Contains(host["Binds"], []byte(`"/etc/localtime:/etc/localtime:ro"`)) || !bytes.Contains(host["Binds"], []byte(`"/var/run/docker.sock:/var/run/docker.sock:rw"`)) {
		t.Fatalf("unexpected Binds %s", host["Binds"])
	}
	if !bytes.Contains(host["Devices"], []byte(`"PathOnHost":"/dev/dri"`)) || !bytes.Contains(host["Devices"], []byte(`"CgroupPermissions":"rwm"`)) {
		t.Fatalf("unexpected Devices %s", host["Devices"])
	}
	// Host networking keeps the template's Port entries as ExposedPorts only:
	// Docker never publishes bindings in host mode.
	if !bytes.Contains(body["ExposedPorts"], []byte(`"17890/tcp"`)) {
		t.Fatalf("host network dropped the exposed port %s", body["ExposedPorts"])
	}
	if got := string(host["PortBindings"]); got != `{"17890/tcp":[{"HostIp":"","HostPort":"17890"}]}` {
		t.Fatalf("host network added a port binding: %s", got)
	}
	// Re-saving the same template is idempotent and does not duplicate entries.
	v2, err := d.TemplateSaveVersion(ctx, in, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = d.SaveTemplateFields(ctx, in, nil, v2); err != nil {
		t.Fatal(err)
	}
	again, _ := os.ReadFile(path)
	if !bytes.Equal(again, b) {
		t.Fatal("repeat save changed the template bytes")
	}
}

func TestDockerTemplateHostNetworkRejectsProviderFlags(t *testing.T) {
	d := fixtureDocker(t, nil)
	name := "proxy"
	path, _ := d.templateFile(name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	ctx := WithGrant(t.Context(), "docker.template.save", []string{"template:" + name})
	in := map[string]any{
		"target": name, "repository": "alpine/socat:latest", "network": "host",
		"extra_params": "--restart=always", "post_args": "TCP-LISTEN:17890 TCP:127.0.0.1:7890",
	}
	v, err := d.TemplateSaveVersion(ctx, in, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = d.SaveTemplateFields(ctx, in, nil, v); err != nil {
		t.Fatal(err)
	}
	// A container:<peer> ExtraParams is only meaningful on the rebuild path,
	// never as a regular deployment's network selector.
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	b = bytes.Replace(b, []byte("<ExtraParams>--restart=always</ExtraParams>"), []byte("<ExtraParams>--net=&quot;container:provider&quot;</ExtraParams>"), 1)
	if err = os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err = d.deploymentTemplate(name); err == nil {
		t.Fatal("container-namespace ExtraParams accepted for a regular deployment")
	}
}

func TestDockerTemplateUnsafeEdits(t *testing.T) {
	d := fixtureDocker(t, nil)
	path, _ := d.templateFile("demo")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	for _, fields := range []map[string]any{
		{"cpuset": "2-0"}, {"cpuset": "1,1"}, {"memory": "99999999999999g"}, {"extra_params": "unsupported"},
		{"extra_params": "--privileged"}, {"extra_params": "--cap-add=NET_ADMIN"},
		{"extra_params": "--security-opt"}, {"extra_params": "--security-opt="},
		{"webui": "javascript:void(0)"}, {"webui": "http://[IP]:[PORT:99999]"}, {"webui": "https://user@example.test/"}, {"icon": "file:///tmp/icon"},
		{"config": []any{map[string]any{"type": "port", "target": "80", "value": "65536"}}},
		{"config": []any{map[string]any{"type": "label", "target": "net.unraid.docker.webui", "value": "unvalidated"}}},
		{"config": []any{map[string]any{"type": "variable", "target": "KEY", "value": "invalid\x00text"}}},
		{"config": []any{map[string]any{"type": "device", "target": "/dev/sda", "value": "example"}}},
	} {
		fields["target"] = "demo"
		fields["repository"] = "image:test"
		fields["network"] = "bridge"
		if _, err := d.TemplateSaveVersion(t.Context(), fields, nil); err == nil {
			t.Fatal("unsafe input accepted")
		}
	}
	for _, body := range []string{"<Name>demo</Name>", "<Memory>1</Memory><Memory>2</Memory>", "<Memory>x<!--metadata--></Memory>", "<Memory xmlns='urn:other'>x</Memory>", "<Memory><child/></Memory>", "</Container><Container>"} {
		data := []byte("<Container><Name>demo</Name>" + body + "</Container>")
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := d.TemplateSaveVersion(t.Context(), map[string]any{"target": "demo", "memory": "8m"}, nil); err == nil {
			t.Fatal("ambiguous or complex selected node accepted")
		}
	}
}

func TestDockerTemplateSecurityOptAndRestart(t *testing.T) {
	d := fixtureDocker(t, nil)
	name := "dsh"
	path, _ := d.templateFile(name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	ctx := WithGrant(t.Context(), "docker.template.save", []string{"template:" + name})
	in := map[string]any{
		"target": name, "repository": "meixu6693/dsh:latest", "network": "bridge",
		"extra_params": "--security-opt seccomp=unconfined --security-opt systempaths=unconfined --restart=unless-stopped",
	}
	v, err := d.TemplateSaveVersion(ctx, in, nil)
	if err != nil {
		t.Fatalf("TemplateSaveVersion failed: %v", err)
	}
	if _, err = d.SaveTemplateFields(ctx, in, nil, v); err != nil {
		t.Fatalf("SaveTemplateFields failed: %v", err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	wantExtra := `<ExtraParams>--security-opt seccomp=unconfined --security-opt systempaths=unconfined --restart=unless-stopped</ExtraParams>`
	if !bytes.Contains(b, []byte(wantExtra)) {
		t.Fatalf("saved template missing %q: %s", wantExtra, b)
	}

	tmpl, _, err := d.deploymentTemplate(name)
	if err != nil {
		t.Fatalf("deploymentTemplate rejected valid security-opt template: %v", err)
	}
	if tmpl.ExtraParams == nil || *tmpl.ExtraParams != in["extra_params"] {
		t.Fatalf("extra_params lost or mismatched: %v", tmpl.ExtraParams)
	}

	body := map[string]json.RawMessage{}
	host := map[string]json.RawMessage{}
	labels := map[string]string{}
	if err := tmpl.engineConfig(body, host, labels); err != nil {
		t.Fatalf("engineConfig failed: %v", err)
	}
	if string(host["RestartPolicy"]) != `{"MaximumRetryCount":0,"Name":"unless-stopped"}` {
		t.Fatalf("unexpected RestartPolicy: %s", host["RestartPolicy"])
	}
	if string(host["SecurityOpt"]) != `["seccomp=unconfined","systempaths=unconfined"]` {
		t.Fatalf("unexpected SecurityOpt: %s", host["SecurityOpt"])
	}
}

func TestDockerTemplateNoneDropsInheritedBindings(t *testing.T) {
	cfg := map[string]json.RawMessage{"ExposedPorts": json.RawMessage(`{"80/tcp":{}}`)}
	host := map[string]json.RawMessage{"PortBindings": json.RawMessage(`{"80/tcp":[{"HostIp":"","HostPort":"9080"}]}`)}
	tmpl := userTemplate{Network: "none", Configuration: []templateConfig{{Type: "Port", Target: "80", Value: "8088"}}}
	if err := tmpl.engineConfig(cfg, host, map[string]string{}); err != nil {
		t.Fatal(err)
	}
	if _, published := host["PortBindings"]; published || string(cfg["ExposedPorts"]) != `{"80/tcp":{}}` {
		t.Fatal("none networking kept old bindings or changed image metadata")
	}
}

func TestDockerTemplateCredentialNamespace(t *testing.T) {
	const input = "<Container version='2' xmlns:x='urn:extension'><Name>demo</Name><Config Type='Variable' Target='FLAG' Mask='true' x:Type='Label' x:Target='other' x:Default='other'/></Container>"
	b, err := patchTemplate([]byte(input), "demo", []templateValue{{field: configField("variable", "FLAG", ""), value: "fixture", requireMask: true}})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(b, []byte("x:Type='Label'")) {
		t.Fatal("lost extension attribute")
	}
	var tmpl userTemplate
	if err := xml.Unmarshal(b, &tmpl); err != nil {
		t.Fatal(err)
	}
	body := map[string]json.RawMessage{}
	labels := map[string]string{}
	if err := tmpl.engineConfig(body, map[string]json.RawMessage{}, labels); err != nil {
		t.Fatal(err)
	}
	if string(body["Env"]) != `["FLAG=fixture"]` || len(labels) != 0 {
		t.Fatal("extension attribute overrode native credential handling")
	}
}
