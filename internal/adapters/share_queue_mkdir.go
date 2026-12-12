package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"path/filepath"
	"unicode/utf8"

	"github.com/lrvy/unraid-cli/internal/catalog"
)

type shareQueueDirectoryGrantKey struct{}

type shareQueueDirectoryGrant struct{ action, share string }

// WithShareQueueDirectoryGrant records the gateway's independent directory
// creation permission for this exact queue action and share.
func WithShareQueueDirectoryGrant(ctx context.Context, share string) context.Context {
	g, _ := ctx.Value(grantKey{}).(grant)
	if (g.action != enqueueSearch && g.action != startSearch && g.action != undoShareQueue) || !safe(share) || authorize(ctx, g.action, "host", "share:"+share) != nil {
		return ctx
	}
	return context.WithValue(ctx, shareQueueDirectoryGrantKey{}, shareQueueDirectoryGrant{g.action, share})
}

func (r ShareQueueDispatch) authorized(ctx context.Context, action string) bool {
	keys, err := r.keys()
	if err != nil || authorize(ctx, action, keys...) != nil {
		return false
	}
	if r.Operation == "mkdir" {
		switch action {
		case enqueueSearch:
			if r.Job != "" {
				return false
			}
		case startSearch, undoShareQueue:
			if !jobDigest.MatchString(r.Job) {
				return false
			}
		default:
			return false
		}
		return ctx.Value(shareQueueDirectoryGrantKey{}) == (shareQueueDirectoryGrant{action, r.Share})
	}
	return true
}

// nativeMkdir matches the original Control.php case-0 record to exactly one
// share-relative destination. Only the typed request supplies filesystem paths.
func (r ShareQueueDispatch) nativeMkdir(raw []byte, shareRoot string) bool {
	if r.Operation != "mkdir" || !catalog.ValidShareQueueDirectoryPath(r.Path) || !utf8.Valid(raw) {
		return false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	tok, err := d.Token()
	if err != nil || tok != json.Delim('{') {
		return false
	}
	fields := make(map[string]json.Token, 9)
	for d.More() {
		k, err := d.Token()
		key, ok := k.(string)
		if err != nil || !ok {
			return false
		}
		if _, duplicate := fields[key]; duplicate || len(fields) >= 9 {
			return false
		}
		value, err := d.Token()
		if err != nil {
			return false
		}
		fields[key] = value
	}
	tok, err = d.Token()
	if err != nil || tok != json.Delim('}') || len(fields) != 9 {
		return false
	}
	if _, err = d.Token(); err != io.EOF {
		return false
	}

	// Title and task may be localized; none of the display text is executed.
	_, title := fields["title"].(string)
	_, task := fields["task"].(string)
	return title && task && fields["action"] == json.Number("0") &&
		fields["source"] == filepath.Join(shareRoot, filepath.Dir(r.Path)) &&
		fields["target"] == filepath.Base(r.Path) && fields["sparse"] == "" && fields["zfs"] == "" &&
		(fields["H"] == "" || fields["H"] == "H") &&
		(fields["exist"] == "" || fields["exist"] == "--ignore-existing")
}
