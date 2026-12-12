package adapters

import (
	"archive/zip"
	"io"
	"regexp"
	"slices"
	"strings"
)

// PreparedOSRelease comes from the caller's successful local prepare run.
// HTTP clients can select the run but cannot supply its release details.
type PreparedOSRelease struct {
	RequestID, Version, ReleaseSHA256, PluginSHA256 string
}

var preparedRequestUUID = regexp.MustCompile(`^[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[1-5][0-9A-Fa-f]{3}-[89ABab][0-9A-Fa-f]{3}-[0-9A-Fa-f]{12}$`)

func (p PreparedOSRelease) valid() bool {
	return preparedRequestUUID.MatchString(p.RequestID) && validPublisherVersion(p.Version) && validPublisherSHA(p.ReleaseSHA256) && validPublisherSHA(p.PluginSHA256)
}

func (p PreparedOSRelease) generation(base, identity string) string {
	return hash(strings.Join([]string{base, identity, p.RequestID, p.Version, p.ReleaseSHA256, p.PluginSHA256}, "\x00"))
}

// StagedOSReference enables post-reboot verification after stock staging and
// independent verification of every boot image. Older receipts keep their format.
func StagedOSReference(intent string) string {
	if value, ok := strings.CutPrefix(intent, "os-selected:"); ok {
		return "os:" + value
	}
	return intent
}

// Read the release's own sidecars from the SHA-256-verified ZIP. Pairing
// these digests with the real staged files prevents a self-consistent but
// different image/sidecar pair on /boot from confirming the selection.
func preparedOSImages(path, version string) (string, error) {
	z, err := zip.OpenReader(path)
	if err != nil {
		return "", errTarget
	}
	defer z.Close()
	files := make(map[string]*zip.File)
	for _, entry := range z.File {
		if entry.Name != "changes.txt" && !slices.Contains(osBootImages, strings.TrimSuffix(entry.Name, ".sha256")) {
			continue
		}
		if files[entry.Name] != nil || !entry.Mode().IsRegular() || entry.UncompressedSize64 == 0 {
			return "", errTarget
		}
		files[entry.Name] = entry
	}
	prefix := func(name string, limit int64) ([]byte, error) {
		entry := files[name]
		if entry == nil {
			return nil, errTarget
		}
		in, err := entry.Open()
		if err != nil {
			return nil, err
		}
		defer in.Close()
		return io.ReadAll(io.LimitReader(in, limit))
	}
	changes, err := prefix("changes.txt", 1024)
	lines := strings.SplitN(string(changes), "\n", 5)
	if len(lines) == 5 {
		lines = lines[:4]
	}
	match := osReleaseHeader.FindStringSubmatch(strings.Join(lines, "\n"))
	if err != nil || len(match) != 2 || match[1] != version {
		return "", errTarget
	}
	digests := make([]string, 0, len(osBootImages))
	for _, name := range osBootImages {
		body, err := prefix(name+".sha256", 257)
		sum := strings.Fields(string(body))
		if err != nil || files[name] == nil || len(body) > 256 || len(sum) == 0 || !validPublisherSHA(sum[0]) {
			return "", errTarget
		}
		digests = append(digests, sum[0])
	}
	return strings.Join(digests, ":"), nil
}

// The official release PLG clears /tmp/unRAIDServer* and then asks the
// manager for its ZIP and MD5 there. Keep both verified inputs mounted across
// every cleanup and read. The shared plugins directory retains native hooks.
const installPreparedOSRun = `set -eu
work=$2
/sbin/mount --bind "$1" "$work"
mkdir "$work/plugins"
/sbin/mount --bind /tmp/plugins "$work/plugins"
/sbin/mount -t tmpfs -o mode=1777,nosuid,nodev tmpfs /tmp
mkdir /tmp/plugins
/sbin/mount --bind "$work/plugins" /tmp/plugins
touch /tmp/unRAIDServer.zip /tmp/unRAIDServer.md5
pin() {
  /sbin/mount --bind "$1" "$2"
  /sbin/mount -o remount,bind,ro "$2"
}
pin "$work/selected.zip" /tmp/unRAIDServer.zip
pin "$work/selected.md5" /tmp/unRAIDServer.md5
pin "$work/unRAIDServer.plg" /tmp/plugins/unRAIDServer.plg
exec /usr/local/emhttp/plugins/dynamix.plugin.manager/scripts/plugin install /tmp/plugins/unRAIDServer.plg forced`
