package engine

import (
	"context"

	"nebula/internal/scheduler"
)

type placementKey struct{}

// WithPlacement passes a reservation to an executor without changing a
// command's JSON input or cache identity.
func WithPlacement(ctx context.Context, opt scheduler.Options) context.Context {
	return context.WithValue(ctx, placementKey{}, opt)
}
func Placement(ctx context.Context) scheduler.Options {
	value, _ := ctx.Value(placementKey{}).(scheduler.Options)
	return value
}
