package adapters

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const connectAccountConfig = "/boot/config/plugins/dynamix.my.servers/configs/connect.json"
const connectStatusFile = "/var/local/emhttp/connectStatus.json"

// AccountStatus projects the persisted Connect configuration and the last
// transport event. Neither identifies a user or confirms a consent request.
type AccountStatus struct {
	CredentialConfigured bool       `json:"credential_configured"`
	LastConnectionStatus string     `json:"last_connection_status,omitempty"`
	ObservedAt           *time.Time `json:"observed_at,omitempty"`
}

func (n *NativeIdentity) AccountStatus(ctx context.Context) (AccountStatus, error) {
	if err := ctx.Err(); err != nil {
		return AccountStatus{}, err
	}
	var out AccountStatus
	// The 4.37.12 WebUI checks only the presence of the remote API key here.
	// Avoid its broader server-state endpoint, which also returns identity,
	// network and license data.
	config, err := systemFile(n.path(connectAccountConfig), 1<<20)
	haveConfig := err == nil
	if haveConfig {
		defer clear(config)
		var view *struct {
			Key *string `json:"apikey"`
		}
		if json.Unmarshal(config, &view) != nil || view == nil {
			return AccountStatus{}, errTarget
		}
		out.CredentialConfigured = view.Key != nil && strings.TrimSpace(*view.Key) != ""
	} else if !errors.Is(err, fs.ErrNotExist) {
		return AccountStatus{}, errTarget
	}

	status, err := systemFile(n.path(connectStatusFile), 64<<10)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			if haveConfig {
				return out, nil
			}
			// On a fresh install the WebUI treats absent Connect config as an
			// unset key, and absent transport status as no event. Establish the
			// native installation and both observation roots before reporting it.
			web, wErr := os.Stat(n.path("/usr/local/emhttp/plugins/dynamix.my.servers/include/state.php"))
			conf, cErr := os.Stat(filepath.Dir(n.path(connectAccountConfig)))
			live, lErr := os.Stat(n.path("/var/local/emhttp/var.ini"))
			if wErr == nil && web.Mode().IsRegular() && cErr == nil && conf.IsDir() && lErr == nil && live.Mode().IsRegular() {
				return out, nil
			}
		}
		return AccountStatus{}, errTarget
	}
	defer clear(status)
	var event struct {
		Status    string `json:"connectionStatus"`
		Timestamp int64  `json:"timestamp"`
	}
	if json.Unmarshal(status, &event) != nil || event.Timestamp <= 0 || event.Timestamp > 253402300799999 {
		return AccountStatus{}, errTarget
	}
	switch event.Status {
	case "PRE_INIT", "CONNECTING", "CONNECTED", "PING_FAILURE", "ERROR_RETRYING":
		at := time.UnixMilli(event.Timestamp).UTC()
		out.LastConnectionStatus = event.Status
		out.ObservedAt = &at
		return out, nil
	default:
		return AccountStatus{}, errTarget
	}
}

func (f FakeIdentity) AccountStatus(context.Context) (AccountStatus, error) {
	defer f.locked("accountStatus")()
	if f.Fail["host"] || f.Versions["host"] == "" {
		return AccountStatus{}, errTarget
	}
	observed := f.Clock.UTC()
	return AccountStatus{LastConnectionStatus: "PRE_INIT", ObservedAt: &observed}, nil
}
