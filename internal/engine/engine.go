// Package engine schedules ready commands. It has no dependency on a
// particular language runtime, filesystem or module loader.
package engine

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

type Handler func(context.Context, json.RawMessage) (Result, error)
type Registry map[string]Handler

// Step decodes a single JSON input. Use a struct for multiple named fields.
func Step[I, O any](fn func(context.Context, I) (O, error)) Handler {
	return func(ctx context.Context, payload json.RawMessage) (Result, error) {
		var input I
		if err := json.Unmarshal(payload, &input); err != nil {
			return Result{}, fmt.Errorf("decode input: %w", err)
		}
		return encode(fn(ctx, input))
	}
}

// Step2 decodes a two-element JSON array into positional arguments.
func Step2[A, B, O any](fn func(context.Context, A, B) (O, error)) Handler {
	return func(ctx context.Context, payload json.RawMessage) (Result, error) {
		var a A
		var b B
		// Decode directly into the two destinations. A fixed-size array
		// would silently accept missing or extra arguments.
		args := []any{&a, &b}
		if err := json.Unmarshal(payload, &args); err != nil {
			return Result{}, fmt.Errorf("decode input: %w", err)
		}
		if len(args) != 2 {
			return Result{}, errors.New("expected two step arguments")
		}
		return encode(fn(ctx, a, b))
	}
}

func encode[O any](output O, err error) (Result, error) {
	if err != nil {
		return Result{}, err
	}
	data, err := json.Marshal(output)
	return Result{Output: data}, err
}

type Command struct {
	ID    ID
	Input json.RawMessage
}

const PreviewLimit = 16 << 10

type Result struct {
	// Set by the engine, regardless of what the handler returns.
	Invocation ID              `json:"invocation,omitempty"`
	Output     json.RawMessage `json:"output,omitempty"`
	Error      string          `json:"error,omitempty"`
	Cache      *CacheInfo      `json:"cache,omitempty"`
	Timing     *Timing         `json:"timing,omitempty"`
	Failure    *Failure        `json:"failure,omitempty"`
}

// CacheInfo is execution metadata. Only Output or Error reaches orchestration.
type CacheInfo struct {
	Status string `json:"status"`
	Key    string `json:"key,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// A turn may return no commands while previously dispatched work is pending.
type Turn struct {
	Changes
	Commands []Command
	Output   json.RawMessage
}

// Advance is called first with nil, then with one or more newly completed
// results in delivery order, identified by invocation rather than position.
type Advance func([]Result) (Turn, error)

// Run describes a single execution. Definition pins the code, input and
// execution profile supplied by the adapter. History is optional.
type Run struct {
	ID         string
	Definition string
	History    History
	Resume     bool
	Steps      Registry
	// Optional factories keyed by pipeline handler, local to one execution.
	Scopes      map[string]func() *Scope
	active      scopes
	Parallelism int
	Observe     func(Observation)
	// Verify checks recorded results that reference external state before replay.
	Verify func(context.Context, string, json.RawMessage) error
}

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// Execute advances orchestration only on the calling goroutine. Each dispatch
// is committed before the workers see it; each delivery is committed before
// next sees it. Neither waits for unrelated outstanding attempts.
func (r Run) Execute(ctx context.Context, next Advance) (output json.RawMessage, err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	j, err := r.open(ctx)
	if err != nil {
		return nil, err
	}
	if len(r.Scopes) != 0 {
		r.active = make(scopes)
		defer func() {
			if cleanup := r.active.close(); cleanup != nil {
				output, err = nil, errors.Join(err, cleanup)
			}
		}()
	}
	var pool *workers
	var results []Result
	for ctx.Err() == nil {
		turn, err := next(results)
		if ctx.Err() != nil {
			break
		}
		if j.version == len(j.past) && len(turn.Commands) != 0 {
			if err := r.checkResume(j.trace.Nodes, turn.Settled); err != nil {
				return nil, err
			}
		}
		cleanup := j.releaseScopes(r.active, results, turn.Settled)
		if err == nil && cleanup == nil {
			err = r.validate(j, turn)
		}
		if err != nil || cleanup != nil || turn.Output != nil {
			// A rejected root (e.g. Promise.all) can leave other attempts
			// outstanding. Record their outcomes without resuming the VM.
			remaining := pool.drain()
			if ctx.Err() != nil {
				return nil, j.cancel(ctx, remaining)
			}
			return j.finish(ctx, turn, err, cleanup, remaining)
		}

		if len(turn.Commands) != 0 {
			if err := j.dispatch(ctx, turn); err != nil {
				return nil, err
			}
		} else if len(turn.Invocations) != 0 || len(turn.Settled) != 0 {
			// A branch can settle without making another request.
			if err := j.commit(ctx, Event{Kind: Advanced, Changes: turn.Changes}); err != nil {
				return nil, err
			}
		}
		if j.replaying() {
			results = EventAt(j.past, j.version).Results
			if err := j.commit(ctx, Event{Kind: Completed}); err != nil {
				return nil, err
			}
			continue
		}

		if len(turn.Commands) == 1 && j.trace.pending == 1 {
			// No other work can make progress. Keep serial pipelines inline.
			cmd := turn.Commands[0]
			results = []Result{r.work(ctx, cmd, r.handler(&j.trace.Nodes[cmd.ID-1]))}
		} else {
			if pool == nil {
				pool = newWorkers(ctx, r)
				defer pool.stop()
			}
			pool.submit(turn.Commands, j.trace.Nodes)
			results = pool.take()
		}
		if ctx.Err() != nil {
			return nil, j.cancel(ctx, append(results, pool.drain()...))
		}
		if err := j.commit(ctx, Event{Kind: Completed, Results: results}); err != nil {
			return nil, err
		}
	}
	return nil, j.cancel(ctx, pool.drain())
}

func (r Run) validate(j *journal, turn Turn) error {
	switch {
	case turn.Output != nil && (len(turn.Commands) != 0 || j.trace.pending != 0):
		return errors.New("pipeline returned with unjoined work")
	case turn.Output == nil && len(turn.Commands) == 0 && j.trace.pending == 0:
		return errors.New("pipeline stalled: pending promise with no ready steps")
	case turn.Output != nil && !json.Valid(turn.Output):
		return errors.New("pipeline did not return JSON")
	}
	// Check the whole batch before dispatch. Replayed commands never need
	// live handlers, but must still match the original graph and input hashes.
	var closed map[ID]bool
	for _, cmd := range turn.Commands {
		if !json.Valid(cmd.Input) {
			return fmt.Errorf("invocation %d: invalid JSON input", cmd.ID)
		}
		if j.replaying() && j.past[j.version].Kind == Dispatched {
			continue
		}
		step := invocation(j.trace.Nodes, turn.Invocations, cmd.ID)
		if step == nil {
			return fmt.Errorf("unknown invocation %d", cmd.ID)
		}
		if r.Steps[step.target()] == nil {
			if closed == nil && len(turn.Settled) != 0 {
				closed = settledIDs(turn.Settled)
			}
			if err := r.bind(j.trace.Nodes, turn.Invocations, closed, step); err != nil {
				return err
			}
		}
	}
	return nil
}

func (j *journal) dispatch(ctx context.Context, turn Turn) error {
	attempts := make([]Attempt, len(turn.Commands))
	replay := j.replaying()
	for i, cmd := range turn.Commands {
		attempts[i] = Attempt{Invocation: cmd.ID, Number: 1}
		if j.store != nil {
			attempts[i].InputHash = digest(cmd.Input)
			if !replay && len(cmd.Input) <= PreviewLimit {
				attempts[i].Input = cmd.Input
			}
		}
	}
	return j.commit(ctx, Event{Kind: Dispatched, Changes: turn.Changes, Attempts: attempts})
}

func execute(ctx context.Context, handler Handler, input json.RawMessage) Result {
	result, err := handler(ctx, input)
	switch {
	case err != nil:
		return Result{Error: cmp.Or(err.Error(), "step failed"), Cache: result.Cache, Failure: classify(err)}
	case !json.Valid(result.Output):
		return Result{Error: "invalid JSON result", Cache: result.Cache, Failure: &Failure{Kind: "invalid-result"}}
	default:
		return result
	}
}

func notStarted(id ID, err error) Result {
	return Result{Invocation: id, Error: err.Error(), Failure: classify(err)}
}

func (r Run) work(ctx context.Context, cmd Command, handler Handler) Result {
	if err := ctx.Err(); err != nil {
		return notStarted(cmd.ID, err)
	}
	var timing *Timing
	if r.History != nil || r.Observe != nil {
		timing = &Timing{StartedAt: time.Now().UnixMicro()}
	}
	if r.Observe != nil {
		r.Observe(Observation{ID: cmd.ID, At: timing.StartedAt, Status: "running"})
		ctx = context.WithValue(ctx, observerKey{}, observer{cmd.ID, r.Observe})
	}
	result := execute(ctx, handler, cmd.Input)
	result.Invocation = cmd.ID
	if timing != nil {
		timing.EndedAt = time.Now().UnixMicro()
		result.Timing = timing
	}
	if r.Observe != nil {
		status := "passed"
		if result.Error != "" {
			status = "failed"
		}
		r.Observe(Observation{ID: cmd.ID, At: timing.EndedAt, Status: status})
	}
	return result
}
