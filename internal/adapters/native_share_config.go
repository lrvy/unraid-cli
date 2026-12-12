package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/lrvy/unraid-cli/internal/catalog"
)

// The form and runtime names are different in emhttp's share, SMB and NFS
// tables. Keep them together so that both dispatch and verification use the
// same native field.
type shareSetting struct {
	form, state string
	valid       *regexp.Regexp
}

func setting(form, state, expression string) shareSetting {
	return shareSetting{form, state, regexp.MustCompile("^(" + expression + ")$")}
}

const diskCSV = "(disk[1-9][0-9]*(,disk[1-9][0-9]*)*)?"
const poolName = "([a-z][a-z0-9_-]{0,63})?"

var placementSettings = map[string]shareSetting{
	"comment":     setting("shareComment", "comment", catalog.ShareCommentValue),
	"allocator":   setting("shareAllocator", "allocator", "highwater|fillup|mostfree"),
	"floor":       setting("shareFloor", "floor", "[0-9]{1,16}"),
	"split_level": setting("shareSplitLevel", "splitLevel", "[0-5]?"),
	"include":     setting("shareInclude", "include", diskCSV), "exclude": setting("shareExclude", "exclude", diskCSV),
	"cache_pool": setting("shareCachePool", "cachePool", poolName), "cache_pool2": setting("shareCachePool2", "cachePool2", poolName),
	"cache_policy": setting("shareUseCache", "useCache", "no|yes|prefer|only"),
}
var creationCOW = setting("shareCOW", "cow", "auto|no")
var smbSettings = map[string]shareSetting{
	"export":          setting("shareExport", "export", "yes|no|hidden|time_machine|time_machine_hidden"),
	"security":        setting("shareSecurity", "security", "public|secure|private"),
	"case_sensitive":  setting("shareCaseSensitive", "caseSensitive", "auto|yes|forced"),
	"volume_limit_mb": setting("shareVolsizelimit", "volsizelimit", "[0-9]{0,12}"),
}
var nfsSettings = map[string]shareSetting{
	"export":     setting("shareExportNFS", "export", "yes|no"),
	"security":   setting("shareSecurityNFS", "security", "public|secure|private"),
	"host_rules": setting("shareHostListNFS", "hostList", `[a-zA-Z0-9.*@:/_=,() -]*`),
}
var globalShareSettings = map[string]shareSetting{
	"disk_shares": setting("shareDisk", "shareDisk", "yes|no|auto"), "user_shares": setting("shareUser", "shareUser", "yes|no"),
	"include": setting("shareUserInclude", "shareUserInclude", diskCSV), "exclude": setting("shareUserExclude", "shareUserExclude", diskCSV),
	"emptying": setting("shareUserEmptying", "shareUserEmptying", diskCSV), "exclusive": setting("shareUserExclusive", "shareUserExclusive", "yes|no"),
	"hard_links": setting("fuse_useino", "fuse_useino", "yes|no"), "direct_io": setting("fuse_directio", "fuse_directio", "auto|0|1"),
	"max_files": setting("shareNOFILE", "shareNOFILE", "[1-9][0-9]{0,9}"),
}
var exportCode = map[string]string{"yes": "e", "no": "-", "hidden": "eh", "time_machine": "et", "time_machine_hidden": "eth"}
var shareCreateName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9._-]{0,39}$`)
var nfsRule = regexp.MustCompile(`^[A-Za-z0-9.*@:/_-]+\(([a-z_0-9]+(=[a-z0-9_:.-]+)?)(,[a-z_0-9]+(=[a-z0-9_:.-]+)?)*\)$`)
var nfsHostname = regexp.MustCompile(`^@?[A-Za-z0-9*][A-Za-z0-9*._-]*$`)

// Only accept client and access options for this export. Identity and mount
// topology options (for example fsid and crossmnt) affect other exports.
func validShareNFSRule(rule string) bool {
	if !nfsRule.MatchString(rule) {
		return false
	}
	host, options, _ := parseShareExport(rule)
	if _, err := netip.ParseAddr(host); err != nil {
		if _, err := netip.ParsePrefix(host); err != nil && !nfsHostname.MatchString(host) {
			return false
		}
	}
	for option := range options {
		key, val, hasValue := strings.Cut(option, "=")
		switch key {
		case "rw", "ro", "sync", "async", "secure", "insecure", "wdelay", "no_wdelay", "root_squash", "no_root_squash", "all_squash", "no_all_squash", "subtree_check", "no_subtree_check", "secure_locks", "insecure_locks", "lock":
			if hasValue {
				return false
			}
		case "anongid", "anonuid":
			if _, err := strconv.ParseUint(val, 10, 32); err != nil {
				return false
			}
		case "sec", "xprtsec":
			choices := []string{"sys", "krb5", "krb5i", "krb5p", "none"}
			if key == "xprtsec" {
				choices = []string{"none", "tls", "mtls"}
			}
			for _, item := range strings.Split(val, ":") {
				if !slices.Contains(choices, item) {
					return false
				}
			}
		default:
			return false
		}
	}
	return true
}

func (n NativeShares) configPath() string {
	if n.configDir != "" {
		return n.configDir
	}
	return shareDir
}
func (n NativeShares) mountPath() string {
	if n.mountDir != "" {
		return n.mountDir
	}
	return "/mnt"
}
func (n NativeShares) table(name string) (map[string]map[string]string, error) {
	dir := n.stateDir
	if dir == "" {
		dir = "/var/local/emhttp"
	}
	data, err := os.ReadFile(filepath.Join(dir, name+".ini"))
	if err != nil {
		return nil, err
	}
	return parseINI(string(data)), nil
}

type shareForm struct {
	values    url.Values
	table     string
	expect    map[string]string
	transient bool
}
type shareEdit struct {
	forms             []shareForm
	cfg               string
	active            bool
	directory         bool
	directoryIdentity [2]uint64
	disks             map[string]string
	version           string
}

// Return the canonical case from each native namespace. On Unraid the boot
// medium and SMB use case-insensitive names even on case-sensitive data disks.
func shareNameStatus(names []string, id string) (bool, error) {
	var found bool
	for _, name := range names {
		if !strings.EqualFold(name, id) {
			continue
		}
		if name != id || found {
			return false, errTarget
		}
		found = true
	}
	return found, nil
}

func shareReserved(id string, vars map[string]string, disks map[string]map[string]string) bool {
	lower := strings.ToLower(id)
	if slices.Contains([]string{"homes", "global", "printers", "flash", "boot", "user", "user0", "dev", "remotes", "recyclebin", "rootshare", "addons", "mirror", "draid", "spare", "log"}, lower) {
		return true
	}
	for _, prefix := range []string{"raidz", "parity", "disk"} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	for _, name := range strings.Split(vars["reservedNames"], ",") {
		if strings.EqualFold(name, id) {
			return true
		}
	}
	for name := range disks {
		if strings.EqualFold(name, id) {
			return true
		}
	}
	return false
}
func (n NativeShares) shareDirectoryEmpty(id string) error {
	root, e := openShareDirectory(filepath.Join(n.mountPath(), "user"), id, ".", n)
	if e != nil {
		return e
	}
	defer root.Close()
	f, e := root.Open(".")
	if e != nil {
		return e
	}
	defer f.Close()
	names, e := f.Readdirnames(1)
	if !errors.Is(e, io.EOF) || len(names) != 0 {
		return errTarget
	}
	return nil
}
func (n NativeShares) shareState(id string, edit *shareEdit, active map[string]map[string]string) error {
	cfgEntries, e := os.ReadDir(n.configPath())
	if e != nil && !errors.Is(e, os.ErrNotExist) {
		return e
	}
	stored := []string{}
	for _, ent := range cfgEntries {
		if name, ok := strings.CutSuffix(ent.Name(), ".cfg"); ok {
			stored = append(stored, name)
		}
	}
	hasCfg, e := shareNameStatus(stored, id)
	if e != nil {
		return e
	}
	if hasCfg {
		path, _ := n.sharePath(id)
		data, e := regular(path)
		if e != nil {
			return e
		}
		edit.cfg = hash(string(data))
	}
	edit.active, e = shareNameStatus(slices.Collect(maps.Keys(active)), id)
	if e != nil {
		return e
	}
	parent := filepath.Join(n.mountPath(), "user")
	base, e := openShareVolume(parent)
	if e != nil {
		return e
	}
	defer base.Close()
	if _, e = base.Lstat(id); errors.Is(e, os.ErrNotExist) {
		return nil
	} else if e != nil {
		return e
	}
	dir, e := openSelectedShare(parent, base, id, []NativeShares{n})
	if e != nil {
		return e
	}
	defer dir.Close()
	st, e := dir.Stat(".")
	if e != nil {
		return e
	}
	stat := st.Sys().(*syscall.Stat_t)
	edit.directoryIdentity = [2]uint64{uint64(stat.Dev), uint64(stat.Ino)}
	edit.directory = true
	return nil
}
func settingsFrom(row map[string]string, settings map[string]shareSetting) map[string]string {
	out := map[string]string{}
	for _, s := range settings {
		if v, ok := row[s.state]; ok {
			out[s.state] = v
		}
	}
	return out
}

func (n NativeShares) planShare(ctx context.Context, action, key string, fields map[string]string) (shareEdit, error) {
	var p shareEdit
	vars, e := n.table("var")
	if e != nil {
		return p, e
	}
	state := vars[""]
	disks, e := n.table("disks")
	if e != nil {
		return p, e
	}
	p.disks = map[string]string{}
	for name, row := range disks {
		if (row["type"] == "Cache" || row["type"] == "Data") && safe(name) && !strings.Contains(row["status"], "_NP") {
			p.disks[name] = row["type"] + ":" + row["fsStatus"]
		}
	}
	version := []any{key, action, state["fsState"], state["shareUser"], p.disks}
	if action == "shares.global.settings.update" {
		if key != "host" || state["fsState"] != "Stopped" || len(fields) == 0 {
			return p, errTarget
		}
		form, err := n.settingsForm("changeShare", "var", "", state, globalShareSettings, fields, p.disks)
		if err != nil {
			return p, err
		}
		p.forms = []shareForm{form}
		saved, _, err := optionalMoverFile(filepath.Join(filepath.Dir(n.configPath()), "share.cfg"))
		if err != nil {
			return p, err
		}
		version = append(version, settingsFrom(state, globalShareSettings), settingsFrom(parseINI(string(saved))[""], globalShareSettings))
	} else {
		id, ok := strings.CutPrefix(key, "share:")
		if !ok || !safe(id) || shareReserved(id, state, disks) || state["fsState"] != "Started" || state["shareUser"] != "e" {
			return p, errTarget
		}
		root, e := os.Lstat(filepath.Join(n.mountPath(), "user"))
		if e != nil || !root.IsDir() || !slices.ContainsFunc(slices.Collect(maps.Values(p.disks)), func(kind string) bool { return strings.HasSuffix(kind, ":Mounted") }) {
			return p, errTarget
		}
		active, e := n.table("shares")
		if e != nil {
			return p, e
		}
		if e = n.shareState(id, &p, active); e != nil {
			return p, e
		}
		info := active[id]
		version = append(version, p.cfg, p.active, p.directoryIdentity, settingsFrom(info, placementSettings), state["shareSMBEnabled"], state["shareNFSEnabled"], state["enableFruit"])
		if action == "shares.create" {
			if !shareCreateName.MatchString(id) || strings.HasSuffix(id, ".") || p.active || p.directory || p.cfg != "" {
				return p, errTarget
			}
			hasData := false
			pools := []string{}
			for name, kind := range p.disks {
				if kind == "Data:Mounted" {
					hasData = true
				}
				if kind == "Cache:Mounted" && strings.TrimRight(name, "0123456789") == name {
					pools = append(pools, name)
				}
			}
			info = map[string]string{"comment": "", "floor": "", "allocator": "highwater", "splitLevel": "", "include": "", "exclude": "", "useCache": "no", "cachePool": "", "cachePool2": ""}
			if !hasData {
				if len(pools) == 0 {
					return p, errTarget
				}
				slices.Sort(pools)
				info["useCache"] = "only"
				info["cachePool"] = pools[0]
			}
		} else if action == "shares.cleanup" {
			if p.active || p.directory || p.cfg == "" || len(fields) != 0 {
				return p, errTarget
			}
		} else if !p.active || !p.directory {
			return p, errTarget
		}
		switch action {
		case "shares.delete":
			if len(fields) != 0 {
				return p, errTarget
			}
			if e = n.shareDirectoryEmpty(id); e != nil {
				return p, e
			}
			form := shareForm{values: url.Values{"cmdEditShare": {"Delete"}, "shareNameOrig": {id}, "shareName": {id}, "confirmDelete": {"on"}}}
			p.forms = []shareForm{form}
		case "shares.cleanup", "shares.usage.compute", shareRenameAction:
			if len(fields) != 0 {
				return p, errTarget
			}
		case "shares.config.update", "shares.create", "shares.smb.export.update", "shares.nfs.export.update":
			if action != "shares.create" && len(fields) == 0 {
				return p, errTarget
			}
			forms, e := n.shareForms(action, id, fields, info, state, p.disks)
			if e != nil {
				return p, e
			}
			p.forms = forms
			if action == "shares.nfs.export.update" {
				exports, err := n.shareKernelExports(ctx, id)
				if err != nil {
					return p, err
				}
				version = append(version, exports)
			}
			if slices.ContainsFunc(forms, func(f shareForm) bool { return f.table == "sec" }) {
				smb, err := n.effectiveSMBShare(ctx, id)
				if err != nil {
					return p, err
				}
				version = append(version, smb)
			}
			for _, table := range []struct {
				name   string
				fields map[string]shareSetting
			}{{"sec", smbSettings}, {"sec_nfs", nfsSettings}} {
				if slices.ContainsFunc(forms, func(f shareForm) bool { return f.table == table.name }) {
					t, e := n.table(table.name)
					if e != nil {
						return p, e
					}
					version = append(version, settingsFrom(t[id], table.fields))
				}
			}
		default:
			return p, errTarget
		}
	}
	b, e := json.Marshal(version)
	p.version = hash(string(b))
	return p, e
}

func (n NativeShares) ShareConfigVersion(ctx context.Context, action, key string, fields map[string]string) (string, error) {
	p, e := n.planShare(ctx, action, key, fields)
	return p.version, e
}
func (n NativeShares) settingsForm(cmd, table, id string, row map[string]string, spec map[string]shareSetting, fields map[string]string, disks map[string]string) (shareForm, error) {
	form := shareForm{values: url.Values{cmd: {"Apply"}}, table: table, expect: map[string]string{}}
	if id != "" {
		form.values.Set("shareName", id)
	}
	for _, s := range spec {
		if v, ok := row[s.state]; ok {
			form.values.Set(s.form, v)
		}
	}
	for k, v := range fields {
		s, ok := spec[k]
		if !ok || !utf8.ValidString(v) || !s.valid.MatchString(v) || len(v) > 4096 {
			return shareForm{}, errTarget
		}
		switch k {
		case "export":
			v = exportCode[v]
		case "user_shares":
			if v == "yes" {
				v = "e"
			} else {
				v = "-"
			}
		case "host_rules":
			seen := map[string]bool{}
			for _, r := range strings.Fields(v) {
				host, _, _ := strings.Cut(r, "(")
				if !validShareNFSRule(r) || seen[host] {
					return shareForm{}, errTarget
				}
				seen[host] = true
			}
			v = strings.Join(strings.Fields(v), " ")
		case "max_files":
			limit, e := file("/proc/sys/fs/file-max")
			if e != nil {
				return shareForm{}, e
			}
			max, e := strconv.ParseUint(limit, 10, 64)
			if e != nil {
				return shareForm{}, e
			}
			num, e := strconv.ParseUint(v, 10, 64)
			if e != nil || num > max {
				return shareForm{}, errTarget
			}
		case "include", "exclude", "emptying":
			seen := map[string]bool{}
			if v != "" {
				for _, disk := range strings.Split(v, ",") {
					if seen[disk] || !strings.HasPrefix(disks[disk], "Data:") {
						return shareForm{}, errTarget
					}
					seen[disk] = true
				}
			}
		case "cache_pool", "cache_pool2":
			if v != "" && (disks[v] != "Cache:Mounted" || strings.TrimRight(v, "0123456789") != v) {
				return shareForm{}, errTarget
			}
		}
		form.values.Set(s.form, v)
		form.expect[s.state] = v
	}
	return form, nil
}

func (n NativeShares) shareForms(action, id string, fields, info, state, disks map[string]string) ([]shareForm, error) {
	placement, smb, nfs := map[string]string{}, map[string]string{}, map[string]string{}
	for k, v := range fields {
		switch {
		case action == "shares.smb.export.update":
			smb[k] = v
		case action == "shares.nfs.export.update":
			nfs[k] = v
		case action == "shares.config.update" && (k == "export" || k == "security"):
			smb[k] = v
		default:
			placement[k] = v
		}
	}
	var forms []shareForm
	if _, ok := placement["cow"]; ok && action != "shares.create" {
		return nil, errTarget
	}
	if action == "shares.create" || len(placement) > 0 {
		spec := placementSettings
		if action == "shares.create" {
			spec = maps.Clone(spec)
			spec["cow"] = creationCOW
			info["cow"] = "auto"
		}
		f, e := n.settingsForm("cmdEditShare", "shares", id, info, spec, placement, disks)
		if e != nil {
			return nil, e
		}
		policy, pool, pool2 := f.values.Get("shareUseCache"), f.values.Get("shareCachePool"), f.values.Get("shareCachePool2")
		_, policyChanged := placement["cache_policy"]
		_, poolChanged := placement["cache_pool"]
		_, secondaryChanged := placement["cache_pool2"]
		if policyChanged || poolChanged || secondaryChanged || action == "shares.create" {
			if (policy == "no" || ((policy == "yes" || policy == "prefer") && pool2 == "")) && !slices.Contains(slices.Collect(maps.Values(disks)), "Data:Mounted") {
				return nil, errTarget
			}
			if (policy != "no" && (pool == "" || disks[pool] != "Cache:Mounted")) || (pool2 != "" && (pool2 == pool || policy == "only" || policy == "no")) || (policy == "no" && pool != "") {
				return nil, errTarget
			}
		}
		f.values.Set("shareNameOrig", id)
		if action == "shares.create" {
			f.values.Set("cmdEditShare", "Add Share")
			f.values.Set("shareNameOrig", "")
		}
		forms = append(forms, f)
	}
	if len(smb) > 0 {
		if state["shareSMBEnabled"] != "yes" {
			return nil, errTarget
		}
		rows, e := n.table("sec")
		if e != nil {
			return nil, e
		}
		if rows[id] == nil {
			return nil, errTarget
		}
		f, e := n.settingsForm("changeShareSecurity", "sec", id, rows[id], smbSettings, smb, disks)
		if e != nil {
			return nil, e
		}
		if state["enableFruit"] != "yes" && (strings.Contains(f.values.Get("shareExport"), "t") || smb["volume_limit_mb"] != "") {
			return nil, errTarget
		}
		forms = append(forms, f)
	}
	if len(nfs) > 0 {
		if state["shareNFSEnabled"] != "yes" {
			return nil, errTarget
		}
		rows, e := n.table("sec_nfs")
		if e != nil {
			return nil, e
		}
		if rows[id] == nil {
			return nil, errTarget
		}
		settings := maps.Clone(nfsSettings)
		delete(settings, "host_rules")
		rules, hasRules := nfs["host_rules"]
		delete(nfs, "host_rules")
		f, e := n.settingsForm("changeShareSecurityNFS", "sec_nfs", id, rows[id], settings, nfs, disks)
		if e != nil {
			return nil, e
		}
		if len(nfs) > 0 && !hasRules {
			forms = append(forms, f)
		}
		if hasRules {
			if f.values.Get("shareSecurityNFS") != "private" {
				return nil, errTarget
			}
			a, e := n.settingsForm("changeShareAccessNFS", "sec_nfs", id, rows[id], map[string]shareSetting{"host_rules": nfsSettings["host_rules"]}, map[string]string{"host_rules": rules}, disks)
			if e != nil {
				return nil, e
			}
			// A private ACL has its own emhttp form. Switch into private
			// mode with export disabled before publishing new client rules.
			if rows[id]["security"] != "private" {
				staged, err := n.settingsForm("changeShareSecurityNFS", "sec_nfs", id, rows[id], settings, map[string]string{"security": "private", "export": "no"}, disks)
				if err != nil {
					return nil, err
				}
				staged.transient = true
				forms = append(forms, staged)
				f.expect["export"] = f.values.Get("shareExportNFS")
			}
			forms = append(forms, a)
			if len(nfs) > 0 {
				forms = append(forms, f)
			}
		}
	}
	return forms, nil
}

func (n NativeShares) ChangeShare(ctx context.Context, action, id string, fields map[string]string) (Reference, error) {
	key := "share:" + id
	if action == "shares.global.settings.update" {
		if id != "" {
			return Reference{}, ErrNotApplied
		}
		key = "host"
	}
	if e := authorize(ctx, action, key); e != nil {
		return Reference{}, errors.Join(ErrNotApplied, e)
	}
	if action == "shares.usage.compute" {
		return Reference{}, ErrNotApplied
	}
	edit, e := n.planShare(ctx, action, key, fields)
	if e != nil {
		return Reference{}, errors.Join(ErrNotApplied, e)
	}
	if action == "shares.cleanup" {
		path, _ := n.sharePath(id)
		if e = os.Remove(path); e != nil {
			return Reference{}, e
		}
		if _, e = os.Lstat(path); !errors.Is(e, os.ErrNotExist) {
			return Reference{}, errTarget
		}
		return Reference{Ref: "removed:" + id}, nil
	}
	for _, form := range edit.forms {
		if _, e = n.tool.run(ctx, emcmd, form.values.Encode()); e != nil {
			return Reference{}, e
		}
		if form.table != "" {
			if e = waitShareChange(ctx, func() bool {
				table, e := n.table(form.table)
				if e != nil {
					return false
				}
				row := table[id]
				if row == nil {
					return false
				}
				for k, v := range form.expect {
					if value, ok := row[k]; !ok || value != v {
						return false
					}
				}
				if form.transient {
					return n.checkNFSExport(ctx, id)
				}
				if form.table == "sec" {
					return n.checkSMBExport(ctx, id, row)
				}
				return true
			}); e != nil {
				// emhttp rewrites shares.ini lazily; the persisted cfg is the
				// durable evidence that the create landed.
				if action != "shares.create" || !n.createdShareMatches(id, form.expect) {
					return Reference{}, e
				}
			}
		}
	}
	switch action {
	case "shares.delete":
		e = waitShareChange(ctx, func() bool {
			rows, err := n.table("shares")
			if err != nil {
				return false
			}
			var observed shareEdit
			err = n.shareState(id, &observed, rows)
			return err == nil && !observed.active && !observed.directory && observed.cfg == ""
		})
		if e != nil {
			return Reference{}, e
		}
		return Reference{Ref: "removed:" + id}, nil
	case "shares.global.settings.update":
		want := edit.forms[0].expect
		var values map[string]string
		e = waitShareChange(ctx, func() bool {
			rows, err := n.table("var")
			if err != nil {
				return false
			}
			saved, exists, err := optionalMoverFile(filepath.Join(filepath.Dir(n.configPath()), "share.cfg"))
			if err != nil || !exists {
				return false
			}
			cfg := parseINI(string(saved))[""]
			for key, expected := range want {
				live, okLive := rows[""][key]
				persisted, okSaved := cfg[key]
				if !okLive || !okSaved || live != expected || persisted != expected {
					return false
				}
			}
			values = maps.Clone(want)
			return true
		})
		if e != nil {
			return Reference{}, e
		}
		return Reference{Ref: storageDigest(values), Values: values}, nil
	default:
		var digest string
		e = waitShareChange(ctx, func() bool {
			rows, err := n.table("shares")
			if err != nil {
				return false
			}
			var observed shareEdit
			// A fresh share is proven by its persisted cfg; the live row and the
			// directory appear once emhttp reloads and the share is first used.
			fresh := action == "shares.create"
			if n.shareState(id, &observed, rows) != nil || observed.cfg == "" ||
				!fresh && (!observed.active || !observed.directory) {
				return false
			}
			cfgPath, _ := n.sharePath(id)
			data, err := regular(cfgPath)
			if err != nil {
				return false
			}
			cfg := parseINI(string(data))[""]
			for _, form := range edit.forms {
				if form.transient {
					continue
				}
				var settings map[string]shareSetting
				switch form.table {
				case "sec":
					settings = smbSettings
				case "sec_nfs":
					settings = nfsSettings
				default:
					settings = placementSettings
					if action == "shares.create" {
						settings = maps.Clone(settings)
						settings["cow"] = creationCOW
					}
				}
				for _, s := range settings {
					if want, ok := form.expect[s.state]; ok && cfg[s.form] != want {
						return false
					}
				}
			}
			if action == "shares.nfs.export.update" && !n.checkNFSExport(ctx, id) {
				return false
			}
			digest = hash(string(data))
			return true
		})
		if e != nil {
			return Reference{}, e
		}
		return Reference{Ref: digest}, nil
	}
}

// exportfs -s reports the effective per-client exports in exports(5) format.
// The share settings table may be current even if the kernel export refresh failed.
func (n NativeShares) checkNFSExport(ctx context.Context, id string) bool {
	table, err := n.table("sec_nfs")
	if err != nil || table[id] == nil {
		return false
	}
	state := table[id]
	clients, err := n.shareKernelExports(ctx, id)
	if err != nil {
		return false
	}
	if state["export"] == "-" {
		return len(clients) == 0
	}
	if state["export"] != "e" {
		return false
	}
	var rules []string
	switch state["security"] {
	case "public":
		rules = []string{"*(rw)"}
	case "secure":
		rules = []string{"*(ro)"}
	case "private":
		rules = strings.Fields(state["hostList"])
	default:
		return false
	}
	if len(rules) != len(clients) {
		return false
	}
	for _, r := range rules {
		host, options, ok := parseShareExport(r)
		if !ok || clients[host] == nil {
			return false
		}
		for option := range options {
			if !clients[host][option] {
				return false
			}
		}
	}
	return true
}
func (n NativeShares) shareKernelExports(ctx context.Context, id string) (map[string]map[string]bool, error) {
	records, err := n.tool.run(ctx, "/usr/sbin/exportfs", "-s")
	if err != nil {
		return nil, errTarget
	}
	path := filepath.Join(n.mountPath(), "user", id)
	paths := map[string]bool{path: true}
	// Exclusive shares may resolve to the corresponding directory on the pool.
	if resolved, err := filepath.EvalSymlinks(path); err == nil && resolved != path {
		disks, err := n.table("disks")
		if err != nil {
			return nil, errTarget
		}
		for name, row := range disks {
			if safe(name) && row["type"] == "Cache" && row["fsStatus"] == "Mounted" && resolved == filepath.Join(n.mountPath(), name, id) {
				paths[resolved] = true
			}
		}
	}
	clients := map[string]map[string]bool{}
	for line := range strings.SplitSeq(records, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		exported := strings.ReplaceAll(strings.Trim(fields[0], "\""), `\040`, " ")
		if !paths[exported] {
			continue
		}
		for _, entry := range fields[1:] {
			host, options, ok := parseShareExport(entry)
			if !ok || clients[host] != nil {
				return nil, errTarget
			}
			clients[host] = options
		}
	}
	return clients, nil
}
func parseShareExport(rule string) (string, map[string]bool, bool) {
	host, v, ok := strings.Cut(rule, "(")
	if !ok || host == "" || !strings.HasSuffix(v, ")") {
		return "", nil, false
	}
	if host == "<world>" {
		host = "*"
	}
	aliases := map[string]string{"auth_nlm": "secure_locks", "no_auth_nlm": "insecure_locks"}
	out := map[string]bool{}
	for _, x := range strings.Split(strings.TrimSuffix(v, ")"), ",") {
		if x == "" {
			return "", nil, false
		}
		if canonical, ok := aliases[x]; ok {
			x = canonical
		}
		out[x] = true
	}
	return host, out, true
}

// createdShareMatches reports whether the persisted share cfg carries the
// values the create form asked for, independent of the live shares table.
func (n NativeShares) createdShareMatches(id string, expect map[string]string) bool {
	path, e := n.sharePath(id)
	if e != nil {
		return false
	}
	saved, exists, err := optionalMoverFile(path)
	if err != nil || !exists || len(saved) == 0 {
		return false
	}
	row := parseINI(string(saved))[id]
	if row == nil {
		return false
	}
	for k, v := range expect {
		if row[k] != v {
			return false
		}
	}
	return true
}

func waitShareChange(ctx context.Context, ready func() bool) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		if ready() {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("share state readback: %w", ctx.Err())
		case <-tick.C:
		}
	}
}
