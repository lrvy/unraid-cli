package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

const tailscaleInstall = "network.tailscale.install"
const tailscalePluginURL = "https://raw.githubusercontent.com/unraid/unraid-tailscale/main/plugin/tailscale.plg"
const tailscaleCLI = "/usr/local/emhttp/plugins/tailscale/bin/tailscale"

var tailscaleArchive = regexp.MustCompile(`^tailscale_([0-9]+\.[0-9]+\.[0-9]+)_amd64\.tgz$`)
var tailscaleSHA256 = regexp.MustCompile(`^[a-f0-9]{64}$`)

type tailscaleRelease struct {
	manifest   []byte
	version    string
	daemon     string
	registered bool
}

func parseTailscaleRelease(b []byte) (tailscaleRelease, error) {
	var release tailscaleRelease
	m, err := parsePlugin(b)
	if err != nil || m.Name != "tailscale" || m.Source != tailscalePluginURL {
		return release, errTarget
	}
	var payload struct {
		Files []struct {
			Name   string `xml:"Name,attr"`
			URL    string `xml:"URL"`
			SHA256 string `xml:"SHA256"`
		} `xml:"FILE"`
	}
	if err := xml.Unmarshal(b, &payload); err != nil {
		return release, errTarget
	}
	utils := "unraid-tailscale-utils-" + m.Version + "-noarch-1.txz"
	foundUtils := false
	for _, file := range payload.Files {
		if file.URL == "" {
			continue
		}
		base := filepath.Base(file.Name)
		if file.Name != "/boot/config/plugins/tailscale/"+base || !tailscaleSHA256.MatchString(file.SHA256) {
			return release, errTarget
		}
		switch {
		case base == utils && file.URL == "https://github.com/unraid/unraid-tailscale/releases/download/"+m.Version+"/"+utils && !foundUtils:
			foundUtils = true
		case tailscaleArchive.MatchString(base) && file.URL == "https://pkgs.tailscale.com/stable/"+base && release.daemon == "":
			release.daemon = tailscaleArchive.FindStringSubmatch(base)[1]
		default:
			return release, errTarget
		}
	}
	if !foundUtils || release.daemon == "" {
		return release, errTarget
	}
	release.manifest = b
	release.version = m.Version
	return release, nil
}

func (n NativeNetwork) tailscaleSoftware() NativeSoftware {
	return NativeSoftware{Approved: n.approved, Root: n.root, Tool: n.run}
}

func (n NativeNetwork) inspectTailscale() (tailscaleRelease, error) {
	sw := n.tailscaleSoftware()
	_, b, err := sw.manifest("tailscale")
	if err != nil {
		return tailscaleRelease{}, err
	}
	r, err := parseTailscaleRelease(b)
	if err != nil {
		return r, err
	}
	// The stable PLG removes other branches while installing. The stable
	// installation grant must never also remove a preview/trunk registration.
	for _, name := range []string{"tailscale-preview.plg", "tailscale-trunk.plg"} {
		for _, dir := range []string{installed, registered} {
			if _, err := os.Lstat(n.path(filepath.Join(dir, name))); !errors.Is(err, os.ErrNotExist) {
				return r, errTarget
			}
		}
	}
	actual, err := sw.registration("tailscale")
	if err == nil {
		if !bytes.Equal(actual, r.manifest) {
			return r, errTarget
		}
		r.registered = true
		return r, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return r, err
	}
	// An incomplete registration can be repaired separately. Do not overwrite
	// installed scripts, a broken symlink, or a pending boot manifest.
	for _, path := range []string{installed + "/tailscale.plg", registered + "/tailscale.plg", "/usr/local/emhttp/plugins/tailscale", "/usr/local/sbin/tailscale", "/usr/local/sbin/tailscaled"} {
		if _, err := os.Lstat(n.path(path)); !errors.Is(err, os.ErrNotExist) {
			return r, errTarget
		}
	}
	return r, nil
}

func (n NativeNetwork) TailscaleVersion(context.Context) (string, error) {
	r, err := n.inspectTailscale()
	if err != nil {
		return "", err
	}
	prefix := "absent:"
	if r.registered {
		prefix = "registered:"
	}
	return prefix + hash(string(r.manifest)), nil
}

func (n NativeNetwork) tailscaleStatus(ctx context.Context, r tailscaleRelease) (Reference, error) {
	sw := n.tailscaleSoftware()
	actual, err := sw.registration("tailscale")
	if err != nil || !bytes.Equal(actual, r.manifest) {
		return Reference{}, errTarget
	}
	logName := "unraid-tailscale-utils-" + r.version + "-noarch-1"
	log, err := file(n.path("/var/log/packages/" + logName))
	if err != nil {
		return Reference{}, err
	}
	first, _, _ := strings.Cut(log, "\n")
	if !slices.Equal(strings.Fields(first), []string{"PACKAGE", "NAME:", logName}) {
		return Reference{}, errTarget
	}
	out, err := n.run.run(ctx, tailscaleCLI, "status", "--json", "--peers=false")
	if err != nil {
		return Reference{}, err
	}
	var state struct{ Version, BackendState string }
	if json.Unmarshal([]byte(out), &state) != nil {
		return Reference{}, errTarget
	}
	version, _, _ := strings.Cut(state.Version, "-")
	if version != r.daemon || !slices.Contains([]string{"NeedsLogin", "NeedsMachineAuth", "Stopped", "Running"}, state.BackendState) {
		return Reference{}, errTarget
	}
	return Reference{Ref: "tailscale:" + r.version + ":" + hash(string(actual)) + ":" + r.daemon + ":" + state.BackendState}, nil
}

func (n NativeNetwork) InstallTailscale(ctx context.Context) (Reference, error) {
	if err := authorize(ctx, tailscaleInstall, "host"); err != nil {
		return Reference{}, err
	}
	r, err := n.inspectTailscale()
	if err != nil {
		return Reference{}, errors.Join(ErrNotApplied, err)
	}
	if !r.registered {
		// The manager checks both payload digests. Stage the approved bytes
		// so another process changing the original path cannot replace them.
		sw := n.tailscaleSoftware()
		installCtx, cancelInstall := context.WithTimeout(ctx, 5*time.Minute)
		err = sw.stageManifest(installCtx, "tailscale.plg", r.manifest, pluginTool)
		cancelInstall()
		if err != nil {
			return Reference{}, err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for {
		if ref, err := n.tailscaleStatus(ctx, r); err == nil {
			return ref, nil
		}
		select {
		case <-ctx.Done():
			return Reference{}, ctx.Err()
		case <-tick.C:
		}
	}
}
