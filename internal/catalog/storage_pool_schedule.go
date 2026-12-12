package catalog

import (
	"errors"
	"slices"
	"strings"
)

const PoolConvert = "storage.pool.balance.convert.start"

func PoolScheduleAction(id string) bool {
	switch id {
	case "storage.pool.btrfs.balance.schedule.update", "storage.pool.btrfs.scrub.schedule.update", "storage.pool.zfs.scrub.schedule.update":
		return true
	}
	return false
}

func poolScheduleSchema(id string) Schema {
	input := Schema{Type: "object"}
	for _, mode := range []string{"disabled", "hourly", "daily", "weekly", "monthly"} {
		props := map[string]Schema{"pool": targetSchema("pool"), "mode": pattern("^" + mode + "$")}
		required := []string{"pool", "mode"}
		switch mode {
		case "disabled":
		case "hourly":
			props["interval"] = Schema{Type: "integer", Minimum: 1, Maximum: 8}
			required = append(required, "interval")
		default:
			props["hour"] = Schema{Type: "integer", Maximum: 23}
			props["minute"] = Schema{Type: "integer", Maximum: 55}
			required = append(required, "hour", "minute")
			if mode == "weekly" {
				props["day"] = Schema{Type: "integer", Maximum: 6}
				required = append(required, "day")
			}
			if mode == "monthly" {
				props["day_of_month"] = Schema{Type: "integer", Minimum: 1, Maximum: 31}
				required = append(required, "day_of_month")
			}
		}
		if mode != "disabled" && strings.Contains(id, ".balance.") {
			props["usage"] = Schema{Type: "integer", Maximum: 100}
		}
		input.OneOf = append(input.OneOf, Object(props, required...))
	}
	return input
}

func validatePoolSchedule(in M) error {
	for _, field := range []string{"day", "hour", "minute", "usage"} {
		if n, ok := in[field].(float64); ok && n < 0 {
			return errors.New("negative schedule field")
		}
	}
	if val, ok := in["minute"].(float64); ok && int(val)%5 != 0 {
		return errors.New("minute requires a five minute increment")
	}
	if val, ok := in["interval"].(float64); ok && !slices.Contains([]int{1, 2, 3, 4, 6, 8}, int(val)) {
		return errors.New("unsupported hourly interval")
	}
	return nil
}
