package catalog

import (
	"errors"
	"slices"
	"strings"
)

var grantDigest = pattern(`^[0-9a-f]{64}$`)

// A grant rule describes one class of atoms in addition to the primary
// target. Issuance accepts individual matches; discovery needs at least one
// match per required rule. A concrete request needs every atom it produces.
type grantRule struct {
	matches  func(string) bool
	atoms    func(M) ([]string, error)
	optional bool
}

func fixedGrant(atom string) grantRule {
	return grantRule{
		matches: func(key string) bool { return key == atom },
		atoms:   func(M) ([]string, error) { return []string{atom}, nil },
	}
}

func qualifiedGrant(kind string, schema Schema, values func(M) ([]string, error)) grantRule {
	prefix := kind + ":"
	return grantRule{
		matches: func(atom string) bool {
			value, ok := strings.CutPrefix(atom, prefix)
			return ok && schema.Valid(value)
		},
		atoms: func(input M) ([]string, error) {
			items, err := values(input)
			for i, item := range items {
				items[i] = prefix + item
			}
			return items, err
		},
	}
}

// Use the action's own input schema for both scalar and repeated grants.
func (a Action) fieldGrant(kind, field string) grantRule {
	schema := a.Input.Properties[field]
	if schema.Items != nil {
		schema = *schema.Items
	}
	rule := qualifiedGrant(kind, schema, func(input M) ([]string, error) {
		switch v := input[field].(type) {
		case string:
			return []string{v}, nil
		case []any:
			items := make([]string, len(v))
			for i, item := range v {
				items[i] = item.(string)
			}
			return items, nil
		default:
			return nil, nil
		}
	})
	rule.optional = !slices.Contains(a.Input.Required, field)
	return rule
}

func (a Action) grantRules() []grantRule {
	switch a.ID {
	case "identity.ssh_keys.update":
		return []grantRule{a.fieldGrant("ssh_keyset", "sha256")}
	case "identity.share_access.update":
		return []grantRule{a.fieldGrant("share", "shares")}
	case "identity.apikeys.create", "identity.apikeys.update":
		return []grantRule{{matches: KeyGrantScope, atoms: apiKeyGrants}}
	case SSOAllow, SSORevoke:
		return []grantRule{a.fieldGrant("oidc_subject", "subject"), ssoConfigGrant}
	case SSOProviderAdd, SSOProviderUpdate, SSOProviderRemove:
		return a.ssoProviderGrants()
	}
	return nil
}

func (a Action) compoundTargets(input M, rules []grantRule) ([]string, error) {
	primary := a.Target + ":" + input["target"].(string)
	if !a.ValidScope(primary) {
		return nil, errors.New("invalid primary target")
	}
	keys := []string{primary}
	for _, rule := range rules {
		atoms, err := rule.atoms(input)
		if err != nil {
			return nil, err
		}
		if !rule.optional && len(atoms) == 0 {
			return nil, errors.New("missing required grant")
		}
		for _, atom := range atoms {
			if !rule.matches(atom) {
				return nil, errors.New("invalid or reserved grant")
			}
			if slices.Contains(keys, atom) {
				return nil, errors.New("duplicate grant")
			}
			keys = append(keys, atom)
		}
	}
	return keys, nil
}

func (a Action) validGrant(atom string) bool {
	return a.ValidScope(atom) || slices.ContainsFunc(a.grantRules(), func(rule grantRule) bool { return rule.matches(atom) })
}

// ValidTokenGrant checks one finite grant atom for exactly one action. It
// need not be a usable primary target or a complete grant on its own.
func ValidTokenGrant(actionID, atom string) bool {
	i := slices.IndexFunc(Actions, func(a Action) bool { return a.ID == actionID })
	return i >= 0 && Actions[i].validGrant(atom)
}

// ValidTokenTarget is for legacy action/target products only.
func ValidTokenTarget(actions []string, target string) bool {
	return slices.ContainsFunc(actions, func(id string) bool { return ValidTokenGrant(id, target) })
}

// HasIdentityGrantTargets checks that a single action's grant can satisfy a
// request. Extra grants may cover other requests; never count them as primary
// targets. A custom login provider always needs explicit finite grants.
func HasIdentityGrantTargets(a Action, keys []string) bool {
	if keys == nil {
		return !SSOProviderWrite(a.ID)
	}
	rules := a.grantRules()
	if len(rules) == 0 {
		return true
	}
	if !slices.ContainsFunc(keys, a.ValidScope) {
		return false
	}
	for _, rule := range rules {
		if !rule.optional && !slices.ContainsFunc(keys, rule.matches) {
			return false
		}
	}
	return true
}
