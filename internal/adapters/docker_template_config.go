package adapters

import (
	"encoding/json"
	"encoding/xml"
	"errors"
	"regexp"
	"strconv"
	"strings"
)

type templateConfig struct {
	Type    string `xml:"Type,attr"`
	Target  string `xml:"Target,attr"`
	Mode    string `xml:"Mode,attr"`
	Default string `xml:"Default,attr"`
	Value   string `xml:",chardata"`
}

// The native SimpleXML attributes() call reads unqualified attributes only.
// encoding/xml struct tags alone would also bind extension attributes with the
// same local name, potentially changing a masked Variable into a Label.
func (c *templateConfig) UnmarshalXML(d *xml.Decoder, start xml.StartElement) error {
	if start.Name.Space != "" {
		return errTarget
	}
	var raw struct {
		Value    string     `xml:",chardata"`
		Children []struct{} `xml:",any"`
	}
	if err := d.DecodeElement(&raw, &start); err != nil {
		return err
	}
	if len(raw.Children) != 0 {
		return errTarget
	}
	attrs, err := templateAttributes(start.Attr)
	if err != nil {
		return err
	}
	*c = templateConfig{Type: attrs["Type"], Target: attrs["Target"], Mode: attrs["Mode"], Default: attrs["Default"], Value: raw.Value}
	return nil
}

func templateAttributes(attributes []xml.Attr) (map[string]string, error) {
	attrs := map[string]string{}
	for _, attr := range attributes {
		if attr.Name.Space != "" {
			continue
		}
		if _, duplicate := attrs[attr.Name.Local]; duplicate {
			return nil, errTarget
		}
		attrs[attr.Name.Local] = attr.Value
	}
	return attrs, nil
}

var templateEnv = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
var templateMemory = regexp.MustCompile(`^([1-9][0-9]{0,12})([kKmMgGtT]?)[bB]?$`)

func templateMemoryBytes(value string) (uint64, error) {
	if value == "" || value == "0" {
		return 0, nil
	}
	m := templateMemory.FindStringSubmatch(value)
	if m == nil {
		return 0, errTarget
	}
	v, err := strconv.ParseUint(m[1], 10, 63)
	power := map[string]uint{"": 0, "k": 10, "m": 20, "g": 30, "t": 40}[strings.ToLower(m[2])]
	if err != nil || v > ((1<<63)-1)>>power {
		return 0, errTarget
	}
	return v << power, nil
}

func (t userTemplate) engineConfig(body, host map[string]json.RawMessage, labels map[string]string) error {
	// A present empty CPUset clears an inherited runtime pin during a rebuild.
	if t.CPUset != nil {
		if _, err := cpuList(*t.CPUset); err != nil {
			return errTarget
		}
		host["CpusetCpus"], _ = json.Marshal(*t.CPUset)
	}
	if t.Memory != nil {
		limit, err := templateMemoryBytes(*t.Memory)
		if err != nil {
			return err
		}
		host["Memory"], _ = json.Marshal(limit)
		if limit == 0 && host["MemorySwap"] != nil {
			// A swap limit cannot be set on its own.
			host["MemorySwap"] = json.RawMessage("0")
		}
	}
	for k, v := range map[string]*string{"net.unraid.docker.webui": t.WebUI, "net.unraid.docker.icon": t.Icon} {
		if v != nil {
			// An explicit empty value overrides any image-provided label too.
			labels[k] = *v
		}
	}
	var env []string
	if b := body["Env"]; b != nil && json.Unmarshal(b, &env) != nil {
		return errTarget
	}
	if t.Network == "none" {
		// A rebuild starts with the old HostConfig. An isolated container
		// must also drop any bindings inherited from bridge networking.
		delete(host, "PortBindings")
	}
	var bindings map[string][]map[string]string
	if b := host["PortBindings"]; b != nil && json.Unmarshal(b, &bindings) != nil {
		return errTarget
	}
	if bindings == nil {
		bindings = map[string][]map[string]string{}
	}
	var exposed map[string]struct{}
	if b := body["ExposedPorts"]; b != nil && json.Unmarshal(b, &exposed) != nil {
		return errTarget
	}
	if exposed == nil {
		exposed = map[string]struct{}{}
	}
	seen := map[string]bool{}
	ports := false
	envs := false
	for _, cfg := range t.Configuration {
		value := cfg.Value
		if value == "" {
			value = cfg.Default
		}
		key := cfg.Type + ":" + cfg.Target + ":" + cfg.Mode
		if seen[key] {
			return errTarget
		}
		seen[key] = true
		switch strings.ToLower(cfg.Type) {
		case "variable":
			if !templateEnv.MatchString(cfg.Target) || strings.IndexByte(value, 0) >= 0 {
				return errTarget
			}
			entry := cfg.Target + "=" + value
			found := false
			for i, old := range env {
				if strings.HasPrefix(old, cfg.Target+"=") {
					env[i] = entry
					found = true
					break
				}
			}
			if !found {
				env = append(env, entry)
			}
			envs = true
		case "label":
			if !dockerName.MatchString(cfg.Target) || cfg.Target == deploymentLabel || cfg.Target == "net.unraid.docker.managed" {
				return errTarget
			}
			labels[cfg.Target] = value
		case "port":
			mode := strings.ToLower(cfg.Mode)
			if mode == "" {
				mode = "tcp"
			}
			if mode != "tcp" && mode != "udp" && mode != "sctp" {
				return errTarget
			}
			port, e := strconv.ParseUint(cfg.Target, 10, 16)
			if e != nil || port == 0 {
				return errTarget
			}
			hp, e := strconv.ParseUint(value, 10, 16)
			if e != nil || hp == 0 {
				return errTarget
			}
			// DockerMan publishes Port entries only for bridge networking.
			if t.Network == "none" {
				continue
			}
			name := strconv.FormatUint(port, 10) + "/" + mode
			exposed[name] = struct{}{}
			bindings[name] = []map[string]string{{"HostIp": "", "HostPort": strconv.FormatUint(hp, 10)}}
			ports = true
		default:
			return errors.New("unsupported DockerMan configuration entry")
		}
	}
	if envs {
		body["Env"], _ = json.Marshal(env)
	}
	if ports {
		body["ExposedPorts"], _ = json.Marshal(exposed)
		host["PortBindings"], _ = json.Marshal(bindings)
	}
	return nil
}
