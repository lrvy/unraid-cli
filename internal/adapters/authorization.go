package adapters

import (
	"context"
	"errors"
	"slices"
)

// WithGrant carries the exact action and normalized resource keys approved by
// the gateway. Native writers fail closed even if invoked outside dispatch.
type grantKey struct{}
type grant struct {
	action string
	keys   []string
}

func WithGrant(ctx context.Context, action string, keys []string) context.Context {
	return context.WithValue(ctx, grantKey{}, grant{action, slices.Clone(keys)})
}
func authorize(ctx context.Context, action string, keys ...string) error {
	g, ok := ctx.Value(grantKey{}).(grant)
	if !ok || g.action != action || !slices.Equal(g.keys, keys) {
		return errors.New("missing native operation grant")
	}
	return nil
}
func verb(prefix string, start bool) string {
	if start {
		return prefix + ".start"
	}
	return prefix + ".stop"
}
