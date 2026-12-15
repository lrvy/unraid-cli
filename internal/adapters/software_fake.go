package adapters

import (
	"context"
	"slices"
	"strings"

	"github.com/lrvy/unraid-cli/internal/catalog"
)

func (f FakeSoftware) PluginInventory(ctx context.Context, id string) (PluginInventory, error) {
	v, e := f.Plugins(ctx, id)
	if e != nil {
		return PluginInventory{}, e
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	out := PluginInventory{v.Items, map[string]string{}}
	for _, name := range v.Items {
		out.Versions[name] = f.Versions["plugin:"+name]
	}
	return out, nil
}
func (f FakeSoftware) PluginVersion(ctx context.Context, action, key, raw string) (string, error) {
	if action == nextbootAction {
		defer f.locked("nextbootVersion")()
		id, ok := strings.CutPrefix(key, "plugin:")
		if !ok || !f.Installed[id] {
			return "", errTarget
		}
		return hash(f.Versions[key] + ":" + raw + ":" + f.Nextboot[id].SHA256), nil
	}
	if action == localLanguageAdd || action == localLanguageRemove {
		defer f.locked("version")()
		id := strings.TrimPrefix(key, "plugin:")
		if !languageID.MatchString(id) || id == "lang-en_US" || action == localLanguageRemove && !f.localLanguages[id] || f.Installed[id] && !f.localLanguages[id] {
			return "", errTarget
		}
		return hash(f.Versions[key] + ":" + id), nil
	}
	if catalog.SoftwareUpdateCheck(action) {
		defer f.locked("version")()
		id := strings.TrimPrefix(key, "plugin:")
		if !f.Installed[id] || f.Versions[key] == "" {
			return "", errTarget
		}
		return hash(f.Versions[key] + ":" + f.Versions[action+":"+id]), nil
	}
	return f.Version(ctx, key)
}
func (f FakeSoftware) ChangePlugin(ctx context.Context, action, id, raw string) (Reference, error) {
	if e := authorize(ctx, action, "plugin:"+id); e != nil {
		return Reference{}, e
	}
	defer f.locked("changePlugin")()
	if action == nextbootAction {
		return Reference{}, ErrNotApplied
	}
	return f.change("plugin:"+id, func() {
		if action == localLanguageAdd || action == localLanguageRemove {
			f.localLanguages[id] = action == localLanguageAdd
		}
		f.Installed[id] = action != "software.language.remove" && action != localLanguageRemove && action != "software.plugins.remove_selected"
	})
}
func (f FakeSoftware) CheckLanguage(ctx context.Context, id string) (Fields, error) {
	return f.checkUpdates(ctx, "software.language.check_updates", id)
}
func (f FakeSoftware) CheckPlugin(ctx context.Context, id string) (Fields, error) {
	return f.checkUpdates(ctx, "software.plugin.check_updates", id)
}
func (f FakeSoftware) checkUpdates(ctx context.Context, action, id string) (Fields, error) {
	defer f.locked("checkPlugin")()
	if err := authorize(ctx, action, "plugin:"+id); err != nil {
		return Fields{}, err
	}
	if !f.Installed[id] {
		return Fields{}, errTarget
	}
	digest := hash(id + ":2")
	f.Versions[action+":"+id] = digest
	return Fields{map[string]string{"id": id, "installed": f.Versions["plugin:"+id], "available": "2", "sha256": digest}}, nil
}
func (f FakeSoftware) osGeneration(action string, selected []PreparedOSRelease) (generation, intent string, err error) {
	boot, installed, target := f.Versions["host"], f.OS["installed"], f.OS["target"]
	if target == "" {
		return "", "", ErrNotApplied
	}
	base := hash(boot + ":" + installed + ":" + target)
	if len(selected) == 0 {
		return base, boot + ":" + target, nil
	}
	if len(selected) != 1 || action != osApplyAction {
		return "", "", ErrNotApplied
	}
	release := selected[0]
	registration := f.Versions["os-registration"]
	if !release.valid() || target != release.Version || target == installed || f.OS["candidate_sha256"] != release.PluginSHA256 ||
		registration == "" || f.OS["prepared_registration"] != f.osPreparedSubject(release.Version, release.ReleaseSHA256, release.PluginSHA256) {
		return "", "", ErrNotApplied
	}
	gen := release.generation(base, registration)
	return gen, "os-selected:" + boot + ":" + target + ":" + gen, nil
}

func (f FakeSoftware) OSVersion(ctx context.Context, action string, selected ...PreparedOSRelease) (string, error) {
	if len(selected) > 0 && authorize(ctx, action, "host") != nil {
		return "", ErrNotApplied
	}
	defer f.locked("version")()
	gen, _, err := f.osGeneration(action, selected)
	return gen, err
}
func (f FakeSoftware) OSIntent(ctx context.Context, action, expected string, selected ...PreparedOSRelease) (Reference, error) {
	if e := authorize(ctx, action, "host"); e != nil {
		return Reference{}, e
	}
	defer f.locked("osIntent")()
	gen, intent, err := f.osGeneration(action, selected)
	if err != nil || expected == "" || gen != expected {
		return Reference{}, ErrNotApplied
	}
	return Reference{Ref: intent}, nil
}
func (f FakeSoftware) OSChange(ctx context.Context, action, intent string, selected ...PreparedOSRelease) (Reference, error) {
	if e := authorize(ctx, action, "host"); e != nil {
		return Reference{}, e
	}
	defer f.locked("osChange")()
	_, current, err := f.osGeneration(action, selected)
	if err != nil || intent != current {
		return Reference{}, ErrNotApplied
	}
	return Reference{Ref: StagedOSReference(intent)}, ErrOSRebootPending
}
func (f FakeSoftware) OSVerify(ctx context.Context, ref string) (bool, error) {
	defer f.locked("osVerify")()
	if strings.HasPrefix(ref, "os-selected:") {
		return false, nil
	}
	boot, v, ok := strings.Cut(ref, ":")
	if boot == "os" {
		boot, v, ok = strings.Cut(v, ":")
		v, _, _ = strings.Cut(v, ":")
	}
	if !ok {
		return false, errTarget
	}
	if f.Versions["host"] == boot {
		return false, nil
	}
	if v != f.OS["installed"] {
		return false, errTarget
	}
	return true, nil
}

func (f FakeSoftware) CommunitySearch(ctx context.Context, id, term string) (List[CommunityApp], error) {
	defer f.locked("communitySearch")()
	var out = List[CommunityApp]{Items: []CommunityApp{}}
	for key, v := range f.Versions {
		if app, ok := strings.CutPrefix(key, "package:"); ok && (id == "" || id == app) && strings.Contains(v, term) {
			out.Items = append(out.Items, CommunityApp{ID: app, Name: v, Kind: "container"})
		}
	}
	return out, nil
}
func (f FakeSoftware) CommunityVersion(ctx context.Context, id string) (string, error) {
	return f.Version(ctx, "package:"+id)
}
func (f FakeSoftware) CommunityInstall(ctx context.Context, id string) (Reference, error) {
	if e := authorize(ctx, "software.community_apps.install", "package:"+id); e != nil {
		return Reference{}, e
	}
	defer f.locked("communityInstall")()
	return f.change("package:"+id, func() { f.Installed["package:"+id] = true })
}

func (f FakeSoftware) Languages(ctx context.Context, id string) (List[LanguagePack], error) {
	defer f.locked("languages")()
	out := List[LanguagePack]{Items: []LanguagePack{}}
	for key, ok := range f.Installed {
		if ok && languageID.MatchString(key) && (id == "" || id == key) {
			source := "registered"
			if f.localLanguages[key] {
				source = "local"
			}
			out.Items = append(out.Items, LanguagePack{key, strings.TrimPrefix(key, "lang-"), f.Versions["plugin:"+key], source})
		}
	}
	slices.SortFunc(out.Items, func(a, b LanguagePack) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}

func (f FakeSoftware) InactivePlugins(_ context.Context, id, state string) (List[InactivePlugin], error) {
	defer f.locked("inactivePlugins")()
	out := List[InactivePlugin]{Items: []InactivePlugin{}}
	for name, digest := range f.Configs["archive:"+state] {
		if id == "" || id == name {
			out.Items = append(out.Items, InactivePlugin{name, state, digest})
		}
	}
	slices.SortFunc(out.Items, func(l, r InactivePlugin) int { return strings.Compare(l.ID, r.ID) })
	return out, nil
}

func (f FakeSoftware) InactiveVersion(_ context.Context, id, state, digest string) (string, error) {
	defer f.locked("version")()
	if f.Configs["archive:"+state][id] != digest || f.Installed[id] {
		return "", errTarget
	}
	return hash(state + ":" + id + ":" + digest), nil
}

func (f FakeSoftware) DeleteInactive(ctx context.Context, id, state, digest string) (Reference, error) {
	if err := authorize(ctx, "software.plugin.inactive.delete", "plugin:"+id); err != nil {
		return Reference{}, err
	}
	defer f.locked("deleteInactive")()
	archive := f.Configs["archive:"+state]
	if archive[id] != digest || f.Installed[id] {
		return Reference{}, ErrNotApplied
	}
	delete(archive, id)
	return Reference{Ref: "removed:" + state + ":" + id + ":" + digest}, nil
}

func (f FakeSoftware) StageNextboot(ctx context.Context, id, target, expected string) (Reference, error) {
	if err := authorize(ctx, nextbootAction, "plugin:"+id); err != nil {
		return Reference{}, err
	}
	defer f.locked("changePlugin")()
	key := "plugin:" + id
	if !f.Installed[id] || f.Fail[key] || expected != hash(f.Versions[key]+":"+target+":"+f.Nextboot[id].SHA256) {
		return Reference{}, ErrNotApplied
	}
	if f.Nextboot == nil {
		f.Nextboot = make(map[string]NextbootPlugin)
	}
	item := NextbootPlugin{id, "2", hash(id + ":2")}
	f.Nextboot[id] = item
	if target == "" {
		target = "7.4.1"
	}
	return nextbootProof(item, target, nil), nil
}
