package orchestration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/grafana/sobek"
	"github.com/grafana/sobek/parser"

	"nebula/internal/engine"
)

type reply struct {
	step            string
	resolve, reject func(any) error
}

// Run owns one VM on one goroutine. Only plain commands and results cross
// the boundary to workers. In particular, workers never settle JS promises.
func (p *Program) Run(ctx context.Context, input json.RawMessage, steps engine.Registry) (json.RawMessage, error) {
	if !json.Valid(input) {
		return nil, errors.New("expected a JSON pipeline input")
	}
	vm := sobek.New()
	vm.SetParserOptions(parser.WithDisableSourceMaps)
	vm.SetMaxCallStackSize(1024)
	// String conversion can itself execute JS and throw. Keep it inside the VM.
	describe, _ := sobek.AssertFunction(vm.Get("String"))
	stop := context.AfterFunc(ctx, func() { vm.Interrupt(ctx.Err()) })
	defer stop()

	unhandled := make(map[*sobek.Promise]bool)
	vm.SetPromiseRejectionTracker(func(p *sobek.Promise, op sobek.PromiseRejectionOperation) {
		if op == sobek.PromiseRejectionReject {
			unhandled[p] = true
		} else {
			delete(unhandled, p)
		}
	})
	entry, err := vm.RunProgram(p.code)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, err
	}
	if len(unhandled) != 0 {
		return nil, errors.New("unhandled promise rejection during pipeline definition")
	}
	start, ok := sobek.AssertFunction(entry)
	if !ok {
		return nil, errors.New("invalid orchestration entry point")
	}

	var ready []engine.Command
	var pending []reply
	err = vm.Set("__nebulaRequest", func(name, payload string) *sobek.Promise {
		promise, resolve, reject := vm.NewPromise()
		ready = append(ready, engine.Command{Step: name, Input: json.RawMessage(payload)})
		pending = append(pending, reply{name, resolve, reject})
		return promise
	})
	if err != nil {
		return nil, err
	}

	var root *sobek.Promise
	return engine.Run(ctx, steps, func(results []engine.Result) (engine.Turn, error) {
		if root == nil {
			value, err := start(sobek.Undefined(), vm.ToValue(string(input)))
			if err != nil {
				return engine.Turn{}, err
			}
			root = value.Export().(*sobek.Promise)
		} else {
			// Each resolution drains JS microtasks, possibly requesting more work.
			batch := pending
			pending = nil
			for i, result := range results {
				call := batch[i]
				var err error
				if result.Err != nil {
					err = call.reject(fmt.Sprintf("%s: %v", call.step, result.Err))
				} else {
					err = call.resolve(string(result.Output))
				}
				if err != nil {
					return engine.Turn{}, err
				}
			}
		}
		if root.State() == sobek.PromiseStateRejected {
			message, err := describe(sobek.Undefined(), root.Result())
			if err != nil {
				return engine.Turn{}, errors.New("pipeline failed with an unprintable rejection")
			}
			return engine.Turn{}, fmt.Errorf("pipeline failed: %s", message.String())
		}
		if len(unhandled) != 0 {
			return engine.Turn{}, errors.New("unhandled promise rejection in pipeline")
		}
		turn := engine.Turn{Commands: ready}
		ready = nil
		if root.State() == sobek.PromiseStateFulfilled {
			if !sobek.IsString(root.Result()) {
				return engine.Turn{}, errors.New("pipeline did not return JSON")
			}
			turn.Output = json.RawMessage(root.Result().String())
			if !json.Valid(turn.Output) {
				return engine.Turn{}, errors.New("pipeline did not return JSON")
			}
		}
		return turn, nil
	})
}
