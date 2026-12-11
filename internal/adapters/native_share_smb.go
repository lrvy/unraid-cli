package adapters

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

const shareTestparm = "/usr/bin/testparm"

// testparm -s resolves Samba includes and emits its canonical configuration.
// Local settings can inherit a non-default value from [global]. Keep only
// the relevant share settings, never the contents of the full Samba config.
type shareSMBConfig struct {
	Present, Available, Browseable, Guest, ReadOnly bool
	Path                                            string
}

func (n NativeShares) effectiveSMBShare(ctx context.Context, id string) (shareSMBConfig, error) {
	var cfg shareSMBConfig
	text, err := n.tool.run(ctx, shareTestparm, "-s")
	if err != nil {
		return cfg, err
	}
	groups := parseINI(text)
	global, ok := groups["global"]
	if !ok {
		return cfg, errors.New("Samba has not returned a parsed configuration")
	}
	var local map[string]string
	for name, vals := range groups {
		if strings.EqualFold(name, id) {
			if local != nil {
				return cfg, errTarget
			}
			local = vals
		}
	}
	if local == nil {
		return cfg, nil
	}
	cfg.Present = true
	cfg.Path = local["path"]
	flag := func(name string, def bool) (bool, error) {
		value, ok := local[name]
		if !ok {
			value, ok = global[name]
		}
		if !ok {
			return def, nil
		}
		switch strings.ToLower(value) {
		case "yes", "true", "1":
			return true, nil
		case "no", "false", "0":
			return false, nil
		default:
			return false, errTarget
		}
	}
	for _, v := range []struct {
		name string
		def  bool
		dest *bool
	}{{"available", true, &cfg.Available}, {"browseable", true, &cfg.Browseable}, {"guest ok", false, &cfg.Guest}, {"read only", true, &cfg.ReadOnly}} {
		*v.dest, err = flag(v.name, v.def)
		if err != nil {
			return cfg, err
		}
	}
	return cfg, nil
}

func (n NativeShares) checkSMBExport(ctx context.Context, id string, share map[string]string) bool {
	cfg, err := n.effectiveSMBShare(ctx, id)
	if err != nil {
		return false
	}
	export := share["export"]
	if export == "-" {
		return !cfg.Present || !cfg.Available
	}
	if export != "e" && export != "eh" && export != "et" && export != "eth" {
		return false
	}
	if !cfg.Present || !cfg.Available || !n.smbSharePath(id, cfg.Path) || cfg.Browseable == strings.Contains(export, "h") {
		return false
	}
	switch share["security"] {
	case "private":
		return !cfg.Guest
	case "secure":
		return cfg.Guest && cfg.ReadOnly
	case "public":
		return cfg.Guest && !cfg.ReadOnly
	default:
		return false
	}
}

// An exclusive user share can be exported through its verified physical pool
// directory. Apply the same shfs and backing-mount checks as file operations.
func (n NativeShares) smbSharePath(id, configured string) bool {
	logical := filepath.Join(n.mountPath(), "user", id)
	if configured == logical {
		return true
	}
	pool := filepath.Base(filepath.Dir(configured))
	if !safe(pool) || configured != filepath.Join(n.mountPath(), pool, id) {
		return false
	}
	base, err := openShareVolume(filepath.Dir(logical))
	if err != nil {
		return false
	}
	defer base.Close()
	info, err := base.Lstat(id)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		return false
	}
	dir, err := n.exclusiveShareRoot(base, id, info)
	if err != nil {
		return false
	}
	defer dir.Close()
	return dir.Name() == configured
}
