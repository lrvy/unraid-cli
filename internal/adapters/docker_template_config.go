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
	var binds []string
	if b := host["Binds"]; b != nil && json.Unmarshal(b, &binds) != nil {
		return errTarget
	}
	var devices []templateEngineDevice
	if b := host["Devices"]; b != nil && json.Unmarshal(b, &devices) != nil {
		return errTarget
	}
	if t.ExtraParams != nil {
		// The rebuild path consumes a typed `--net=container:<peer>` option as
		// the namespace selector, not a restart policy. Only supported flags
		// reach the Engine HostConfig here.
		if rebuildNetworkOption(*t.ExtraParams) == "" {
			extraOpts, err := parseTemplateExtraParams(*t.ExtraParams)
			if err != nil {
				return err
			}
			if extraOpts.RestartPolicy != nil {
				host["RestartPolicy"], _ = json.Marshal(extraOpts.RestartPolicy)
			}
			if len(extraOpts.SecurityOpt) > 0 {
				host["SecurityOpt"], _ = json.Marshal(extraOpts.SecurityOpt)
			}
		}
	}
	if t.PostArgs != nil {
		cmd, err := templateCommand(*t.PostArgs)
		if err != nil {
			return err
		}
		body["Cmd"] = cmd
	}
	seen := map[string]bool{}
	ports := false
	envs := false
	mounts := false
	devicesSet := false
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
			// Host networking never binds a port; docker run ignores -p there.
			if t.Network == "none" {
				continue
			}
			name := strconv.FormatUint(port, 10) + "/" + mode
			exposed[name] = struct{}{}
			if t.Network == "host" {
				continue
			}
			bindings[name] = []map[string]string{{"HostIp": "", "HostPort": strconv.FormatUint(hp, 10)}}
			ports = true
		case "path":
			mode := strings.ToLower(cfg.Mode)
			if mode == "" {
				mode = "rw"
			}
			if mode != "rw" && mode != "ro" || !templateMountPath(cfg.Target) || !templateMountPath(value) {
				return errTarget
			}
			binds = append(binds, value+":"+cfg.Target+":"+mode)
			mounts = true
		case "device":
			mode := strings.ToLower(cfg.Mode)
			if mode == "" {
				mode = "rwm"
			}
			if mode != "r" && mode != "w" && mode != "rw" && mode != "m" && mode != "rwm" || !templateDevicePath(cfg.Target) {
				return errTarget
			}
			hostPath := value
			if mapped, containerPath, perm, ok := parseDeviceMapping(value); ok {
				if !templateDevicePath(containerPath) || perm != "" && perm != "r" && perm != "w" && perm != "rw" && perm != "m" && perm != "rwm" {
					return errTarget
				}
				hostPath = mapped
			}
			if !templateDevicePath(hostPath) {
				return errTarget
			}
			devices = append(devices, templateEngineDevice{PathOnHost: hostPath, PathInContainer: cfg.Target, CgroupPermissions: mode})
			devicesSet = true
		default:
			return errors.New("unsupported DockerMan configuration entry")
		}
	}
	if mounts {
		host["Binds"], _ = json.Marshal(binds)
	}
	if devicesSet {
		host["Devices"], _ = json.Marshal(devices)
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

type templateEngineDevice struct {
	PathOnHost        string `json:"PathOnHost"`
	PathInContainer   string `json:"PathInContainer"`
	CgroupPermissions string `json:"CgroupPermissions"`
}

// parseDeviceMapping splits Docker's host[:container[:perm]] device syntax.
// A mapping must name an absolute container path, so a bare permission suffix
// like /dev/dri:bad is not accepted as a path.
func parseDeviceMapping(value string) (hostPath, containerPath, perm string, mapped bool) {
	first := strings.IndexByte(value, ':')
	if first < 0 {
		return value, "", "", false
	}
	hostPath = value[:first]
	rest := value[first+1:]
	if second := strings.IndexByte(rest, ':'); second >= 0 {
		return hostPath, rest[:second], rest[second+1:], true
	}
	return hostPath, rest, "", true
}

var templateMountText = regexp.MustCompile(`^/[A-Za-z0-9._+@%/,=~-]{1,1000}$`)

// templateMountPath accepts absolute host/container paths without whitespace,
// quotes, colons or dot segments, so a bind value cannot smuggle a second
// mount or a permission suffix.
func templateMountPath(s string) bool { return templateCleanPath(s) }

func templateDevicePath(s string) bool { return templateCleanPath(s) }

func templateCleanPath(s string) bool {
	if !templateMountText.MatchString(s) || strings.Contains(s, "//") || strings.HasSuffix(s, "/") {
		return false
	}
	for _, part := range strings.Split(strings.TrimPrefix(s, "/"), "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

var templateRestartNames = map[string]bool{"no": true, "always": true, "unless-stopped": true, "on-failure": true}

type templateExtraOptions struct {
	RestartPolicy map[string]any
	SecurityOpt   []string
}

func parseTemplateExtraParams(extra string) (*templateExtraOptions, error) {
	trimmed := strings.TrimSpace(extra)
	if trimmed == "" {
		return &templateExtraOptions{}, nil
	}
	fields := strings.Fields(trimmed)
	opts := &templateExtraOptions{}
	hasRestart := false
	for i := 0; i < len(fields); i++ {
		f := fields[i]
		if strings.HasPrefix(f, "--restart=") {
			if hasRestart {
				return nil, errTarget
			}
			policy, err := templateRestartPolicy(f)
			if err != nil {
				return nil, err
			}
			opts.RestartPolicy = policy
			hasRestart = true
			continue
		}
		if f == "--security-opt" {
			if i+1 >= len(fields) {
				return nil, errTarget
			}
			i++
			val := fields[i]
			if !regexp.MustCompile(`^[A-Za-z0-9_.-]+=[A-Za-z0-9_.:/-]+$`).MatchString(val) {
				return nil, errTarget
			}
			opts.SecurityOpt = append(opts.SecurityOpt, val)
			continue
		}
		if strings.HasPrefix(f, "--security-opt=") {
			val := strings.TrimPrefix(f, "--security-opt=")
			if !regexp.MustCompile(`^[A-Za-z0-9_.-]+=[A-Za-z0-9_.:/-]+$`).MatchString(val) {
				return nil, errTarget
			}
			opts.SecurityOpt = append(opts.SecurityOpt, val)
			continue
		}
		return nil, errTarget
	}
	return opts, nil
}

// templateRestartPolicy translates the single allowed ExtraParams flag into
// the typed Engine RestartPolicy. Arbitrary docker flags are not replayed.
func templateRestartPolicy(extra string) (map[string]any, error) {
	if extra == "" {
		return nil, nil
	}
	flag, ok := strings.CutPrefix(strings.TrimSpace(extra), "--restart=")
	if !ok {
		return nil, errTarget
	}
	name, tail, hasTail := strings.Cut(flag, ":")
	if !templateRestartNames[name] || name == "on-failure" != hasTail && name == "on-failure" {
		return nil, errTarget
	}
	if hasTail {
		n, err := strconv.Atoi(tail)
		if err != nil || n < 0 || n > 999999 {
			return nil, errTarget
		}
		return map[string]any{"Name": name, "MaximumRetryCount": n}, nil
	}
	return map[string]any{"Name": name, "MaximumRetryCount": 0}, nil
}

// templateCommand turns DockerMan's PostArgs text into the Engine Cmd array.
// Whitespace separates arguments the same way the docker CLI does after the
// image reference; quoting is not interpreted.
func templateCommand(post string) (json.RawMessage, error) {
	fields := strings.Fields(post)
	if len(fields) == 0 {
		return json.RawMessage("null"), nil
	}
	if len(fields) > 128 {
		return nil, errTarget
	}
	for _, f := range fields {
		if len(f) > 1024 || strings.IndexByte(f, 0) >= 0 {
			return nil, errTarget
		}
	}
	b, err := json.Marshal(fields)
	return b, err
}
