package catalog

import (
	"html"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// templateExtraParamsPattern matches supported ExtraParams flags in DockerMan templates:
// --restart=... and --security-opt <key>=<value>.
var (
	templateRestartFlag     = regexp.MustCompile(`^--restart=(no|on-failure(:[0-9]{1,6})?|always|unless-stopped)$`)
	templateSecurityOptFlag = regexp.MustCompile(`^--security-opt(=|[ 	]+)([A-Za-z0-9_.-]+=[A-Za-z0-9_.:/-]+)$`)
)

func ValidTemplateExtraParams(extra string) bool {
	fields := strings.Fields(strings.TrimSpace(extra))
	if len(fields) == 0 {
		return true
	}
	hasRestart := false
	for i := 0; i < len(fields); i++ {
		f := fields[i]
		if templateRestartFlag.MatchString(f) {
			if hasRestart {
				return false // reject duplicate restart flag
			}
			hasRestart = true
			continue
		}
		if f == "--security-opt" {
			if i+1 >= len(fields) {
				return false
			}
			i++
			if !regexp.MustCompile(`^[A-Za-z0-9_.-]+=[A-Za-z0-9_.:/-]+$`).MatchString(fields[i]) {
				return false
			}
			continue
		}
		if m := templateSecurityOptFlag.FindStringSubmatch(f); m != nil && strings.HasPrefix(f, "--security-opt=") {
			continue
		}
		return false
	}
	return true
}

func dockerTemplateSaveFields() map[string]Schema {
	entry := Schema{Type: "object", OneOf: []Schema{
		Object(map[string]Schema{"type": pattern("^variable$"), "target": Str, "value": Str}, "type", "target", "value"),
		Object(map[string]Schema{"type": pattern("^variable$"), "target": Str, "credential_ref": uuid}, "type", "target", "credential_ref"),
		Object(map[string]Schema{"type": pattern("^label$"), "target": Str, "value": Str}, "type", "target", "value"),
		Object(map[string]Schema{"type": pattern("^port$"), "target": Str, "value": Str, "mode": pattern("^(tcp|udp)$")}, "type", "target", "value"),
		Object(map[string]Schema{"type": pattern("^path$"), "target": Str, "value": Str, "mode": pattern("^(rw|ro)$")}, "type", "target", "value"),
		Object(map[string]Schema{"type": pattern("^device$"), "target": Str, "value": Str, "mode": pattern("^(rwm|rw|r|w|m)$")}, "type", "target", "value"),
	}}
	return map[string]Schema{
		"target": dockerName, "repository": dockerImageRef, "network": pattern("^(bridge|none|host)$"),
		"cpuset": pattern("^([0-9]+(-[0-9]+)?(,[0-9]+(-[0-9]+)?)*)?$"),
		"memory": pattern("^([0-9]+[bBkKmMgG]?)?$"), "webui": Str, "icon": Str,
		"extra_params": Str,
		"post_args":    Str,
		"config":       {Type: "array", Items: &entry, MinItems: new(1), MaxItems: new(128)},
	}
}

var templateVariableName = regexp.MustCompile("^[A-Za-z_][A-Za-z0-9_]{0,126}$")
var templatePortMarker = regexp.MustCompile(`:\[PORT:([0-9]+)\]$`)
var templateURLChars = regexp.MustCompile(`^[A-Za-z0-9._~:/?#\[\]@!&()*+,=%-]+$`)

func templatePort(s string) bool {
	n, err := strconv.ParseUint(s, 10, 16)
	return err == nil && n != 0 && strconv.FormatUint(n, 10) == s
}

func validTemplateURL(raw string, placeholders bool) bool {
	if raw == "" {
		return true
	}
	if len(raw) > 2048 || !templateURLChars.MatchString(raw) || html.UnescapeString(raw) != raw {
		return false
	}
	// Substitute DockerMan's authority placeholders before URL parsing.
	if placeholders {
		scheme, authority, found := strings.Cut(raw, "://")
		if !found {
			return false
		}
		head := authority
		if end := strings.IndexAny(head, "/?#"); end >= 0 {
			head = head[:end]
		}
		host := head
		if m := templatePortMarker.FindStringSubmatch(head); m != nil {
			if !templatePort(m[1]) {
				return false
			}
			host = strings.TrimSuffix(head, m[0]) + ":" + m[1]
		}
		if host == "[IP]" || strings.HasPrefix(host, "[IP]:") {
			host = "127.0.0.1" + strings.TrimPrefix(host, "[IP]")
		}
		raw = scheme + "://" + host + authority[len(head):]
	}
	if strings.Contains(raw, "[IP]") || strings.Contains(raw, "[PORT:") {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" && u.Scheme != "http" || u.User != nil || u.Hostname() == "" || strings.HasSuffix(u.Host, ":") {
		return false
	}
	if strings.HasPrefix(u.Host, "[") {
		if ip, err := netip.ParseAddr(u.Hostname()); err != nil || !ip.Is6() {
			return false
		}
	}
	return u.Port() == "" || templatePort(u.Port())
}

func validDockerTemplateEdit(m M) bool {
	ref, _ := m["repository"].(string)
	webui, _ := m["webui"].(string)
	icon, _ := m["icon"].(string)
	if len(m) < 2 || len(ref) > 255 || dockerImageID.Valid(ref) || !validTemplateURL(webui, true) || !validTemplateURL(icon, false) {
		return false
	}
	if extra, ok := m["extra_params"].(string); ok {
		if len(extra) > 4096 || !ValidTemplateText(extra) || !ValidTemplateExtraParams(extra) {
			return false
		}
	}
	if post, ok := m["post_args"].(string); ok {
		if len(post) > 4096 || !ValidTemplateText(post) {
			return false
		}
	}
	seen := map[[3]string]bool{}
	refs := map[string]bool{}
	rows, _ := m["config"].([]any)
	for _, item := range rows {
		row := item.(M)
		kind, target := row["type"].(string), row["target"].(string)
		value, hasValue := row["value"].(string)
		ref, hasRef := row["credential_ref"].(string)
		if hasRef == hasValue || hasRef && (kind != "variable" || refs[ref]) {
			return false
		}
		if hasRef {
			refs[ref] = true
		}
		mode, hasMode := row["mode"].(string)
		if !ValidTemplateText(value) {
			return false
		}
		switch kind {
		case "variable":
			if hasMode || !templateVariableName.MatchString(target) {
				return false
			}
		case "label":
			if hasMode || !dockerName.Valid(target) || strings.HasPrefix(target, "net.unraid.docker.") ||
				strings.HasPrefix(target, "io.github.lrvy.unraid-cli.") || strings.HasPrefix(target, "com.docker.") {
				return false
			}
		case "port":
			if !templatePort(target) || !templatePort(value) {
				return false
			}
			if mode == "" {
				mode = "tcp"
			}
		case "path":
			if mode != "" && mode != "rw" && mode != "ro" || !templateMountPath(target) || !templateHostPath(value) {
				return false
			}
			if mode == "" {
				mode = "rw"
			}
		case "device":
			// Value is either the host device path or Docker's
			// host:container[:perm] mapping; the template Mode carries the
			// container-side permissions.
			hostPath := value
			if mapped, containerPath, perm, hasMapping := parseDeviceMapping(value); hasMapping {
				// A mapping names the container path too; reject a bare
				// permission suffix so '/dev/dri:bad' cannot pass as a path.
				if !strings.HasPrefix(containerPath, "/") || perm != "" && perm != "rw" && perm != "r" && perm != "w" && perm != "m" && perm != "rwm" {
					return false
				}
				hostPath = mapped
			}
			if !templateDevicePath(target) || !templateDevicePath(hostPath) {
				return false
			}
			if mode == "" {
				mode = "rwm"
			}
		}
		key := [3]string{kind, target, mode}
		if seen[key] {
			return false
		}
		seen[key] = true
	}
	return true
}

// parseDeviceMapping splits Docker's host:container[:perm] device value.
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

func templateMountPath(s string) bool {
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

func templateHostPath(s string) bool { return templateMountPath(s) }

func templateDevicePath(s string) bool { return templateMountPath(s) }

// ValidTemplateText accepts text the WebGUI can read without stripping markup
// or interpreting a second layer of HTML entities.
func ValidTemplateText(s string) bool {
	return len(s) <= 16384 && utf8.ValidString(s) && !strings.ContainsAny(s, "<>\ufffe\uffff") && html.UnescapeString(s) == s && strings.IndexFunc(s, unicode.IsControl) < 0
}
