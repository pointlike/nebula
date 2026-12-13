package engine

import (
	"context"
	"errors"
	"io"
	"time"
)

// Times are Unix microseconds, small enough to round-trip through JavaScript.
type Timing struct {
	StartedAt int64 `json:"startedAt"`
	EndedAt   int64 `json:"endedAt,omitempty"`
}

type Failure struct {
	Kind     string `json:"kind"`
	ExitCode *int   `json:"exitCode,omitempty"`
	lost     bool   // live transport signal; only the owner can decide to repeat
}

// A wire error is not a handler failure. In particular, output encoding
// can fail after a successful side effect and must never trigger a retry.
type protocolError struct {
	kind string
	error
}

func (e protocolError) Unwrap() error { return e.error }

// InvalidInput marks a handler's decoding or argument validation error.
func InvalidInput(err error) error { return protocolError{"invalid-input", err} }

// InvalidResult marks an unusable result after a handler may have performed
// its side effects. Unlike an ordinary handler failure, it cannot be retried.
func InvalidResult(err error) error { return protocolError{"invalid-result", err} }

func IsInvalidInput(err error) bool {
	var p protocolError
	return errors.As(err, &p) && p.kind == "invalid-input"
}

// IsInvalidResult distinguishes encoding failures after a handler returned
// from ordinary handler errors when forwarding results to another host.
func IsInvalidResult(err error) bool {
	var p protocolError
	return errors.As(err, &p) && p.kind == "invalid-result"
}

func classify(err error) *Failure {
	var protocol protocolError
	var process interface{ ExitCode() int }
	switch {
	case errors.As(err, &protocol):
		return &Failure{Kind: protocol.kind}
	case errors.Is(err, context.DeadlineExceeded):
		return &Failure{Kind: "timeout"}
	case errors.Is(err, ErrIndeterminate), errors.Is(err, ErrConflict), errors.Is(err, ErrDiverged):
		return &Failure{Kind: "indeterminate"}
	case errors.Is(err, context.Canceled), errors.Is(err, ErrCanceled):
		return &Failure{Kind: "canceled"}
	case errors.As(err, &process):
		code := process.ExitCode()
		return &Failure{Kind: "process", ExitCode: &code}
	default:
		return &Failure{Kind: "handler"}
	}
}

// Observation is advisory progress, never a replay decision. Observers must
// accept concurrent calls and copy Bytes before returning if retaining it.
type Observation struct {
	Attempt int
	ID      ID
	At      int64
	Status  string
	Stream  string
	Bytes   []byte
}

type observerKey struct{}

// Keep the handler's identity and optional progress callback in one
// allocation. Other context values (including cancellation) pass through.
type observer struct {
	context.Context
	run     string
	attempt int
	id      ID
	emit    func(Observation)
}

func (o *observer) Value(key any) any {
	if key == (observerKey{}) {
		return o
	}
	return o.Context.Value(key)
}

// ObservedAttempt identifies the work behind a handler call. Only local
// execution has an attempt number; agents report progress by opaque token.
func ObservedAttempt(ctx context.Context) (run string, id ID, attempt int) {
	if o, ok := ctx.Value(observerKey{}).(*observer); ok {
		return o.run, o.id, o.attempt
	}
	return "", 0, 0
}

type logWriter struct {
	*observer
	stream string
	out    io.Writer
}

// LogWriter mirrors a handler's stream to its invocation's observer.
func LogWriter(ctx context.Context, stream string, out io.Writer) io.Writer {
	if o, ok := ctx.Value(observerKey{}).(*observer); ok && o.emit != nil {
		return &logWriter{o, stream, out}
	}
	if out == nil {
		return io.Discard
	}
	return out
}

func (w logWriter) Write(data []byte) (int, error) {
	w.emit(Observation{Attempt: w.attempt, ID: w.id, At: time.Now().UnixMicro(), Stream: w.stream, Bytes: data})
	if w.out == nil {
		return len(data), nil
	}
	return w.out.Write(data)
}
