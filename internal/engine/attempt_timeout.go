package engine

import (
	"context"
	"fmt"
	"time"
)

// ErrAttemptTimeout distinguishes an attempt's own deadline from a parent
// turn ending, preemption, or shutdown. Only the former is a step timeout.
var ErrAttemptTimeout = fmt.Errorf("step timeout: %w", context.DeadlineExceeded)

// AttemptDeadline is fixed by the authorization, including across adoption.
// Queueing and offer negotiation happen before this clock starts.
func (n *Node) AttemptDeadline() int64 {
	if n.Options == nil || n.Options.TimeoutMs == 0 || n.AuthorizedAt == 0 {
		return 0
	}
	return n.AuthorizedAt + n.Options.TimeoutMs*1000
}

type attemptDeadlineKey struct{}

type attemptLimit struct {
	deadline time.Time
	armed    bool
}

// WithAttemptDeadline starts one physical attempt. The parent owns ties,
// measured at the same precision as the durable authorization.
func WithAttemptDeadline(ctx context.Context, deadline time.Time) (context.Context, context.CancelFunc) {
	parent, ok := ctx.Deadline()
	armed := !ok || deadline.UnixMicro() < parent.UnixMicro()
	ctx = context.WithValue(ctx, attemptDeadlineKey{}, attemptLimit{deadline, armed})
	if !armed {
		return ctx, func() {}
	}
	return context.WithDeadlineCause(ctx, deadline, ErrAttemptTimeout)
}

// AttemptDeadline returns the authorization's deadline in Unix microseconds,
// or zero if unset. A shorter turn deadline must not become the agent's
// independent timeout if ownership changes.
func AttemptDeadline(ctx context.Context) int64 {
	if limit, ok := ctx.Value(attemptDeadlineKey{}).(attemptLimit); ok {
		return limit.deadline.UnixMicro()
	}
	return 0
}

// AttemptErr also checks the clock: the handler and the deadline timer can
// become runnable together, and a late success must not win that race.
func AttemptErr(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		if context.Cause(ctx) == ErrAttemptTimeout {
			return ErrAttemptTimeout
		}
		return err
	}
	if limit, _ := ctx.Value(attemptDeadlineKey{}).(attemptLimit); limit.armed && !time.Now().Before(limit.deadline) {
		return ErrAttemptTimeout
	}
	return nil
}
