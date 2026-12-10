// Package engine runs batches of ready commands. It has no dependency on a
// particular language runtime, filesystem or module loader.
package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
)

type Handler func(context.Context, json.RawMessage) (json.RawMessage, error)
type Registry map[string]Handler

// Step decodes a single JSON input. Use a struct for multiple named fields.
func Step[I, O any](fn func(context.Context, I) (O, error)) Handler {
	return func(ctx context.Context, payload json.RawMessage) (json.RawMessage, error) {
		var input I
		if err := json.Unmarshal(payload, &input); err != nil {
			return nil, fmt.Errorf("decode input: %w", err)
		}
		output, err := fn(ctx, input)
		if err != nil {
			return nil, err
		}
		return json.Marshal(output)
	}
}

type Command struct {
	Step  string
	Input json.RawMessage
}

type Result struct {
	Output json.RawMessage
	Err    error
}

// A turn ends with either a final JSON value or a batch of ready commands.
type Turn struct {
	Commands []Command
	Output   json.RawMessage
}

type Advance func([]Result) (Turn, error)

// Run advances orchestration on the calling goroutine. Each batch executes
// concurrently, but results are delivered in request order, never finish order.
func Run(ctx context.Context, steps Registry, next Advance) (json.RawMessage, error) {
	var results []Result
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		turn, err := next(results)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil {
			return nil, err
		}
		if turn.Output != nil {
			if len(turn.Commands) != 0 {
				return nil, errors.New("pipeline returned with unjoined work")
			}
			return turn.Output, nil
		}
		if len(turn.Commands) == 0 {
			return nil, errors.New("pipeline stalled: pending promise with no ready steps")
		}
		// Check the entire batch before allowing any effects.
		for _, cmd := range turn.Commands {
			if steps[cmd.Step] == nil {
				return nil, fmt.Errorf("step %q is not registered for this run", cmd.Step)
			}
			if !json.Valid(cmd.Input) {
				return nil, fmt.Errorf("step %q: invalid JSON input", cmd.Step)
			}
		}
		results = make([]Result, len(turn.Commands))
		var wg sync.WaitGroup
		for i, cmd := range turn.Commands {
			wg.Go(func() {
				output, err := steps[cmd.Step](ctx, cmd.Input)
				if err == nil && !json.Valid(output) {
					err = errors.New("invalid JSON result")
				}
				results[i] = Result{Output: output, Err: err}
			})
		}
		wg.Wait()
	}
}
