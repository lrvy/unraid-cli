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
func apiKeyGrants(m M) ([]string, error) {
	var keys []string
	for _, r := range m["roles"].([]any) {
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
			keys = append(keys, "apikey_permission:"+resource+":"+op.(string))
		}
	}
	slices.Sort(keys)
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
