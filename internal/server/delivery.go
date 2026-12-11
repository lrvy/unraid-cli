package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"time"

	"github.com/lrvy/unraid-cli/internal/adapters"
	"github.com/lrvy/unraid-cli/internal/auth"
	"github.com/lrvy/unraid-cli/internal/disk"
	"github.com/lrvy/unraid-cli/internal/runs"
)

var notificationRef = regexp.MustCompile("^[A-Za-z0-9_-]{1,128}$")

// Persist the recipient's correlation key before invoking the native notifier.
// This also permits observation after a crash between acceptance and receipt save.
func notificationIntent(endpoint string) runs.Result {
	evidence := M{"ref": "unraid-agent-" + disk.ID(), "delivery": "unconfirmed"}
	if endpoint != "" {
		evidence["receipt_source"] = disk.Hash([]byte(endpoint))
	}
	return runs.Result{Target: "host", Status: "pending", Evidence: evidence}
}

// The native notify script returns an event reference when it accepts a
// message. Only the administrator-selected recipient can attest to delivery.
func (s *Server) sendNotification(w http.ResponseWriter, ctx context.Context, op operation, rec runs.Run) {
	ctx = adapters.WithGrant(ctx, op.a.ID, op.targets)
	result := &rec.Results[0]
	evidence := result.Evidence.(M)
	event := evidence["ref"].(string)
	ref, err := s.System.Send(ctx, event, op.input["message"].(string))
	switch {
	case errors.Is(err, adapters.ErrNotApplied):
		result.Status = "failed"
		evidence["delivery"] = "not_sent"
	case err == nil && ref.Ref == event:
		result.Status = "pending"
		evidence["delivery"] = "pending"
	default:
		result.Status = "unknown"
	}
	rec.Status = result.Status
	if s.runs.Save(rec) != nil {
		internal(w)
		return
	}
	actionReply(w, op.a, rec)
}

var receiptClient = &http.Client{
	Timeout:       3 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// Recipient fields must have a single value before they can attest to a run.
type receiptField struct {
	value string
	seen  bool
}

func (f *receiptField) UnmarshalJSON(data []byte) error {
	if f.seen {
		return errors.New("duplicate recipient receipt field")
	}
	f.seen = true
	return json.Unmarshal(data, &f.value)
}

func (s *Server) observeDelivery(ctx context.Context, rec runs.Run) (runs.Run, error) {
	if len(rec.Results) != 1 {
		return rec, nil
	}
	result := &rec.Results[0]
	ev, ok := result.Evidence.(M)
	if !ok {
		return rec, nil
	}
	ref, _ := ev["ref"].(string)
	if !notificationRef.MatchString(ref) {
		return rec, nil
	}
	if ev["delivery"] == nil && rec.Status == "succeeded" {
		rec.Status, result.Status, ev["delivery"] = "pending", "pending", "pending"
	}
	if rec.Status == "pending" && ev["delivery"] == "unconfirmed" {
		// The writer's lease is gone, without a recorded acknowledgement.
		rec.Status, result.Status = "unknown", "unknown"
	}
	endpoint := auth.From(ctx).State.NotificationReceiptURL
	if (rec.Status != "pending" && rec.Status != "unknown") || endpoint == "" || ev["receipt_source"] != disk.Hash([]byte(endpoint)) {
		return rec, nil
	}
	u, err := url.JoinPath(endpoint, ref)
	if err != nil {
		return rec, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return rec, nil
	}
	resp, err := receiptClient.Do(req)
	if err != nil {
		return rec, nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return rec, nil
	}
	const limit = 4096
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	var ack struct{ Ref, Status receiptField }
	if err != nil || len(raw) > limit || json.Unmarshal(raw, &ack) != nil || ack.Ref.value != ref {
		return rec, nil
	}
	switch ack.Status.value {
	case "pending":
		result.Status = "pending"
	case "confirmed":
		result.Status = "succeeded"
	case "denied":
		result.Status = "failed"
	default:
		return rec, nil
	}
	rec.Status, ev["delivery"] = result.Status, ack.Status.value
	return rec, nil
}
