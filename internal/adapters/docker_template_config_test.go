package adapters

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDockerTemplateNativeSettings(t *testing.T) {
	original := []byte(`<?xml version="1.0"?><Container version="2"><Name>demo</Name><!-- retain --><Repository>old:tag</Repository><Network>none</Network><CPUset>0,2-3</CPUset><Memory>64m</Memory><Config Type="Variable" Target="OPT" Default="fallback"></Config><Config Type="Label" Target="service.role">reader</Config><Config Type="Port" Mode="tcp" Target="8000">9080</Config></Container>`)
	edited, e := patchTemplate(original, "demo", []templateValue{{field: templateField{tag: "Repository"}, value: "new:tag"}, {field: templateField{tag: "Network"}, value: "bridge"}})
	if e != nil {
		t.Fatal(e)
	}
	expected := bytes.Replace(bytes.Replace(original, []byte("old:tag"), []byte("new:tag"), 1), []byte(">none<"), []byte(">bridge<"), 1)
	if !bytes.Equal(edited, expected) {
		t.Fatal("unrelated template bytes changed")
	}
	var tmpl userTemplate
	if e = xml.Unmarshal(edited, &tmpl); e != nil {
		t.Fatal(e)
	}
	cfg := map[string]json.RawMessage{"Env": json.RawMessage(`["OTHER=kept","OPT=old"]`)}
	host := map[string]json.RawMessage{}
	labels := map[string]string{}
	if e = tmpl.engineConfig(cfg, host, labels); e != nil {
		t.Fatal(e)
	}
	if string(cfg["Env"]) != `["OTHER=kept","OPT=fallback"]` || string(host["CpusetCpus"]) != `"0,2-3"` || string(host["Memory"]) != "67108864" || labels["service.role"] != "reader" || !bytes.Contains(host["PortBindings"], []byte("9080")) {
		t.Fatal(cfg, host, labels)
	}
	tmpl.Configuration = append(tmpl.Configuration, templateConfig{Type: "Device", Target: "x", Value: "y"})
	if e = tmpl.engineConfig(cfg, host, labels); e == nil {
		t.Fatal("unhandled device silently discarded")
	}
}

func TestDockerTemplateCPUsetOnReplacement(t *testing.T) {
	const name = "demo"
	const oldMask = "1-2"
	newID := strings.Repeat("b", 64)
	image := "sha256:" + strings.Repeat("c", 64)
	for _, tc := range []struct {
		name, element, want string
		imageOnly           bool
	}{
		{"missing", "", oldMask, false},
		{"empty", "<CPUset></CPUset>", "", false},
		{"self-closing", "<CPUset/>", "", false},
		{"specified", "<CPUset>0,3</CPUset>", "0,3", false},
		{"image-only", "<CPUset/>", oldMask, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var request struct {
				HostConfig map[string]string
				Labels     map[string]string
			}
			d := fixtureDocker(t, func(r *http.Request) (*http.Response, error) {
				switch r.Method + " " + r.URL.Path {
				case "POST /containers/create":
					if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
						t.Fatal(err)
					}
					return dockerResponse(201, map[string]string{"Id": newID}), nil
				case "GET /containers/" + newID + "/json":
					return dockerResponse(200, map[string]any{
						"Id": newID, "Name": "/replacement", "Image": image,
						"State": map[string]string{"Status": "created"}, "HostConfig": request.HostConfig,
						"Config": map[string]any{"Labels": request.Labels},
					}), nil
				default:
					t.Fatalf("unexpected Engine request %s %s", r.Method, r.URL.Path)
					return nil, nil
				}
			})
			path, err := d.templateFile(name)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if tc.element != "" {
				doc := "<Container><Name>demo</Name><Repository>old:tag</Repository><Network>none</Network>" + tc.element + "</Container>"
				if err := os.WriteFile(path, []byte(doc), 0600); err != nil {
					t.Fatal(err)
				}
			}
			ctx := t.Context()
			grant := WithGrant(ctx, "docker.template.save", []string{"template:" + name})
			if _, err := d.SaveTemplate(grant, name, "demo:latest", "bridge"); err != nil {
				t.Fatal(err)
			}
			saved, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if tc.element == "" && bytes.Contains(saved, []byte("CPUset")) || tc.element != "" && !bytes.Contains(saved, []byte(tc.element)) {
				t.Fatalf("save changed CPUset representation: %s", saved)
			}
			tmpl, _, err := d.deploymentTemplate(name)
			if err != nil {
				t.Fatal(err)
			}
			original := deployedContainer{ID: strings.Repeat("a", 64), HostConfig: map[string]json.RawMessage{
				"CpusetCpus": json.RawMessage(`"1-2"`),
			}}
			spec := deploySpec{Container: original, Template: tmpl, Image: DockerImage{ID: image}, fromTemplate: !tc.imageOnly}
			if _, err := d.createDeployment(ctx, spec, "replacement"); err != nil {
				t.Fatal(err)
			}
			if got, ok := request.HostConfig["CpusetCpus"]; !ok || got != tc.want {
				t.Errorf("create HostConfig.CpusetCpus = %q, present %t; want %q", got, ok, tc.want)
			}
			if string(original.HostConfig["CpusetCpus"]) != `"1-2"` {
				t.Fatal("modified original HostConfig")
			}
		})
	}
}
