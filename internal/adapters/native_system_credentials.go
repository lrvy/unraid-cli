package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"github.com/lrvy/unraid-cli/internal/catalog"
	"github.com/lrvy/unraid-cli/internal/disk"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
)

type agentTemplate struct {
	Name      string `xml:"Name"`
	Script    string `xml:"Script"`
	Variables []struct {
		Key     string `xml:",chardata"`
		Default string `xml:"Default,attr"`
	} `xml:"Variables>Variable"`
}

func (n NativeSystem) notificationTemplate(id string) (agentTemplate, string, error) {
	var empty agentTemplate
	dir := n.path("/usr/local/emhttp/plugins/dynamix/agents")
	ds, e := os.ReadDir(dir)
	if e != nil {
		return empty, "", e
	}
	for _, d := range ds {
		if !d.Type().IsRegular() || !strings.HasSuffix(d.Name(), ".xml") {
			continue
		}
		b, e := systemFile(filepath.Join(dir, d.Name()), 256<<10)
		if e != nil {
			return empty, "", e
		}
		var tpl agentTemplate
		if xml.Unmarshal(b, &tpl) != nil || strings.ReplaceAll(tpl.Name, " ", "_") != id {
			continue
		}
		if strings.Count(tpl.Script, "{0}") != 1 || len(tpl.Variables) == 0 {
			return empty, "", errTarget
		}
		return tpl, disk.Hash(b), nil
	}
	return empty, "", errTarget
}

var scriptVariable = regexp.MustCompile("^[A-Z_][A-Z0-9_]*$")
var notifySymbol = regexp.MustCompile("\\\\\\$(EVENT|SUBJECT|TIMESTAMP|DESCRIPTION|IMPORTANCE|CONTENT|LINK)\\b")

// Some upstream templates use unquoted shell variables in curl's argv.
// Validate an endpoint as one HTTP URL and never accept injected options.
func validAgentField(key, value string) bool {
	if strings.IndexFunc(value, unicode.IsControl) >= 0 {
		return false
	}
	if strings.HasPrefix(value, "-") {
		return false
	}
	for _, word := range strings.Fields(value) {
		if strings.HasPrefix(word, "-") {
			return false
		}
	}
	switch key {
	case "WEBH_URL", "PUSHURL", "SERVER_URL", "CALLBACKURL", "SERVER_ICON":
		if value == "none" && (key == "SERVER_ICON" || key == "CALLBACKURL") {
			return true
		}
		u, e := url.Parse(value)
		return e == nil && u.Hostname() != "" && u.User == nil && (u.Scheme == "http" || u.Scheme == "https") && strings.IndexFunc(value, unicode.IsSpace) < 0
	}
	return true
}
func renderAgent(tpl agentTemplate, secret string) ([]byte, error) {
	var provided map[string]string
	if len(secret) > 32<<10 || json.Unmarshal([]byte(secret), &provided) != nil || provided == nil {
		return nil, errTarget
	}
	var lines []string
	for _, def := range tpl.Variables {
		key := strings.TrimSpace(def.Key)
		if !scriptVariable.MatchString(key) {
			return nil, errTarget
		}
		v, ok := provided[key]
		if !ok {
			v = def.Default
		}
		delete(provided, key)
		if ok && !validAgentField(key, v) {
			return nil, errTarget
		}
		if len(v) > 4096 || strings.ContainsAny(v, "\x00\r\n") {
			return nil, errTarget
		}
		quoted := strings.NewReplacer("\\", "\\\\", "$", "\\$", "`", "\\`", "\"", "\\\"").Replace(v)
		if key == "TITLE" || key == "MESSAGE" {
			quoted = notifySymbol.ReplaceAllStringFunc(quoted, func(s string) string { return strings.TrimPrefix(s, "\\") })
		}
		lines = append(lines, key+"=\""+quoted+"\"")
	}
	if len(provided) != 0 {
		return nil, errTarget
	}
	return []byte(strings.TrimSpace(strings.Replace(tpl.Script, "{0}", strings.Join(lines, "\n"), 1)) + "\n"), nil
}
func (n NativeSystem) configureAgent(ctx context.Context, v map[string]string, secret string) (Reference, error) {
	tpl, _, e := n.notificationTemplate(v["agent"])
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	b, e := renderAgent(tpl, secret)
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	base := n.path("/boot/config/plugins/dynamix/notifications")
	name := v["agent"] + ".sh"
	active := filepath.Join(base, "agents", name)
	inactive := filepath.Join(base, "agents-disabled", name)
	state, _, e := n.agentState(v)
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	p := inactive
	if state {
		p = active
	}
	// The rendered agent script carries the credential in plain text. Publish
	// it owner-only; a filesystem that cannot enforce 0600 (FAT /boot) fails
	// closed instead of leaving the secret readable by other users (P1#10).
	if e := disk.WriteOwned(p, b, 0600, os.Geteuid(), os.Getegid()); e != nil {
		return Reference{}, e
	}
	ref, e := n.updateAgent(ctx, v)
	if e != nil {
		return Reference{}, e
	}
	p = inactive
	if v["enabled"] == "yes" {
		p = active
	}
	actual, e := systemFile(p, 1<<20)
	if e != nil || !bytes.Equal(actual, b) {
		return Reference{}, errTarget
	}
	return ref, nil
}
func (n NativeSystem) encodeSMTP(ctx context.Context, pw string) (string, error) {
	if n.encodePassword != nil {
		return n.encodePassword(ctx, pw)
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	// Invoke Unraid's encoding helper with the credential only on standard input.
	const code = "require '/usr/local/emhttp/webGui/include/Encryption.php';echo base64_encrypt(stream_get_contents(STDIN));"
	cmd := exec.CommandContext(ctx, "/usr/bin/php", "-d", "short_open_tag=1", "-r", code)
	cmd.Stdin = strings.NewReader(pw)
	buf := &capped{limit: 16 << 10}
	cmd.Stdout = buf
	if e := cmd.Run(); e != nil || buf.truncated {
		return "", errTarget
	}
	encoded := buf.buf.String()
	if !regexp.MustCompile("^[a-zA-Z0-9=_-]+$").MatchString(encoded) {
		return "", errTarget
	}
	return encoded, nil
}
func (n NativeSystem) ManageSecret(ctx context.Context, id string, v map[string]string, secret string) (Reference, error) {
	if e := authorize(ctx, id, "host"); e != nil {
		return Reference{}, e
	}
	if !catalog.SystemSettingsValid(id, v) || v["credential_ref"] == "" || secret == "" {
		return Reference{}, ErrNotApplied
	}
	switch id {
	case "system.notifications.agents.update":
		systemConfigLock.Lock()
		defer systemConfigLock.Unlock()
		return n.configureAgent(ctx, v, secret)
	case "system.smtp.update":
		if len(secret) > 4096 || strings.ContainsAny(secret, "\x00\r\n") {
			return Reference{}, ErrNotApplied
		}
		return n.updateSettings(ctx, id, v, secret)
	default:
		return Reference{}, ErrNotApplied
	}
}
func (f FakeSystem) ManageSecret(ctx context.Context, id string, v map[string]string, secret string) (Reference, error) {
	if secret == "" || v["credential_ref"] == "" || !catalog.SystemSettingsValid(id, v) {
		return Reference{}, ErrNotApplied
	}
	if e := authorize(ctx, id, "host"); e != nil {
		return Reference{}, e
	}
	defer f.locked(id)()
	if f.SystemSettings == nil {
		f.SystemSettings = map[string]map[string]string{}
	}
	f.SystemSettings[id] = map[string]string{"configured": "yes"}
	return f.change("host", func() {})
}
func (n NativeSystem) agentUnconfigured(v map[string]string) (bool, string, error) {
	if v["credential_ref"] == "" {
		return false, "", fs.ErrNotExist
	}
	_, sig, e := n.notificationTemplate(v["agent"])
	if e != nil {
		return false, "", errors.New("agent definition unavailable")
	}
	return false, "template:" + sig, nil
}
