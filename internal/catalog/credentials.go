package catalog

const (
	credentialText     = "text"
	credentialPassword = "password"
	credentialLicense  = "license_key"
	credentialJSON     = "json"
)

// CredentialKindFor identifies the payload the consuming action expects. An
// omitted kind on a legacy upload is inferred, not treated as a wildcard.
func CredentialKindFor(action string) string {
	switch action {
	case "identity.registration.install_key":
		return credentialLicense
	case "system.notifications.agents.update", "network.outgoing_proxy.update":
		return credentialJSON
	case "identity.credential.set", "identity.users.create", "identity.users.password.set",
		SSOProviderAdd, SSOProviderUpdate, "system.smtp.update", "network.smb.ad.join", "network.smb.ad.leave":
		return credentialPassword
	default: // Unstructured text, e.g. a PEM bundle or WireGuard configuration.
		return credentialText
	}
}

// CredentialInput is shared by discovery and intake. Each closed branch
// requires one spelling of the sensitive field and forbids the other.
var CredentialInput = func() Schema {
	name := Schema{Type: "string", MinLength: new(1)}
	secret := Schema{Type: "string", MinLength: new(1), WriteOnly: true}
	kind := Schema{Type: "string", Enum: []string{"", credentialText, credentialPassword, credentialLicense, credentialJSON}}
	branch := func(alias string) Schema {
		return Object(map[string]Schema{"action": name, "target": name, "kind": kind, alias: secret}, "action", "target", alias)
	}
	return Schema{Type: "object", OneOf: []Schema{branch("secret"), branch("value")}}
}()
