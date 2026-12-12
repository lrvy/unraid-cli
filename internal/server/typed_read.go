package server

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/lrvy/unraid-cli/internal/adapters"
)

// Typed read bodies. The adapters keep the native string tables; this layer
// turns them into structured JSON so every documented field has a real type
// instead of an untyped bag of strings.

type arrayDisks struct {
	Present  int `json:"present"`
	Missing  int `json:"missing"`
	Disabled int `json:"disabled"`
	Invalid  int `json:"invalid"`
}

type arrayStatusBody struct {
	State           string     `json:"state"`
	StateEnum       string     `json:"state_enum"`
	FSState         string     `json:"fs_state"`
	FSStateEnum     string     `json:"fs_state_enum"`
	StartMode       string     `json:"start_mode"`
	Started         bool       `json:"started"`
	ConfigValid     bool       `json:"config_valid"`
	SuperblockClean bool       `json:"superblock_clean"`
	MoverActive     bool       `json:"mover_active"`
	Disks           arrayDisks `json:"disks"`
}

type parityStatusBody struct {
	State       string `json:"state"`
	StateEnum   string `json:"state_enum"`
	Action      string `json:"action"`
	Active      bool   `json:"active"`
	Position    int64  `json:"position"`
	Size        int64  `json:"size"`
	Speed       int64  `json:"speed"`
	Elapsed     int64  `json:"elapsed"`
	Errors      int64  `json:"errors"`
	Corrections int64  `json:"corrections"`
}


// Enum names are the proto enum value identifiers so the JSON body and the
// IDL stay in lockstep.
func arrayStateEnumName(raw string) string {
	switch raw {
	case "STARTED", "STOPPED", "NEW_ARRAY", "STARTING", "STOPPING":
		return "ARRAY_STATE_" + raw
	}
	if len(raw) > 6 && raw[:6] == "ERROR:" {
		return "ARRAY_STATE_ERROR"
	}
	return "ARRAY_STATE_UNKNOWN"
}

func fsStateEnumName(raw string) string {
	switch raw {
	case "Started":
		return "FS_STATE_STARTED"
	case "Stopped":
		return "FS_STATE_STOPPED"
	}
	return "FS_STATE_UNKNOWN"
}

func asBool(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "yes", "true", "on", "1", "e":
		return true
	case "no", "false", "off", "0", "-":
		return false
	}
	return false
}

func asInt(f adapters.Fields, key string) (int64, error) {
	raw := f.Values[key]
	if raw == "" {
		return 0, nil
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", key, err)
	}
	return n, nil
}

func arrayStatusBodyFrom(f adapters.Fields) (arrayStatusBody, error) {
	var b arrayStatusBody
	b.State = f.Values["mdState"]
	b.StateEnum = arrayStateEnumName(b.State)
	b.FSState = f.Values["fsState"]
	b.FSStateEnum = fsStateEnumName(b.FSState)
	b.StartMode = f.Values["startMode"]
	b.Started = b.State == "STARTED" && b.FSState == "Started"
	b.ConfigValid = asBool(f.Values["configValid"])
	b.SuperblockClean = asBool(f.Values["sbClean"])
	b.MoverActive = asBool(f.Values["shareMoverActive"])
	for key, dst := range map[string]*int{
		"mdNumDisks":    &b.Disks.Present,
		"mdNumMissing":  &b.Disks.Missing,
		"mdNumDisabled": &b.Disks.Disabled,
		"mdNumInvalid":  &b.Disks.Invalid,
	} {
		n, err := asInt(f, key)
		if err != nil {
			return b, err
		}
		*dst = int(n)
	}
	return b, nil
}

func parityStatusBodyFrom(f adapters.Fields) (parityStatusBody, error) {
	var b parityStatusBody
	b.State = f.Values["mdState"]
	b.StateEnum = arrayStateEnumName(b.State)
	b.Action = f.Values["mdResyncAction"]
	for key, dst := range map[string]*int64{
		"mdResync":     &b.Position,
		"mdResyncSize": &b.Size,
		"mdResyncDt":   &b.Speed,
		"mdResyncPos":  &b.Elapsed,
		"sbSyncErrs":   &b.Errors,
		"mdResyncCorr": &b.Corrections,
	} {
		n, err := asInt(f, key)
		if err != nil {
			return b, err
		}
		*dst = n
	}
	b.Active = strings.TrimSpace(f.Values["mdResync"]) != "" && f.Values["mdResync"] != "0"
	return b, nil
}
