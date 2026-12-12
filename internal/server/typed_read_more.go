package server

import (
	"sort"
	"strconv"
	"strings"

	"github.com/lrvy/unraid-cli/internal/adapters"
)

// sensorItem is one hwmon reading with a numeric value.
type sensorItem struct {
	Chip   string `json:"chip"`
	Sensor string `json:"sensor"`
	Value  int64  `json:"value"`
}

type sensorsBody struct {
	Items     []sensorItem `json:"items"`
	Available bool         `json:"available"`
	Reason    string       `json:"reason,omitempty"`
}

// sensorsBodyFrom turns the flat "hwmonX/temp1_input" table into typed rows.
func sensorsBodyFrom(f adapters.Fields) (sensorsBody, error) {
	b := sensorsBody{Items: []sensorItem{}}
	keys := make([]string, 0, len(f.Values))
	for k := range f.Values {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		chip, sensor, _ := strings.Cut(k, "/")
		if sensor == "" {
			sensor = chip
			chip = ""
		}
		n, err := strconv.ParseInt(strings.TrimSpace(f.Values[k]), 10, 64)
		if err != nil {
			// Non-numeric hwmon files are not measurements.
			continue
		}
		b.Items = append(b.Items, sensorItem{Chip: chip, Sensor: sensor, Value: n})
	}
	b.Available = len(b.Items) > 0
	if !b.Available {
		b.Reason = "no hwmon sensor inputs present"
	}
	return b, nil
}

type vmCPUCounter struct {
	TimeNS   int64 `json:"time_ns"`
	UserNS   int64 `json:"user_ns"`
	SystemNS int64 `json:"system_ns"`
}

type vmBalloon struct {
	Current   int64 `json:"current_kib"`
	Maximum   int64 `json:"maximum_kib"`
	RSS       int64 `json:"rss_kib"`
	Available int64 `json:"available_kib"`
	Unused    int64 `json:"unused_kib"`
}

type vmBlockCounter struct {
	Index      int   `json:"index"`
	ReadBytes  int64 `json:"read_bytes"`
	WriteBytes int64 `json:"write_bytes"`
}

type vmUsageBody struct {
	CPU     vmCPUCounter     `json:"cpu"`
	Balloon vmBalloon        `json:"balloon"`
	Block   []vmBlockCounter `json:"block"`
}

// usageBodyFrom parses the domstats counters into a typed tree.
func usageBodyFrom(f adapters.Fields) (vmUsageBody, error) {
	b := vmUsageBody{Block: []vmBlockCounter{}}
	blocks := map[int]*vmBlockCounter{}
	for k, v := range f.Values {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return b, err
		}
		switch k {
		case "cpu.time":
			b.CPU.TimeNS = n
		case "cpu.user":
			b.CPU.UserNS = n
		case "cpu.system":
			b.CPU.SystemNS = n
		case "balloon.current":
			b.Balloon.Current = n
		case "balloon.maximum":
			b.Balloon.Maximum = n
		case "balloon.rss":
			b.Balloon.RSS = n
		case "balloon.available":
			b.Balloon.Available = n
		case "balloon.unused":
			b.Balloon.Unused = n
		default:
			parts := strings.Split(k, ".")
			if len(parts) != 4 || parts[0] != "block" {
				continue
			}
			idx, err := strconv.Atoi(parts[1])
			if err != nil {
				continue
			}
			item := blocks[idx]
			if item == nil {
				item = &vmBlockCounter{Index: idx}
				blocks[idx] = item
			}
			if parts[2] == "rd" && parts[3] == "bytes" {
				item.ReadBytes = n
			}
			if parts[2] == "wr" && parts[3] == "bytes" {
				item.WriteBytes = n
			}
		}
	}
	for _, item := range blocks {
		b.Block = append(b.Block, *item)
	}
	sort.Slice(b.Block, func(i, j int) bool { return b.Block[i].Index < b.Block[j].Index })
	return b, nil
}
