package orchestration

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/grafana/sobek"
	"github.com/grafana/sobek/parser"

	"nebula/internal/engine"
	"nebula/internal/scheduler"
)

type reply struct {
	resolve, reject func(any) error
}

// The VM saves the current pipeline ID when registering promise reactions.
// Each reaction restores its own scope, even across parallel child pipelines.
type scopes struct{ current engine.ID }

func (s *scopes) Grab() any         { return s.current }
func (s *scopes) Resumed(value any) { s.current = value.(engine.ID) }
func (s *scopes) Exited()           { s.current = 0 }

func (p *Program) Run(ctx context.Context, input json.RawMessage, steps engine.Registry) (json.RawMessage, error) {
	return p.Execute(ctx, input, engine.Run{Steps: steps})
}

// ExecuteFile selects the recorded compiler before loading imports. A valid
// v1 entry need not pass the v2 compiler's module checks.
func ExecuteFile(ctx context.Context, filename, root string, input json.RawMessage, run engine.Run) (json.RawMessage, error) {
	return execute(ctx, input, run, func(version string) (*Program, error) {
		return compileFile(filename, root, version)
	})
}

// Execute reuses a compiled program. A v1 history needs the original single
// source instead of its v2 bundle.
func (p *Program) Execute(ctx context.Context, input json.RawMessage, run engine.Run) (json.RawMessage, error) {
	return execute(ctx, input, run, func(version string) (*Program, error) {
		if version == legacyVersion {
			return compileV1(p.filename, p.modules.source)
		}
		return p, nil
	})
}

// One goroutine owns the VM. Workers never settle JS promises.
func execute(ctx context.Context, input json.RawMessage, run engine.Run, prepare func(string) (*Program, error)) (json.RawMessage, error) {
	if !json.Valid(input) {
		return nil, errors.New("expected a JSON pipeline input")
	}
	version, err := versionForRun(ctx, &run)
	if err != nil {
		return nil, err
	}
	p, err := prepare(version)
	if err != nil {
		return nil, err
	}
	if run.History != nil {
		if h, ok := run.History.(loadedHistory); ok && version == currentVersion {
			p = h.compatibleBuild(p)
		}
		run.Definition = fmt.Sprintf("%s:%x:%x:%x", version, p.digest, sha256.Sum256(input), sha256.Sum256([]byte(run.Definition)))
		// Check a saved wake-up before evaluating any module code.
		if run.ExpectedVersion != 0 {
			h, ok := run.History.(loadedHistory)
			if !ok || len(h.events) != run.ExpectedVersion || h.events[len(h.events)-1].Kind != engine.Waiting {
				return nil, engine.ErrConflict
			}
			if h.events[0].Definition != run.Definition {
				return nil, engine.ErrDiverged
			}
		}
	}
	vm := sobek.New()
	vm.SetParserOptions(parser.WithDisableSourceMaps)
	vm.SetMaxCallStackSize(1024)
	var scope scopes
	vm.SetAsyncContextTracker(&scope)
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

	var turn engine.Turn
	var lastID engine.ID
	pending := make(map[engine.ID]reply)
	if err := vm.Set("__nebulaScope", func(call sobek.FunctionCall) sobek.Value {
		if len(call.Arguments) != 0 {
			scope.current = engine.ID(call.Arguments[0].ToInteger())
		}
		return vm.ToValue(int(scope.current))
	}); err != nil {
		return nil, err
	}
	if err := vm.Set("__nebulaDeclare", func(kind, name string, parent engine.ID, data, control []engine.ID, handler string) int {
		lastID++
		turn.Invocations = append(turn.Invocations, engine.Invocation{
			ID: lastID, Kind: kind, Name: name, Handler: handler, Parent: parent, Data: data, Control: control,
		})
		return int(lastID)
	}); err != nil {
		return nil, err
	}
	if err := vm.Set("__nebulaSettle", func(id engine.ID, status string) {
		turn.Settled = append(turn.Settled, engine.Settlement{ID: id, Status: status})
	}); err != nil {
		return nil, err
	}
	var policyApplied bool
	if err := vm.Set("__nebulaPolicy", func(raw string) {
		if run.ApplyPolicy != nil {
			policyApplied = true
			if err := run.ApplyPolicy(raw); err != nil {
				panic(vm.NewGoError(err))
			}
		}
	}); err != nil {
		return nil, err
	}
	var scheduling map[engine.ID]*scheduler.Options
	if err := vm.Set("__nebulaSchedule", func(id engine.ID, raw string) {
		var options scheduler.Options
		if err := json.Unmarshal([]byte(raw), &options); err != nil {
			panic(vm.NewGoError(err))
		}
		if err := options.Validate(); err != nil {
			panic(vm.NewGoError(err))
		}
		if scheduling == nil {
			scheduling = make(map[engine.ID]*scheduler.Options)
		}
		scheduling[id] = &options
	}); err != nil {
		return nil, err
	}
	var policies map[engine.ID]*engine.Retry
	if err := vm.Set("__nebulaRetry", func(id engine.ID, attempts int, delayMs, maxDelayMs int64, exponential bool) {
		if policies == nil {
			policies = make(map[engine.ID]*engine.Retry)
		}
		policies[id] = &engine.Retry{Attempts: attempts, DelayMs: delayMs, MaxDelayMs: maxDelayMs, Exponential: exponential}
	}); err != nil {
		return nil, err
	}
	err = vm.Set("__nebulaRequest", func(id engine.ID, payload string) *sobek.Promise {
		promise, resolve, reject := vm.NewPromise()
		turn.Commands = append(turn.Commands, engine.Command{ID: id, Input: json.RawMessage(payload), Retry: policies[id], Options: scheduling[id]})
		delete(scheduling, id)
		delete(policies, id)
		pending[id] = reply{resolve, reject}
		return promise
	})
	if err != nil {
		return nil, err
	}

	var root *sobek.Promise
	return run.Execute(ctx, func(results []engine.Result) (engine.Turn, error) {
		turn = engine.Turn{}
		if root == nil {
			value, err := start(sobek.Undefined(), vm.ToValue(string(input)))
			if err != nil {
				return engine.Turn{}, err
			}
			root = value.Export().(*sobek.Promise)
			// A root without options also completes policy discovery.
			// Later runs need not wait for this pipeline to finish.
			if run.ApplyPolicy != nil && !policyApplied {
				if err := run.ApplyPolicy("{}"); err != nil {
					return turn, err
				}
			}
		} else {
			// Each resolution drains JS microtasks, possibly requesting more work.
			for _, result := range results {
				call, ok := pending[result.Invocation]
				if !ok {
					return turn, fmt.Errorf("no pending request for invocation %d", result.Invocation)
				}
				delete(pending, result.Invocation)
				var err error
				if result.Error != "" {
					err = call.reject(result.Error)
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
				return turn, errors.New("pipeline failed with an unprintable rejection")
			}
			return turn, fmt.Errorf("pipeline failed: %s", message.String())
		}
		if len(unhandled) != 0 {
			return turn, errors.New("unhandled promise rejection in pipeline")
		}
		if root.State() == sobek.PromiseStateFulfilled {
			// A race winner or a caught Promise.all rejection can settle the
			// root before its siblings. Let already dispatched work finish.
			// Return output alongside any *new* requests so the engine still
			// rejects unjoined work before starting it.
			if len(pending) != 0 && len(turn.Commands) == 0 {
				return turn, nil
			}
			if !sobek.IsString(root.Result()) {
				return turn, errors.New("pipeline did not return JSON")
			}
			turn.Output = json.RawMessage(root.Result().String())
		}
		return turn, nil
	})
}
