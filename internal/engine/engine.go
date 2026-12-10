// Package engine runs batches of ready commands. It has no dependency on a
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
	"runtime"
	"sync"
	"sync/atomic"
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
		output, err := fn(ctx, input)
		if err != nil {
			return Result{}, err
		}
		data, err := json.Marshal(output)
		return Result{Output: data}, err
	}
}

type Command struct {
	ID    ID
	Input json.RawMessage
}

const PreviewLimit = 16 << 10

type Result struct {
	Output  json.RawMessage `json:"output,omitempty"`
	Error   string          `json:"error,omitempty"`
	Cache   *CacheInfo      `json:"cache,omitempty"`
	Timing  *Timing         `json:"timing,omitempty"`
	Failure *Failure        `json:"failure,omitempty"`
}

// CacheInfo is execution metadata. Only Output or Error reaches orchestration.
type CacheInfo struct {
	Status string `json:"status"`
	Key    string `json:"key,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// A turn ends with either a final JSON value or a batch of ready commands.
type Turn struct {
	Changes
	Commands []Command
	Output   json.RawMessage
}

type Advance func([]Result) (Turn, error)

// Run describes a single execution. Definition pins the code, input and
// execution profile supplied by the adapter. History is optional.
type Run struct {
	ID          string
	Definition  string
	History     History
	Resume      bool
	Steps       Registry
	Parallelism int
	Observe     func(Observation)
	// Verify checks recorded results that reference external state before replay.
	Verify func(context.Context, string, json.RawMessage) error
}

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// Execute advances orchestration on the calling goroutine. A batch has two
// commit points: before effects start, and before results reach orchestration.
func (r Run) Execute(ctx context.Context, next Advance) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	j, err := r.open(ctx)
	if err != nil {
		return nil, err
	}
	var results []Result
	for {
		if err := ctx.Err(); err != nil {
			return nil, j.cancel(ctx, nil)
		}
		turn, err := next(results)
		if ctx.Err() != nil {
			return nil, j.cancel(ctx, nil)
		}
		if err == nil {
			err = r.validate(j, turn)
		}
		if err != nil || turn.Output != nil {
			return j.finish(ctx, turn, err)
		}
		results, err = r.dispatch(ctx, j, turn)
		if err != nil {
			return nil, err
		}
	}
}

func (r Run) validate(j *journal, turn Turn) error {
	switch {
	case turn.Output != nil && len(turn.Commands) != 0:
		return errors.New("pipeline returned with unjoined work")
	case turn.Output == nil && len(turn.Commands) == 0:
		return errors.New("pipeline stalled: pending promise with no ready steps")
	case turn.Output != nil && !json.Valid(turn.Output):
		return errors.New("pipeline did not return JSON")
	}
	// Check the whole batch before dispatch. Replayed commands never need
	// live handlers, but must still match the original graph and input hashes.
	for _, cmd := range turn.Commands {
		if !json.Valid(cmd.Input) {
			return fmt.Errorf("invocation %d: invalid JSON input", cmd.ID)
		}
		if j.replaying() && j.past[j.version].Kind == Dispatched {
			continue
		}
		i := int(cmd.ID) - 1
		var name string
		switch {
		case cmd.ID <= 0 || i >= len(j.trace.Nodes)+len(turn.Invocations):
			return fmt.Errorf("unknown invocation %d", cmd.ID)
		case i < len(j.trace.Nodes):
			name = j.trace.Nodes[i].target()
		default:
			name = turn.Invocations[i-len(j.trace.Nodes)].target()
		}
		if r.Steps[name] == nil {
			return fmt.Errorf("step %q is not registered for this run", name)
		}
	}
	return nil
}

func (r Run) dispatch(ctx context.Context, j *journal, turn Turn) ([]Result, error) {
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
	if err := j.commit(ctx, Event{Kind: Dispatched, Changes: turn.Changes, Attempts: attempts}); err != nil {
		return nil, err
	}
	if replay {
		results, err := j.results()
		if err != nil || r.Verify == nil {
			return results, err
		}
		for i, result := range results {
			if result.Error != "" {
				continue
			}
			node := j.trace.Nodes[turn.Commands[i].ID-1]
			if err := r.Verify(ctx, node.target(), result.Output); err != nil {
				return nil, fmt.Errorf("recover %s (%d): %w", node.Name, node.ID, err)
			}
		}
		return results, nil
	}
	results := r.executeBatch(ctx, j.trace.Nodes, turn.Commands)
	if err := ctx.Err(); err != nil {
		return nil, j.cancel(ctx, results)
	}
	return results, j.commit(ctx, Event{Kind: Completed, Results: results})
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

// A single command stays on the caller. For fan-out use at most one worker
// per slot, writing directly into the result's position in request order.
func (r Run) executeBatch(ctx context.Context, nodes []Node, commands []Command) []Result {
	results := make([]Result, len(commands))
	work := func(i int) {
		cmd := commands[i]
		handler := r.Steps[nodes[cmd.ID-1].target()]
		if r.History == nil && r.Observe == nil {
			results[i] = execute(ctx, handler, cmd.Input)
			return
		}
		start := time.Now().UnixMicro()
		stepCtx := ctx
		if r.Observe != nil {
			r.Observe(Observation{ID: cmd.ID, At: start, Status: "running"})
			stepCtx = context.WithValue(ctx, observerKey{}, observer{cmd.ID, r.Observe})
		}
		result := execute(stepCtx, handler, cmd.Input)
		result.Timing = &Timing{StartedAt: start, EndedAt: time.Now().UnixMicro()}
		results[i] = result
		if r.Observe != nil {
			status := "passed"
			if result.Error != "" {
				status = "failed"
			}
			r.Observe(Observation{ID: cmd.ID, At: result.Timing.EndedAt, Status: status})
		}
	}
	if len(commands) == 1 || r.Parallelism == 1 {
		for i := range commands {
			if ctx.Err() != nil {
				break
			}
			work(i)
		}
		return results
	}
	limit := r.Parallelism
	if limit <= 0 {
		limit = max(2, runtime.GOMAXPROCS(0))
	}
	var cursor atomic.Int64
	var wg sync.WaitGroup
	for range min(limit, len(commands)) {
		wg.Go(func() {
			for ctx.Err() == nil {
				i := int(cursor.Add(1)) - 1
				if i >= len(commands) {
					return
				}
				work(i)
			}
		})
	}
	wg.Wait()
	return results
}
