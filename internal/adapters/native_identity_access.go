package adapters

import (
	"context"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
)

// The WebUI sends one indexed entry for every share user. Reconstruct all
// unaffected entries from sec.ini before submitting any native updates.
func (n *NativeIdentity) accessForms(user string, shares []string, access string) ([]url.Values, error) {
	if user == "root" || !slices.Contains([]string{"read", "write", "none"}, access) {
		return nil, errTarget
	}
	cfg, err := os.ReadFile(n.path("/var/local/emhttp/var.ini"))
	if err != nil {
		return nil, errTarget
	}
	if v := parseINI(string(cfg))[""]["shareSMBEnabled"]; v == "" || v == "no" {
		return nil, errTarget
	}
	cfg, err = os.ReadFile(n.path("/var/local/emhttp/users.ini"))
	if err != nil {
		return nil, errTarget
	}
	indices := map[string]string{}
	used := map[int]bool{}
	for id, r := range parseINI(string(cfg)) {
		if id == "" || id == "root" {
			continue
		}
		idx, err := strconv.Atoi(r["idx"])
		if err != nil || idx < 1 || used[idx] || r["name"] != id || !accountName.MatchString(id) {
			return nil, errTarget
		}
		used[idx] = true
		indices[id] = strconv.Itoa(idx)
	}
	if indices[user] == "" {
		return nil, errTarget
	}
	cfg, err = os.ReadFile(n.path("/var/local/emhttp/sec.ini"))
	if err != nil {
		return nil, errTarget
	}
	security := parseINI(string(cfg))
	seen := map[string]bool{}
	var forms []url.Values
	for _, id := range shares {
		r := security[id]
		if !safe(id) || seen[id] || r == nil || r["export"] == "" || r["export"] == "-" {
			return nil, errTarget
		}
		seen[id] = true
		mode := r["security"]
		if (mode != "public" && mode != "private" && mode != "secure") || mode == "public" && access != "write" || mode == "secure" && access == "none" {
			return nil, errTarget
		}
		f := url.Values{"shareName": {id}, "userAccess.0": {"no-access"}, "changeShareAccess": {"Apply"}}
		for name, index := range indices {
			v := shareUserMode(r, name)
			if name == user {
				v = access
			}
			f.Set("userAccess."+index, map[string]string{"none": "no-access", "read": "read-only", "write": "read-write"}[v])
		}
		forms = append(forms, f)
	}
	return forms, nil
}
func shareUserMode(row map[string]string, user string) string {
	listed := func(s string) bool {
		for u := range strings.SplitSeq(s, ",") {
			if strings.TrimSpace(u) == user {
				return true
			}
		}
		return false
	}
	if row["security"] == "public" || listed(row["writeList"]) {
		return "write"
	}
	if row["security"] == "secure" || listed(row["readList"]) {
		return "read"
	}
	return "none"
}
func (n *NativeIdentity) publishAccess(ctx context.Context, user string, shares []string, access string) (Reference, error) {
	forms, err := n.accessForms(user, shares, access)
	if err != nil {
		return Reference{}, ErrNotApplied
	}
	_, err = commitAccess(n.path(shareDir), user, shares, access)
	if err != nil {
		return Reference{}, err
	}
	for _, f := range forms {
		if err = n.postUser(ctx, f); err != nil {
			return Reference{}, errTarget
		}
	}
	var published []string
	err = waitShareChange(ctx, func() bool {
		observed := []string{}
		raw, e := os.ReadFile(n.path("/var/local/emhttp/sec.ini"))
		if e != nil {
			return false
		}
		rows := parseINI(string(raw))
		for _, id := range shares {
			r := rows[id]
			if !slices.Contains([]string{"public", "private", "secure"}, r["security"]) || r["export"] == "" || r["export"] == "-" || shareUserMode(r, user) != access {
				return false
			}
			b, e := regular(n.path(shareDir + "/" + id + ".cfg"))
			if e != nil {
				return false
			}
			cfg := parseINI(string(b))[""]
			mode := cfg["shareSecurity"]
			if mode == "" {
				mode = "public"
			}
			persisted := map[string]string{"security": mode, "readList": cfg["shareReadList"], "writeList": cfg["shareWriteList"]}
			if mode != r["security"] || shareUserMode(persisted, user) != access {
				return false
			}
			observed = append(observed, id+":"+hash(string(b)))
		}
		published = observed
		return true
	})
	if err != nil {
		return Reference{}, err
	}
	return Reference{Ref: hash(strings.Join(published, "\n"))}, nil
}

func (n *NativeIdentity) AccessVersion(ctx context.Context, key string) (string, error) {
	// Index renumbering changes the meaning of every userAccess.N form field.
	config, err := os.ReadFile(n.path("/var/local/emhttp/users.ini"))
	if err != nil {
		return "", errTarget
	}
	if id, ok := strings.CutPrefix(key, "share:"); ok {
		if !safe(id) {
			return "", errTarget
		}
		cfg, err := regular(n.path(shareDir + "/" + id + ".cfg"))
		if err != nil {
			return "", errTarget
		}
		b, err := os.ReadFile(n.path("/var/local/emhttp/sec.ini"))
		if err != nil {
			return "", errTarget
		}
		r := parseINI(string(b))[id]
		// The share must exist; its export state is not part of the access map
		// this action rewrites, and requiring an export blocked granting access
		// to a freshly created share.
		if r == nil {
			return "", errTarget
		}
		return hash(strings.Join([]string{string(cfg), string(config), r["security"], r["export"], r["readList"], r["writeList"]}, "\x00")), nil
	}
	if key == "user:root" {
		return "", errTarget
	}
	v, err := n.Version(ctx, key)
	if err != nil {
		return "", err
	}
	return hash(v + "\x00" + string(config)), nil
}
func (f FakeIdentity) AccessVersion(ctx context.Context, key string) (string, error) {
	return f.Version(ctx, key)
}
