package orchestration

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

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

func ExecuteFile(ctx context.Context, filename, root string, input json.RawMessage, run engine.Run) (json.RawMessage, error) {
	return ExecutePortableFile(ctx, filename, root, input, run, 0)
}

func (p *Program) Execute(ctx context.Context, input json.RawMessage, run engine.Run) (json.RawMessage, error) {
	return p.execute(ctx, input, run, 0)
}

// Module initialization and discovery use the same restricted runtime. The
// execution bridge is installed only after initialization has succeeded.
func newVM(ctx context.Context) (*sobek.Runtime, rejections, func() bool) {
	vm := sobek.New()
	vm.SetParserOptions(parser.WithDisableSourceMaps)
	vm.SetMaxCallStackSize(1024)
	unhandled := make(rejections)
	var sequence uint64
	vm.SetPromiseRejectionTracker(func(p *sobek.Promise, op sobek.PromiseRejectionOperation) {
		if op == sobek.PromiseRejectionReject {
			sequence++
			unhandled[p] = sequence
		} else {
			delete(unhandled, p)
		}
	})
	return vm, unhandled, context.AfterFunc(ctx, func() { vm.Interrupt(ctx.Err()) })
}

var typedEntry = sobek.MustCompile("input", `Object.getOwnPropertyDescriptor(__entry.default, "__nebulaMetadata")?.value?.inputs !== undefined`, true)

// Automatic wakes must validate the waiting prefix before module evaluation.
// Hand that same prefix to the engine without loading checkpoints twice.
type wakeHistory struct {
	engine.History
	events []engine.Event
}

func usePrefix(run *engine.Run, events []engine.Event) {
	if run.Signals == nil {
		run.Signals, _ = run.History.(engine.SignalReader)
	}
	if events == nil {
		events = []engine.Event{} // a checked, empty prefix is still authoritative
	}
	run.History = &wakeHistory{run.History, events}
}

func (h *wakeHistory) Load(ctx context.Context, id string) ([]engine.Event, error) {
	// Only the first replay may use this prefix. A child delivery or a
	// timer can wake the same owner again, with a longer journal.
	if h.events == nil {
		return h.History.Load(ctx, id)
	}
	events := h.events
	h.events = nil
	return events, nil
}

// One goroutine owns the VM. Workers never settle JS promises. A suspension
// unwinds this frame before the local supervisor waits for a child.
func (p *Program) executeVM(ctx context.Context, input json.RawMessage, run engine.Run, portableTimeout time.Duration) (json.RawMessage, error) {
	if (len(input) != 0 || run.ExpectedVersion != 0) && !json.Valid(input) {
		return nil, errors.New("expected a JSON pipeline input")
	}
	run.Input = input
	if portableTimeout > 0 {
		// Record exactly the input used for the fingerprint, even when the
		// CLI omitted --input. Serialize only if the run actually suspends.
		run.ResumeData = func() ([]byte, error) {
			s := p.snapshot()
			s.Input, s.Jobs, s.Timeout, s.Previews = string(run.Input), run.Parallelism, portableTimeout, !run.Private
			s.ChildDepth = run.ChildDepth
			return json.Marshal(s)
		}
	}
	fingerprint := func() string {
		return fmt.Sprintf("sobek:%d:%x:%x:%x", run.ChildDepth, p.digest, sha256.Sum256(run.Input), sha256.Sum256([]byte(run.Definition)))
	}
	if run.ExpectedVersion != 0 {
		if !run.Resume || run.History == nil {
			return nil, engine.ErrConflict
		}
		events, err := run.History.Load(ctx, run.ID)
		if err != nil {
			return nil, err
		}
		if len(events) != run.ExpectedVersion || events[len(events)-1].Kind != engine.Waiting {
			return nil, engine.ErrConflict
		}
		run.Definition = fingerprint()
		if events[0].Definition != run.Definition {
			return nil, engine.ErrDiverged
		}
		usePrefix(&run, events)
	}
	vm, unhandled, stop := newVM(ctx)
	defer stop()
	next, err := p.bindVM(ctx, vm, unhandled, &run)
	if err != nil {
		return nil, err
	}
	if run.History != nil && run.ExpectedVersion == 0 {
		run.Definition = fingerprint()
	}
	output, err := run.Execute(ctx, next)
	if run.ChildDepth > 0 {
		// The parent's catch block sees the same message as a durable
		// delivery. Source-map diagnostics are for the outer caller only.
		return output, err
	}
	return output, p.diagnose(err)
}

// bindVM initializes the pipeline and returns its synchronous promise pump.
// Only its caller decides how to execute (or simulate) the requested work.
func (p *Program) bindVM(ctx context.Context, vm *sobek.Runtime, unhandled rejections, run *engine.Run) (engine.Advance, error) {
	var scope scopes
	vm.SetAsyncContextTracker(&scope)
	// String conversion can itself execute JS and throw. Keep it inside the VM.
	describe, _ := sobek.AssertFunction(vm.Get("String"))
	initError := func(err error) error {
		failure := definitionError(describe, err)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return p.diagnose(failure)
	}
	entry, err := vm.RunProgram(p.code)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, initError(err)
	}
	// Reuse the initialized VM. An absent input and an explicit JSON null
	// are distinct for pipelines that declare an object schema.
	if len(run.Input) == 0 {
		typed, err := vm.RunProgram(typedEntry)
		if err != nil {
			return nil, initError(err)
		}
		run.Input = json.RawMessage("null")
		if typed.ToBoolean() {
			run.Input = json.RawMessage("{}")
		}
	}
	if len(unhandled) != 0 {
		return nil, p.diagnose(unhandled.failure(vm, "unhandled promise rejection during pipeline definition"))
	}
	start, ok := sobek.AssertFunction(entry)
	if !ok {
		return nil, errors.New("invalid orchestration entry point")
	}

	var turn engine.Turn
	var lastID engine.ID
	if p.telemetry {
		if err := installTelemetry(vm, &turn); err != nil {
			return nil, initError(err)
		}
		if err := vm.Set("__nebulaProgress", func(call sobek.FunctionCall) sobek.Value {
			if scope.current < 1 || scope.current > lastID {
				panic(vm.NewTypeError("Report progress inside a pipeline"))
			}
			turn.ReportProgress(scope.current, progressSample(vm, call))
			return sobek.Undefined()
		}); err != nil {
			return nil, initError(err)
		}
	}
	if p.events && run.ID != "" {
		if err := vm.GlobalObject().DefineDataProperty("__nebulaRunID", vm.ToValue(run.ID), sobek.FLAG_FALSE, sobek.FLAG_FALSE, sobek.FLAG_FALSE); err != nil {
			return nil, initError(err)
		}
	}
	pending := make(map[engine.ID]reply)
	if err := vm.Set("__nebulaScope", func(call sobek.FunctionCall) sobek.Value {
		if len(call.Arguments) != 0 {
			scope.current = engine.ID(call.Arguments[0].ToInteger())
		}
		return vm.ToValue(int(scope.current))
	}); err != nil {
		return nil, initError(err)
	}
	if err := vm.Set("__nebulaDeclare", func(kind, name string, parent engine.ID, data, control []engine.ID, handler string) int {
		lastID++
		turn.Invocations = append(turn.Invocations, engine.Invocation{
			ID: lastID, Kind: kind, Name: name, Handler: handler, Parent: parent, Data: data, Control: control,
		})
		return int(lastID)
	}); err != nil {
		return nil, initError(err)
	}
	if err := vm.Set("__nebulaSettle", func(id engine.ID, status string) {
		turn.Settled = append(turn.Settled, engine.Settlement{ID: id, Status: status})
	}); err != nil {
		return nil, initError(err)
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
		return nil, initError(err)
	}
	var scheduling map[engine.ID]*scheduler.Options
	if err := vm.Set("__nebulaSchedule", func(id engine.ID, raw string) {
		var options scheduler.Options
		if err := json.Unmarshal([]byte(raw), &options); err != nil {
			panic(vm.NewGoError(err))
		}
		// VM globals are callable directly, even from untyped pipelines.
		// Resolution and replay supply pins on the host side only.
		if env := options.Environment; env != nil && env.Pin != nil {
			panic(vm.NewTypeError("orchestration cannot supply an environment pin"))
		}
		if err := options.Validate(); err != nil {
			panic(vm.NewGoError(err))
		}
		if scheduling == nil {
			scheduling = make(map[engine.ID]*scheduler.Options)
		}
		scheduling[id] = &options
	}); err != nil {
		return nil, initError(err)
	}
	var policies map[engine.ID]*engine.Retry
	if err := vm.Set("__nebulaRetry", func(id engine.ID, attempts int, delayMs, maxDelayMs int64, exponential bool) {
		if policies == nil {
			policies = make(map[engine.ID]*engine.Retry)
		}
		policies[id] = &engine.Retry{Attempts: attempts, DelayMs: delayMs, MaxDelayMs: maxDelayMs, Exponential: exponential}
	}); err != nil {
		return nil, initError(err)
	}
	if err := vm.Set("__nebulaRequest", func(call sobek.FunctionCall) sobek.Value {
		id := engine.ID(call.Argument(0).ToInteger())
		cmd := engine.Command{
			ID: id, Input: json.RawMessage(call.Argument(1).String()),
			Retry: policies[id], Options: scheduling[id], Recovery: call.Argument(3).String(),
		}
		promise, resolve, reject := vm.NewPromise()
		turn.Commands = append(turn.Commands, cmd)
		delete(scheduling, id)
		delete(policies, id)
		pending[id] = reply{resolve, reject}
		return vm.ToValue(promise)
	}); err != nil {
		return nil, initError(err)
	}

	var root *sobek.Promise
	return func(results []engine.Result) (engine.Turn, error) {
		turn = engine.Turn{}
		if root == nil {
			value, err := start(sobek.Undefined(), vm.ToValue(string(run.Input)), vm.ToValue(run.ChildDepth > 0))
			if err != nil {
				return engine.Turn{}, definitionError(describe, err)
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
					return engine.Turn{}, definitionError(describe, err)
				}
			}
		}
		if root.State() == sobek.PromiseStateRejected {
			message, err := describe(sobek.Undefined(), root.Result())
			if err != nil {
				return turn, rejection(vm, root.Result(), errors.New("pipeline failed with an unprintable rejection"))
			}
			return turn, rejection(vm, root.Result(), fmt.Errorf("pipeline failed: %s", message.String()))
		}
		if len(unhandled) != 0 {
			return turn, unhandled.failure(vm, "unhandled promise rejection in pipeline")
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
	}, nil
}
