package local

import (
	"context"
	"encoding/json"
	"time"

	"nebula/internal/engine"
	"nebula/internal/resource"
)

// RegisterProbe returns a function that unregisters a child after Wait.
type RegisterProbe func(context.Context, func() resource.Usage) func()

// WithSampler registers a read-only probe for the lifetime of each child.
// The agent owns the sampling cadence; standalone commands do no polling.
func WithSampler(ctx context.Context, register RegisterProbe) context.Context {
	return context.WithValue(ctx, samplerKey{}, register)
}

type samplerKey struct{}

type traceKey struct{}

// WithTraceParent supplies an optional per-attempt W3C context. Only an
// operator can enable propagation; ordinary builds retain their original env.
func WithTraceParent(ctx context.Context, parent func(context.Context) string) context.Context {
	return context.WithValue(ctx, traceKey{}, parent)
}

func TraceParent(ctx context.Context) string {
	if parent, ok := ctx.Value(traceKey{}).(func(context.Context) string); ok {
		return parent(ctx)
	}
	return ""
}

func watch(ctx context.Context, pid int, group string, start time.Time) func() {
	register, _ := ctx.Value(samplerKey{}).(RegisterProbe)
	if register == nil {
		return nil
	}
	probe := resource.OpenProbe(pid, group)
	remove := register(ctx, func() resource.Usage {
		u := probe.Sample()
		u.ProcessUs = time.Since(start).Microseconds()
		return u
	})
	return func() {
		remove()
		probe.Close()
	}
}

// Keep measurements local to each workspace operation, including failures.
func measured[I, O any](fn func(context.Context, I, *resource.Usage) (O, error)) engine.Handler {
	return func(ctx context.Context, input json.RawMessage) (engine.Result, error) {
		var usage resource.Usage
		step := engine.Step(func(ctx context.Context, arg I) (O, error) {
			return fn(ctx, arg, &usage)
		})
		result, err := step(ctx, input)
		if usage != (resource.Usage{}) {
			result.Usage = &usage
		}
		return result, err
	}
}
