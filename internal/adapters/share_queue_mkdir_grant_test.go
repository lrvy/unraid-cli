package adapters

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestShareQueueDirectoryGrantCannotAuthorizeAnotherTarget(t *testing.T) {
	_, state := NewFake()
	f := FakeShares{state}
	r := ShareQueueDispatch{Operation: "mkdir", Share: "media", Path: "notes", Generation: strings.Repeat("0", 64), Job: strings.Repeat("1", 64)}
	ctx := t.Context()
	start := WithGrant(ctx, startSearch, []string{"host", "share:media"})
	other := WithGrant(ctx, startSearch, []string{"host", "share:other"})
	create := WithGrant(ctx, "shares.directory.create", []string{"share:media"})
	for _, wrong := range []context.Context{
		ctx, start, WithShareQueueDirectoryGrant(ctx, "media"),
		WithShareQueueDirectoryGrant(create, "media"), WithShareQueueDirectoryGrant(start, "other"),
		WithGrant(WithShareQueueDirectoryGrant(other, "other"), startSearch, []string{"host", "share:media"}),
	} {
		if _, err := f.DispatchQueue(wrong, startSearch, r); !errors.Is(err, ErrNotApplied) || state.Calls[startSearch] != 0 {
			t.Fatal("incomplete create/start authority reached dispatch")
		}
	}
	if !r.authorized(WithShareQueueDirectoryGrant(start, "media"), startSearch) {
		t.Fatal("both exact grants refused")
	}
}
