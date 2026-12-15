package adapters

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"net/url"
	"regexp"
	"strings"

	"github.com/lrvy/unraid-cli/internal/disk"
)

type checkedLanguage struct {
	TemplateURL string
	LanguageURL string
	Version     string
}

// The 7.4.1 language helper puts TemplateURL directly into its wget command.
// Permit a plain HTTPS URL with a literal URL path when invoking that helper.
var languageFetchURL = regexp.MustCompile(`^https://[A-Za-z0-9.:%/_~+-]+$`)

// PHP SimpleXML and Go can select different values from a repeated element.
func readLanguageMetadata(doc []byte, id string) (checkedLanguage, error) {
	var raw struct{ LanguagePack, TemplateURL, LanguageURL, Version []string }
	if xml.Unmarshal(doc, &raw) != nil || len(raw.LanguagePack) != 1 || id != "lang-"+raw.LanguagePack[0] || len(raw.TemplateURL) > 1 || len(raw.LanguageURL) > 1 || len(raw.Version) > 1 {
		return checkedLanguage{}, errTarget
	}
	var m checkedLanguage
	if len(raw.TemplateURL) == 1 {
		m.TemplateURL = raw.TemplateURL[0]
	}
	if len(raw.LanguageURL) == 1 {
		m.LanguageURL = raw.LanguageURL[0]
	}
	if len(raw.Version) == 1 {
		m.Version = raw.Version[0]
	}
	return m, nil
}

func releaseLanguage(doc []byte, id string) (checkedLanguage, error) {
	m, e := readLanguageMetadata(doc, id)
	if e != nil || !pluginRelease.MatchString(m.Version) || !languageHTTPS(m.TemplateURL) {
		return checkedLanguage{}, errTarget
	}
	if !strings.HasSuffix(m.TemplateURL, ".xml") {
		return checkedLanguage{}, errTarget
	}
	return m, nil
}

func languageHTTPS(raw string) bool {
	u, e := url.Parse(raw)
	return len(raw) <= 2048 && languageFetchURL.MatchString(raw) && e == nil && u.Hostname() != "" && u.Path != "" && u.Path != "/"
}

func (n NativeSoftware) languageCheckSource(id string) (checkedLanguage, string, error) {
	pack, err := n.installedLanguage(id)
	if err != nil || pack.Source != "registered" {
		return checkedLanguage{}, "", errTarget
	}
	cur, err := regular(n.path(installed + "/" + id + ".xml"))
	if err != nil {
		return checkedLanguage{}, "", err
	}
	old, err := releaseLanguage(cur, id)
	return old, disk.Hash(cur), err
}

func (n NativeSoftware) CheckLanguage(ctx context.Context, id string) (Fields, error) {
	if err := authorize(ctx, "software.language.check_updates", "plugin:"+id); err != nil {
		return Fields{}, err
	}
	old, _, err := n.languageCheckSource(id)
	cache := n.path("/tmp/plugins/" + id + ".xml")
	if err != nil || protectedPluginCache(cache) != nil {
		return Fields{}, ErrNotApplied
	}
	if _, err = n.Tool.run(ctx, languageManager, "check", strings.TrimPrefix(id, "lang-")); err != nil {
		return Fields{}, err
	}
	doc, err := regular(cache)
	if err != nil {
		return Fields{}, err
	}
	next, err := releaseLanguage(doc, id)
	if err != nil || next.TemplateURL != old.TemplateURL {
		return Fields{}, errTarget
	}
	return Fields{map[string]string{"id": id, "installed": old.Version, "available": next.Version, "sha256": disk.Hash(doc)}}, nil
}

type languageUpdate struct {
	currentXML, currentZIP, nextXML, nextZIP []byte
	generation                               string
}

func (n NativeSoftware) languageUpdateInputs(id string) (u languageUpdate, err error) {
	u.nextXML, u.nextZIP, err = n.languageInputs(id)
	if err != nil {
		return u, err
	}
	pack, err := n.installedLanguage(id)
	if err != nil || pack.Source != "registered" {
		return u, errTarget
	}
	u.currentXML, err = regular(n.path(installed + "/" + id + ".xml"))
	if err != nil {
		return u, err
	}
	old, err := releaseLanguage(u.currentXML, id)
	if err != nil {
		return u, err
	}
	next, err := releaseLanguage(u.nextXML, id)
	if err != nil || next.Version <= old.Version || next.TemplateURL != old.TemplateURL {
		return u, errTarget
	}
	cache, err := regular(n.path("/tmp/plugins/" + id + ".xml"))
	if err != nil || !bytes.Equal(cache, u.nextXML) {
		return u, errTarget
	}
	u.currentZIP, err = regular(n.path(installed + "/dynamix/" + id + ".zip"))
	if err != nil {
		return u, err
	}
	previous, err := languageFiles(u.currentZIP)
	if err != nil {
		return u, err
	}
	if err = n.ownedLanguageFiles(pack, previous); err != nil {
		return u, err
	}
	if _, err = languageFiles(u.nextZIP); err != nil {
		return u, err
	}
	u.generation = hash(strings.Join([]string{id, disk.Hash(u.currentXML), disk.Hash(u.currentZIP), disk.Hash(u.nextXML), disk.Hash(u.nextZIP)}, ":"))
	return u, nil
}

func (n NativeSoftware) updateLanguage(ctx context.Context, id string) (Reference, error) {
	u, err := n.languageUpdateInputs(id)
	if err != nil {
		return Reference{}, ErrNotApplied
	}
	// Native install processes an existing ZIP, updates the language tree,
	// copies the XML to flash and registers it. Native "update" always removes
	// the ZIP and fetches the URL again. Use install with the approved bytes.
	archive := n.path(installed + "/dynamix/" + id + ".zip")
	if err = disk.Write(archive, u.nextZIP); err != nil {
		return Reference{}, err
	}
	ref, err := n.installLanguage(ctx, id)
	if err == nil {
		files, verifyErr := languageFiles(u.nextZIP)
		if verifyErr != nil || n.ownedLanguageFiles(LanguagePack{Locale: strings.TrimPrefix(id, "lang-")}, files) != nil {
			return Reference{}, errTarget
		}
		return ref, nil
	}
	// Restore the previous boot pair if the manager failed before publishing
	// the new XML. Preserve a concurrent local administrator change.
	xmlOnDisk, xe := regular(n.path(installed + "/" + id + ".xml"))
	zipOnDisk, ze := regular(archive)
	if xe == nil && ze == nil && bytes.Equal(xmlOnDisk, u.currentXML) && bytes.Equal(zipOnDisk, u.nextZIP) {
		if e := disk.Write(archive, u.currentZIP); e != nil {
			return Reference{}, errors.Join(err, e)
		}
	}
	// Receipt status remains unknown until the runtime data can be inspected.
	return Reference{}, errTarget
}
