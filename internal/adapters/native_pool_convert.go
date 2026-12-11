package adapters

import (
	"slices"
	"sort"
	"strings"
)

const poolConvertAction = "storage.pool.balance.convert.start"

type btrfsConversion struct {
	data, metadata string
	minMembers     int
}

var btrfsConversions = map[string]btrfsConversion{
	"single":  {"single", "dup", 2},
	"raid0":   {"raid0", "raid1", 2},
	"raid1":   {"raid1", "raid1", 2},
	"raid1c3": {"raid1c3", "raid1c3", 3},
	"raid1c4": {"raid1c4", "raid1c4", 4},
	"raid10":  {"raid10", "raid10", 4},
	"raid5":   {"raid5", "raid1", 3},
	"raid6":   {"raid6", "raid1c3", 4},
}

// A running or interrupted conversion can leave mixed profiles. Retain every
// observed data and metadata profile so one matching block group cannot suffice.
func btrfsProfiles(out string) (data, meta []string, ok bool) {
	for line := range strings.SplitSeq(out, "\n") {
		header, _, found := strings.Cut(strings.TrimSpace(line), ":")
		if !found {
			continue
		}
		kind, profile, found := strings.Cut(header, ", ")
		if !found {
			continue
		}
		profile = strings.ToLower(profile)
		if kind != "Data" && kind != "Metadata" && kind != "Data+Metadata" {
			continue
		}
		if !slices.Contains([]string{"single", "dup", "raid0", "raid1", "raid1c3", "raid1c4", "raid10", "raid5", "raid6"}, profile) {
			return nil, nil, false
		}
		if kind != "Metadata" {
			data = append(data, profile)
		}
		if kind != "Data" {
			meta = append(meta, profile)
		}
	}
	sort.Strings(data)
	sort.Strings(meta)
	return slices.Compact(data), slices.Compact(meta), len(data) > 0 && len(meta) > 0
}

func (j poolJob) input() string {
	if j.Profile != "" {
		return j.Profile
	}
	return j.Operation
}
