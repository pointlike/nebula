package orchestration

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"time"

	"github.com/grafana/sobek"
	"github.com/grafana/sobek/parser"

	"nebula/internal/engine"
	"nebula/internal/scheduler"
)

type reply struct {
	resolve, reject func(any) error
}

// Never expose a Go Result or Failure to the VM. Project only the public
// fields from the delivered outcome, identically for live runs and replay.
func requestFailure(result engine.Result) map[string]any {
	reason := map[string]any{"message": result.Error, "kind": "unknown", "attempt": result.Attempt}
	if f := result.Failure; f != nil && f.Kind != "" {
		reason["kind"] = f.Kind
		if f.Kind == "process" && f.ExitCode != nil {
			reason["exitCode"] = *f.ExitCode
		}
	}
	return reason
}

// Promise reactions restore the SDK's control scope. Parallel map callbacks
// have distinct scopes but still belong to the same pipeline invocation.
type scopes struct{ root, current *sobek.Object }

func (s *scopes) Grab() any         { return s.current }
func (s *scopes) Resumed(value any) { s.current = value.(*sobek.Object) }
func (s *scopes) Exited()           { s.current = s.root }

func (s *scopes) parent() engine.ID {
	if parent := s.current.Get("parent"); parent != nil {
		return engine.ID(parent.ToInteger())
	}
	return 0
}

func (p *Program) Run(ctx context.Context, input json.RawMessage, steps engine.Registry) (json.RawMessage, error) {
	return p.Execute(ctx, input, engine.Run{Steps: steps})
}

func (p *Program) Execute(ctx context.Context, input json.RawMessage, run engine.Run) (json.RawMessage, error) {
	return p.launch(ctx, input, run, launchOptions{started: time.Now()})
}

type launchOptions struct {
	started  time.Time
	timeout  time.Duration
	portable bool
}

// A standalone launch needs the entry's limits before sizing the local tree.
// Hand its initialized VM to the first turn only; no VM survives suspension.
type boundVM struct {
	vm   *sobek.Runtime
	next engine.Advance
}

func (p *Program) launch(ctx context.Context, input json.RawMessage, run engine.Run, opts launchOptions) (json.RawMessage, error) {
	// The coordinator has already resolved its submission before admission.
	// Automatic wakes must also verify the journal before running any JS.
	if run.Children != nil || run.ExpectedVersion != 0 {
		return p.execute(ctx, input, run, portableLimits{}, nil)
	}
	if opts.timeout < 0 || run.Parallelism < 0 || run.Parallelism > MaxJobs {
		return nil, errors.New("invalid parallelism or timeout")
	}
	if len(input) != 0 && !json.Valid(input) {
		return nil, errors.New("expected a JSON pipeline input")
	}
	// Bound initialization even before the descriptor is available. Charge
	// compilation and initialization to the final turn budget as well.
	exec := ctx
	if opts.portable {
		var cancel context.CancelFunc
		exec, cancel = context.WithDeadline(ctx, opts.started.Add(cmp.Or(opts.timeout, DefaultTimeout)))
		defer cancel()
	}
	run.Input = input
	vm, unhandled, stop := newVM(exec)
	var m Metadata
	next, err := p.bindEntry(exec, vm, unhandled, &run, &m)
	stop()
	if err != nil {
		return nil, err
	}
	if err := exec.Err(); err != nil {
		return nil, err
	}
	run.Parallelism = cmp.Or(run.Parallelism, m.Jobs)
	if opts.timeout == 0 && m.TimeoutMs != 0 {
		opts.timeout = time.Duration(m.TimeoutMs) * time.Millisecond
		var cancel context.CancelFunc
		exec, cancel = context.WithDeadline(ctx, opts.started.Add(opts.timeout))
		defer cancel()
	}
	var limits portableLimits
	if opts.portable && run.History != nil {
		if run.Parallelism == 0 {
			run.Parallelism = max(2, runtime.GOMAXPROCS(0))
		}
		limits = portableLimits{run.Parallelism, cmp.Or(opts.timeout, DefaultTimeout)}
		if !run.Resume {
			run.StartData, err = p.portableData(&run, limits)
			if err != nil {
				return nil, err
			}
		}
	}
	return p.execute(exec, run.Input, run, limits, &boundVM{vm, next})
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

// Do not serialize input schemas on the run path. Ordinary pipelines without
// limits skip JSON conversion entirely.
var entryLimits = sobek.MustCompile("limits", `((m) => {
	if (m?.jobs === undefined && m?.timeoutMs === undefined && m?.queueTimeoutMs === undefined) return;
	return JSON.stringify({jobs: m.jobs, timeoutMs: m.timeoutMs, queueTimeoutMs: m.queueTimeoutMs});
})(Object.getOwnPropertyDescriptor(__entry.default, "__nebulaMetadata")?.value)`, true)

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

// Fingerprint binds a compiled program to its exact input and host grants.
// A fresh rerun must check this against the source before opening a journal.
func (p *Program) Fingerprint(input json.RawMessage, depth int, profile string) string {
	return fmt.Sprintf("sobek:%d:%x:%x:%x", depth, p.digest, sha256.Sum256(input), sha256.Sum256([]byte(profile)))
}

// One goroutine owns the VM. Workers never settle JS promises. A suspension
// unwinds this frame before the local supervisor waits for a child.
func (p *Program) executeVM(ctx context.Context, input json.RawMessage, run engine.Run, limits portableLimits, first *boundVM) (json.RawMessage, error) {
	if first == nil && (len(input) != 0 || run.ExpectedVersion != 0) && !json.Valid(input) {
		return nil, errors.New("expected a JSON pipeline input")
	}
	run.Input = input
	if limits.timeout > 0 {
		// A fresh root already captured this exact launch. Children and
		// manual resumes only need to serialize it if they suspend.
		run.ResumeData = func() ([]byte, error) {
			if len(run.StartData) != 0 {
				return run.StartData, nil
			}
			return p.portableData(&run, limits)
		}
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
		run.Definition = p.Fingerprint(run.Input, run.ChildDepth, run.Definition)
		if events[0].Definition != run.Definition {
			return nil, engine.ErrDiverged
		}
		usePrefix(&run, events)
	}
	var next engine.Advance
	if first != nil {
		stop := context.AfterFunc(ctx, func() { first.vm.Interrupt(ctx.Err()) })
		defer stop()
		next = first.next
	} else {
		vm, unhandled, stop := newVM(ctx)
		defer stop()
		var err error
		next, err = p.bindVM(ctx, vm, unhandled, &run)
		if err != nil {
			return nil, err
		}
	}
	if run.History != nil && run.ExpectedVersion == 0 {
		run.Definition = p.Fingerprint(run.Input, run.ChildDepth, run.Definition)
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
	return p.bindEntry(ctx, vm, unhandled, run, nil)
}

func (p *Program) bindEntry(ctx context.Context, vm *sobek.Runtime, unhandled rejections, run *engine.Run, limits *Metadata) (engine.Advance, error) {
	// A plain async default export never enters a pipeline invocation.
	rootScope := vm.NewObject()
	if err := rootScope.Set("parent", 0); err != nil {
		return nil, err
	}
	scope := scopes{root: rootScope, current: rootScope}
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
	if limits != nil {
		raw, err := vm.RunProgram(entryLimits)
		if err != nil {
			return nil, initError(err)
		}
		if !sobek.IsUndefined(raw) {
			text, ok := raw.(sobek.String)
			if !ok || text.Length() > 1024 || json.Unmarshal([]byte(text.String()), limits) != nil {
				return nil, errors.New("invalid pipeline limits")
			}
		}
	}
	// Reuse the initialized VM. An absent input and an explicit JSON null
	// are distinct for pipelines that declare an object schema.
	if len(run.Input) == 0 || !validInputText(run.Input) {
		typed, err := vm.RunProgram(typedEntry)
		if err != nil {
			return nil, initError(err)
		}
		switch {
		case len(run.Input) != 0 && typed.ToBoolean():
			return nil, errors.New("invalid Unicode in pipeline input")
		case typed.ToBoolean():
			run.Input = json.RawMessage("{}")
		case len(run.Input) == 0:
			run.Input = json.RawMessage("null")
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
			parent := scope.parent()
			if parent < 1 || parent > lastID {
				panic(vm.NewTypeError("Report progress inside a pipeline"))
			}
			turn.ReportProgress(parent, progressSample(vm, call))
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
			scope.current = call.Arguments[0].ToObject(vm)
		}
		return scope.current
	}); err != nil {
		return nil, initError(err)
	}
	var scheduling map[engine.ID]*scheduler.Options
	var defaults *scheduler.Options
	if err := vm.Set("__nebulaDeclare", func(kind, name string, parent engine.ID, data, control []engine.ID, handler string) int {
		lastID++
		// Plain steps don't call __nebulaSchedule. Share immutable defaults
		// for those invocations, never for a timer, signal or child.
		if defaults != nil && kind == "step" {
			scheduling[lastID] = defaults
		}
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
	var policyErr error
	if err := vm.Set("__nebulaPolicy", func(raw string) {
		var policy engine.RunPolicy
		if err := json.Unmarshal([]byte(raw), &policy); err != nil {
			panic(vm.NewGoError(err))
		}
		if policy.QueueTimeoutMs != 0 {
			defaults = &scheduler.Options{QueueTimeoutMs: policy.QueueTimeoutMs, Resources: scheduler.Resources{CPUMillis: 1000}}
			if err := defaults.Validate(); err != nil {
				panic(vm.NewGoError(err))
			}
			if scheduling == nil {
				scheduling = make(map[engine.ID]*scheduler.Options)
			}
		}
		if run.ApplyPolicy != nil {
			policyApplied = true
			policyErr = run.ApplyPolicy(policy)
			if policyErr != nil {
				panic(vm.NewGoError(policyErr))
			}
		}
	}); err != nil {
		return nil, initError(err)
	}
	if err := vm.Set("__nebulaSchedule", func(id engine.ID, raw string) {
		var options scheduler.Options
		if err := json.Unmarshal([]byte(raw), &options); err != nil {
			panic(vm.NewGoError(err))
		}
		if defaults != nil && options.QueueTimeoutMs == 0 {
			options.QueueTimeoutMs = defaults.QueueTimeoutMs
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
	if err := vm.Set("__nebulaRetry", func(id engine.ID, attempts int, delayMs, maxDelayMs int64, exponential, jitter bool, kinds []string, exitCodes []int) {
		policy := &engine.Retry{Attempts: attempts, DelayMs: delayMs, MaxDelayMs: maxDelayMs, Exponential: exponential, Jitter: jitter}
		if kinds != nil || exitCodes != nil {
			policy.When = &engine.RetryWhen{Kinds: kinds, ExitCodes: exitCodes}
		}
		if !policy.Valid() {
			panic(vm.NewTypeError("invalid retry policy"))
		}
		if policies == nil {
			policies = make(map[engine.ID]*engine.Retry)
		}
		policies[id] = policy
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
			// A refused admission is a host decision. Preserve its typed
			// cause even if JS catches or translates the rejection.
			if policyErr != nil {
				return turn, policyErr
			}
			if err != nil {
				return engine.Turn{}, definitionError(describe, err)
			}
			root = value.Export().(*sobek.Promise)
			// A root without options also completes policy discovery.
			// Later runs need not wait for this pipeline to finish.
			if run.ApplyPolicy != nil && !policyApplied {
				if err := run.ApplyPolicy(engine.RunPolicy{}); err != nil {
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
					err = call.reject(requestFailure(result))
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
