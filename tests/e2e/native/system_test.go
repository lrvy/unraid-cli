//go:build linux && amd64 && integration

package native_test

import (
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

func testSystemReports(t *testing.T, call nativeRead) {
	host := map[string]any{"target": "host"}
	t.Run("clock", func(t *testing.T) {
		var reply struct{ Time time.Time }
		before := time.Now().Truncate(time.Second)
		call(t, "system.time.get", host, &reply)
		if reply.Time.Before(before) || reply.Time.After(time.Now()) {
			t.Fatal("agent clock did not fall between the guest observations")
		}
	})
	t.Run("host", func(t *testing.T) {
		uptime := func() int64 {
			t.Helper()
			b, err := os.ReadFile("/proc/uptime")
			if err != nil || len(strings.Fields(string(b))) == 0 {
				t.Fatal("cannot read kernel uptime")
			}
			s, err := strconv.ParseFloat(strings.Fields(string(b))[0], 64)
			if err != nil || s < 0 {
				t.Fatal("invalid kernel uptime")
			}
			return int64(s)
		}
		name, err := os.Hostname()
		if err != nil {
			t.Fatal(err)
		}
		before := uptime()
		var reply struct {
			Hostname string
			Uptime   *int64 `json:"uptime_seconds"`
		}
		call(t, "system.info.get", host, &reply)
		if reply.Hostname != name || reply.Uptime == nil || *reply.Uptime < before || *reply.Uptime > uptime() {
			t.Fatal("agent hostname or uptime differs from the guest")
		}
	})
}
