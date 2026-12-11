package catalog

import (
	"errors"
	"slices"
	"strings"
)

var keyName = pattern(`^[\p{L}\p{N}]([\p{L}\p{N} ]{0,126}[\p{L}\p{N}])?$`)
var apiKeyRole = pattern(`^(ADMIN|CONNECT|GUEST|VIEWER)$`)
var delegatedKeyRole = pattern(`^(GUEST|VIEWER)$`)
var apiKeyResource = pattern(`^(ACTIVATION_CODE|API_KEY|ARRAY|CLOUD|CONFIG|CONNECT|CONNECT__REMOTE_ACCESS|CUSTOMIZATIONS|DASHBOARD|DISK|DISPLAY|DOCKER|FLASH|INFO|LOGS|ME|NETWORK|NOTIFICATIONS|ONLINE|OS|OWNER|PERMISSION|REGISTRATION|SERVERS|SERVICES|SHARE|VARS|VMS|WELCOME)$`)
var apiKeyPermission = pattern(`^(CREATE|READ|UPDATE|DELETE)_(ANY|OWN)$`)

// Authority to edit a particular official key does not by itself grant
// authority to delegate new roles or resource permissions.
func apiKeyTargets(a Action, m M) ([]string, error) {
	keys := []string{a.Target + ":" + m["target"].(string)}
	for _, r := range m["roles"].([]any) {
		if !delegatedKeyRole.Valid(r) {
			return nil, errors.New("reserved role requires local administration")
		}
		keys = append(keys, "apikey_role:"+r.(string))
	}
	resources := map[string]bool{}
	for _, raw := range m["permissions"].([]any) {
		p := raw.(map[string]any)
		resource := p["resource"].(string)
		if resources[resource] {
			return nil, errors.New("duplicate permission resource")
		}
		resources[resource] = true
		for _, op := range p["actions"].([]any) {
			if !delegableKeyPermission(resource, op.(string)) {
				return nil, errors.New("reserved permission requires local administration")
			}
			keys = append(keys, "apikey_permission:"+resource+":"+op.(string))
		}
	}
	if len(keys) < 2 {
		return nil, errors.New("at least one grant required")
	}
	slices.Sort(keys[1:])
	for i := 2; i < len(keys); i++ {
		if strings.EqualFold(keys[i], keys[i-1]) {
			return nil, errors.New("duplicate grant")
		}
	}
	return keys, nil
}

func KeyGrantScope(key string) bool {
	if role, ok := strings.CutPrefix(key, "apikey_role:"); ok {
		return delegatedKeyRole.Valid(role)
	}
	if perm, ok := strings.CutPrefix(key, "apikey_permission:"); ok {
		resource, action, ok := strings.Cut(perm, ":")
		return ok && apiKeyResource.Valid(resource) && apiKeyPermission.Valid(action) && delegableKeyPermission(resource, action)
	}
	return false
}

// An official key with API_KEY access can read existing secret values or mint
// an unrestricted administrator key. Keep identity administration local.
func delegableKeyPermission(resource, action string) bool {
	switch resource {
	case "API_KEY":
		return false
	case "PERMISSION", "CONFIG", "OWNER", "CUSTOMIZATIONS", "CONNECT", "CONNECT__REMOTE_ACCESS":
		return strings.HasPrefix(action, "READ_")
	default:
		return true
	}
}

// HasIdentityGrantTargets filters discovery when a token cannot supply the
// complete set of distinct targets an identity write requires.
func HasIdentityGrantTargets(a Action, keys []string) bool {
	if SSOProviderWrite(a.ID) {
		return SSOProviderDiscovery(a, keys)
	}
	if keys == nil {
		return true
	}
	switch a.ID {
	case "identity.apikeys.create", "identity.apikeys.update":
		return slices.ContainsFunc(keys, KeyGrantScope)
	case "identity.ssh_keys.update":
		return slices.ContainsFunc(keys, func(key string) bool {
			digest, ok := strings.CutPrefix(key, "ssh_keyset:")
			return ok && pattern(`^[0-9a-f]{64}$`).Valid(digest)
		})
	case SSOAllow, SSORevoke:
		return slices.Contains(keys, "oidc_config:all") && slices.ContainsFunc(keys, func(key string) bool {
			id, ok := strings.CutPrefix(key, "oidc_subject:")
			return ok && ssoSubjectID.Valid(id)
		})
	default:
		return true
	}
}
