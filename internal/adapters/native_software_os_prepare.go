package adapters

import (
	"context"
	"strings"
)

const osPrepareAction = "software.os_update.prepare"

// An explicit version selects the Account callback flow. A digest alone selects
// the release advertised as eligible by the current WebGUI check.
type OSReleaseSelection struct{ SHA256, Version string }

type osPreparePlan struct {
	identity   string
	version    string
	generation string
	cache      softwareCacheSnapshot
}

func (n NativeSoftware) osPLGCache() softwareCacheEntry {
	return softwareCacheEntry{n, "plugins", "unRAIDServer.plg"}
}

// Bind a locally selected release to the healthy running OS, its current
// publisher report, the local registration and the exact cache being replaced.
// Planning never sends a key or a request to the release service.
func (n NativeSoftware) osPreparePlan(ctx context.Context, selection OSReleaseSelection) (osPreparePlan, error) {
	var plan osPreparePlan
	if e := authorize(ctx, osPrepareAction, "host"); e != nil {
		return plan, e
	}
	if !validPublisherSHA(selection.SHA256) {
		return plan, ErrNotApplied
	}
	_, installed, e := n.osBoot()
	if e != nil {
		return plan, ErrNotApplied
	}
	values := map[string]string{"installed": installed}
	status := n.guiReleaseStatus(ctx, values)
	plan.version = selection.Version
	if plan.version == "" {
		if status != "update_available" || values["report_eligible"] != "true" || values["report_sha256"] != selection.SHA256 {
			return plan, ErrNotApplied
		}
		plan.version = values["report_version"]
	} else if values["report_version"] == plan.version && (values["report_eligible"] == "false" || values["report_sha256"] != "" && values["report_sha256"] != selection.SHA256) {
		return plan, ErrNotApplied
	}
	current, _, e := n.guiReleaseIdentity(installed)
	if e != nil || !validPublisherVersion(plan.version) || plan.version == installed || plan.version == current {
		return plan, ErrNotApplied
	}
	plan.identity, e = n.osPublisherIdentity()
	if e != nil || plan.identity == "" {
		return plan, ErrNotApplied
	}
	plan.cache, e = n.osPLGCache().read()
	if e != nil {
		return plan, ErrNotApplied
	}
	generation := "account-selection"
	if selection.Version == "" {
		generation, e = n.OSRefreshVersion(ctx)
		if e != nil {
			return plan, ErrNotApplied
		}
	}
	plan.generation = hash(strings.Join([]string{generation, plan.version, selection.SHA256, plan.identity, plan.cache.generation}, "\x00"))
	return plan, nil
}

func (n NativeSoftware) OSPrepareVersion(ctx context.Context, selection OSReleaseSelection) (string, error) {
	plan, e := n.osPreparePlan(ctx, selection)
	return plan.generation, e
}

func (n NativeSoftware) PrepareOS(ctx context.Context, selection OSReleaseSelection, expected string) (Reference, error) {
	return n.prepareOS(ctx, selection, expected, n.osPublisherManifest)
}

// Recheck the complete plan after the network operation. Only a whole PLG
// received from the publisher may replace this one stock cache entry.
func (n NativeSoftware) prepareOS(ctx context.Context, selection OSReleaseSelection, expected string, resolve func(context.Context, string, string, string) (OSPublisherRelease, error)) (Reference, error) {
	plan, e := n.osPreparePlan(ctx, selection)
	if e != nil || expected == "" || plan.generation != expected {
		return Reference{}, ErrNotApplied
	}
	release, e := resolve(ctx, plan.identity, plan.version, selection.SHA256)
	if e != nil || release.Version != plan.version || release.ZipSHA256 != selection.SHA256 || len(release.Manifest) == 0 || len(release.Manifest) > maxManifest || hash(string(release.Manifest)) != release.ManifestSHA256 {
		return Reference{}, ErrNotApplied
	}
	check, e := n.osPreparePlan(ctx, selection)
	if e != nil || check.generation != expected {
		return Reference{}, ErrNotApplied
	}
	if e = n.rememberPublisherRelease(plan.identity, plan.version, selection.SHA256, release.ManifestSHA256); e != nil {
		return Reference{}, ErrNotApplied
	}
	if e = n.osPLGCache().commit(plan.cache, release.Manifest, false); e != nil {
		return Reference{}, e
	}
	version, manifestSHA, e := n.osCandidate(ctx)
	if e != nil || version != release.Version || manifestSHA != release.ManifestSHA256 {
		return Reference{}, errTarget
	}
	return Reference{Ref: "os-release-plg:" + version + ":" + manifestSHA, Values: map[string]string{"version": version, "release_sha256": selection.SHA256, "plugin_sha256": manifestSHA}}, nil
}
