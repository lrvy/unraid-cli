package adapters

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const dockerSettings = "/boot/config/docker.cfg"

func (d *Docker) dockerRunning(ctx context.Context) (bool, error) {
	r, e := d.engine(ctx, http.MethodGet, "/_ping", nil)
	if e != nil {
		if errors.Is(e, syscall.ENOENT) || errors.Is(e, syscall.ECONNREFUSED) {
			return false, nil
		}
		return false, e
	}
	defer r.Body.Close()
	b, e := io.ReadAll(io.LimitReader(r.Body, 16))
	if e != nil || strings.TrimSpace(string(b)) != "OK" {
		return false, errTarget
	}
	return true, nil
}
func (d *Docker) SettingsVersion(ctx context.Context) (string, error) {
	b, exists, e := dockerFile(d.localPath(dockerSettings))
	if e != nil || !exists {
		return "", errTarget
	}
	state, e := d.dockerRunning(ctx)
	if e != nil {
		return "", e
	}
	array, e := regular(d.localPath("/var/local/emhttp/var.ini"))
	if e != nil {
		return "", e
	}
	fs := parseINI(string(array))[""]["fsState"]
	if fs == "" {
		return "", errTarget
	}
	return hash(string(b) + ":" + boolWord(state) + ":" + fs), nil
}
func boolWord(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

var dockerSettingPatterns = map[string]string{
	"DOCKER_IMAGE_TYPE":      "^(xfs|folder|)$",
	"DOCKER_IMAGE_FILE":      `^/mnt/[a-zA-Z0-9_./ -]+$`,
	"DOCKER_IMAGE_SIZE":      "^[1-9][0-9]{0,4}$",
	"DOCKER_BACKINGFS":       "^(overlay2|native)$",
	"DOCKER_APP_CONFIG_PATH": `^/mnt/[a-zA-Z0-9_./ -]+/$`,
	"DOCKER_NETWORK_TYPE":    "^(1|)$",
	"DOCKER_ALLOW_ACCESS":    "^(yes|)$",
	"DOCKER_ENABLED":         "^(yes|no)$",
	"DOCKER_TIMEOUT":         "^[1-9][0-9]{0,3}$",
	"DOCKER_PID_LIMIT":       "^[1-9][0-9]{0,6}$",
	"DOCKER_LOG_ROTATION":    "^(yes|no)$",
	"DOCKER_LOG_SIZE":        "^(10m|20m|50m|100m|500m|1g)$",
	"DOCKER_LOG_FILES":       "^[1-3]$",
	"DOCKER_USER_NETWORKS":   "^(preserve|remove)$",
}

func hasDockerKey(m map[string]string, key string) bool { _, ok := m[key]; return ok }
func (d *Docker) validDockerStoragePath(path string) bool {
	clean := filepath.Clean(path)
	if clean != strings.TrimSuffix(path, "/") || !strings.HasPrefix(clean, "/mnt/") || len(strings.Split(strings.TrimPrefix(clean, "/mnt/"), "/")) < 2 {
		return false
	}
	local := d.localPath(clean)
	st, e := os.Lstat(local)
	if e == nil {
		real, e := filepath.EvalSymlinks(local)
		return e == nil && real == local && st.Mode()&os.ModeSymlink == 0
	}
	if !errors.Is(e, os.ErrNotExist) {
		return false
	}
	parent := filepath.Dir(local)
	real, e := filepath.EvalSymlinks(parent)
	return e == nil && real == parent
}
func (d *Docker) UpdateSettings(ctx context.Context, changes map[string]string) (Reference, error) {
	if authorize(ctx, "docker.settings.update", "host") != nil || len(changes) == 0 {
		return Reference{}, ErrNotApplied
	}
	for k, v := range changes {
		pattern, ok := dockerSettingPatterns[k]
		if !ok {
			return Reference{}, ErrNotApplied
		}
		match, _ := regexp.MatchString(pattern, v)
		if !match {
			return Reference{}, ErrNotApplied
		}
	}
	running, e := d.dockerRunning(ctx)
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	// The settings page only permits changing the daemon's options while stopped.
	if running && (len(changes) != 1 || changes["DOCKER_ENABLED"] == "") {
		return Reference{}, ErrNotApplied
	}
	varfile, e := regular(d.localPath("/var/local/emhttp/var.ini"))
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	fs := parseINI(string(varfile))[""]["fsState"]
	if fs == "" {
		return Reference{}, ErrNotApplied
	}
	path := d.localPath(dockerSettings)
	cfg, e := readPowerFile(path, false)
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	current := parseINI(string(cfg.bytes))[""]
	for _, k := range []string{"DOCKER_IMAGE_FILE", "DOCKER_APP_CONFIG_PATH"} {
		if changed, ok := changes[k]; ok && !d.validDockerStoragePath(changed) {
			return Reference{}, ErrNotApplied
		}
	}
	if _, file := changes["DOCKER_IMAGE_FILE"]; file || hasDockerKey(changes, "DOCKER_IMAGE_TYPE") || hasDockerKey(changes, "DOCKER_BACKINGFS") || hasDockerKey(changes, "DOCKER_IMAGE_SIZE") {
		for k, v := range changes {
			current[k] = v
		}
		p := current["DOCKER_IMAGE_FILE"]
		switch current["DOCKER_IMAGE_TYPE"] {
		case "folder":
			if !strings.HasSuffix(p, "/") {
				return Reference{}, ErrNotApplied
			}
		case "", "xfs":
			if !(filepath.Base(p) == "docker.img" || filepath.Base(p) == "docker-xfs.img") {
				return Reference{}, ErrNotApplied
			}
		default:
			return Reference{}, ErrNotApplied
		}
		if size, ok := changes["DOCKER_IMAGE_SIZE"]; ok {
			n, _ := strconv.ParseInt(size, 10, 64)
			if n < 1 || n > 65536 {
				return Reference{}, ErrNotApplied
			}
			if st, e := os.Stat(d.localPath(p)); e == nil && st.Mode().IsRegular() && st.Size() > n*(1<<30) {
				return Reference{}, ErrNotApplied
			}
		}
	}
	next, e := patch(cfg.bytes, changes)
	if e != nil {
		return Reference{}, ErrNotApplied
	}
	if e = cfg.write(next); e != nil {
		return Reference{}, e
	}
	if _, e = d.run.run(ctx, "/usr/local/sbin/emcmd", "cmdStatus=Apply"); e != nil {
		return Reference{}, e
	}
	applied, e := readPowerFile(path, false)
	if e != nil || applied.mode != cfg.mode || applied.uid != cfg.uid || applied.gid != cfg.gid {
		return Reference{}, errTarget
	}
	values := parseINI(string(applied.bytes))[""]
	for k, v := range changes {
		if value, present := values[k]; !present || value != v {
			return Reference{}, errTarget
		}
	}
	expected := values["DOCKER_ENABLED"] == "yes" && fs == "Started"
	check, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for {
		actual, e := d.dockerRunning(check)
		if e == nil && actual == expected {
			return Reference{Ref: hash(string(applied.bytes) + ":" + boolWord(actual))}, nil
		}
		select {
		case <-check.Done():
			return Reference{}, check.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}
