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
}

func classify(err error) *Failure {
	var process interface{ ExitCode() int }
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return &Failure{Kind: "timeout"}
	case errors.Is(err, context.Canceled):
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
	ID     ID
	At     int64
	Status string
	Stream string
	Bytes  []byte
}

type observerKey struct{}

type observer struct {
	id   ID
	emit func(Observation)
}

type logWriter struct {
	observer
	stream string
	out    io.Writer
}

// LogWriter mirrors a handler's stream to its invocation's observer.
func LogWriter(ctx context.Context, stream string, out io.Writer) io.Writer {
	if o, ok := ctx.Value(observerKey{}).(observer); ok {
		return &logWriter{o, stream, out}
	}
	return out
}

func (w logWriter) Write(data []byte) (int, error) {
	w.emit(Observation{ID: w.id, At: time.Now().UnixMicro(), Stream: w.stream, Bytes: data})
	if w.out == nil {
		return len(data), nil
	}
	return w.out.Write(data)
}
