package server

import (
	"github.com/lrvy/unraid-cli/internal/adapters"
)

func ethernetChange(op operation) adapters.EthernetChange {
	address, _ := op.input["address"].(string)
	mtu, _ := op.input["mtu"].(float64)
	vlan, _ := op.input["vlan_id"].(float64)
	confirm, _ := op.input["confirm"].(bool)
	return adapters.EthernetChange{Address: address, MTU: int(mtu), VLAN: int(vlan), Confirm: confirm}
}
