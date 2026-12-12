package catalog

// DockerBridgeConfig describes a local Engine bridge. Updates retain isolation
// when Internal is nil and retain IPv6 when both the flag and prefix are absent.
type DockerBridgeConfig struct {
	Subnet, Gateway         string
	IPv6Subnet, IPv6Gateway string
	Internal, IPv6Enabled   *bool
}

// DockerBridgeConfigFromInput decodes schema-checked action input and preserves
// the distinction between an absent flag and an explicit false.
func DockerBridgeConfigFromInput(input M) DockerBridgeConfig {
	var c DockerBridgeConfig
	c.Subnet, _ = input["subnet"].(string)
	c.Gateway, _ = input["gateway"].(string)
	c.IPv6Subnet, _ = input["ipv6_subnet"].(string)
	c.IPv6Gateway, _ = input["ipv6_gateway"].(string)
	if internal, ok := input["internal"].(bool); ok {
		c.Internal = &internal
	}
	if enabled, ok := input["ipv6_enabled"].(bool); ok {
		c.IPv6Enabled = &enabled
	}
	return c
}

func (c DockerBridgeConfig) Valid() bool {
	if !ValidDockerBridgeSubnet(c.Subnet, c.Gateway) {
		return false
	}
	if c.IPv6Subnet == "" {
		return c.IPv6Gateway == ""
	}
	if c.IPv6Enabled != nil && !*c.IPv6Enabled {
		return false
	}
	return ValidDockerIPAM("ipv6", c.IPv6Subnet, c.IPv6Gateway, "")
}
