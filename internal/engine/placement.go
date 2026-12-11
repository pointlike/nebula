package engine

import (
	"context"

	"nebula/internal/scheduler"
)

type placementKey struct{}

// WithPlacement passes a reservation and execution pin to an executor
// without changing the command's JSON input.
func WithPlacement(ctx context.Context, opt scheduler.Options) context.Context {
	if opt.Environment != nil {
		// Never expose a mutable reference to a journaled or shared pin.
		opt = opt.Clone()
	}
	return context.WithValue(ctx, placementKey{}, opt)
}
func Placement(ctx context.Context) scheduler.Options {
	value, _ := ctx.Value(placementKey{}).(scheduler.Options)
	return value
}
