package server

import (
	"regexp"

	"github.com/lrvy/unraid-cli/internal/adapters"
)

var mkdirQueueDigest = regexp.MustCompile(`^[0-9a-f]{64}$`)

// The queue head and the directory readback must both describe the requested
// case-0 job before its receipt can become terminal.
func verifiedMkdirReceipt(ref adapters.Reference, job string) bool {
	v := ref.Values
	return mkdirQueueDigest.MatchString(job) && ref.Ref == job && v["job"] == job &&
		v["state"] == "created" && mkdirQueueDigest.MatchString(v["generation"]) &&
		v["mode"] == "777" && v["uid"] == "99" && v["gid"] == "100"
}

// Enqueue acknowledges a queue record or an already-consumed stock row.
// Only an independently authorized start can attest to the final directory.
func verifiedQueueMkdirResult(action string, ref adapters.Reference, job string) bool {
	if action == shareQueueStart {
		return verifiedMkdirReceipt(ref, job)
	}
	if action == shareQueueUndo {
		v := ref.Values
		return mkdirQueueDigest.MatchString(job) && ref.Ref == job && v["job"] == job && mkdirQueueDigest.MatchString(v["generation"]) && (v["state"] == "canceled" || v["state"] == "abandoned")
	}
	if action != shareQueueEnqueue || job != "" && ref.Ref != job {
		return false
	}
	v := ref.Values
	return mkdirQueueDigest.MatchString(ref.Ref) && v["job"] == ref.Ref &&
		mkdirQueueDigest.MatchString(v["generation"]) && (v["state"] == "queued" || v["state"] == "accepted")
}
