package engine

import (
	"context"
	"strconv"
)

// WithInvocation restores a named step's identity on a remote execution host.
// The agent reports progress by execution token, not via a local observer.
func WithInvocation(ctx context.Context, run string, id ID) context.Context {
	return &observer{Context: ctx, run: run, id: id}
}

// IdempotencyKey identifies one logical step across attempts and execution
// hosts. Anonymous runs have no stable identity. Hash only on demand.
func IdempotencyKey(ctx context.Context) string {
	run, id, _ := ObservedAttempt(ctx)
	if run == "" || id <= 0 {
		return ""
	}
	return digest([]byte("nebula:step:v1\x00" + run + "\x00" + strconv.Itoa(int(id))))
}
