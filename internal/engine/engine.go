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
	"regexp"
	"slices"
	"time"

	"nebula/internal/binding"
	"nebula/internal/environment"
	"nebula/internal/resource"
	"nebula/internal/scheduler"
)

type Handler func(context.Context, json.RawMessage) (Result, error)
type Registry map[string]Handler

// Step decodes a single JSON input. Use a struct for multiple named fields.
func Step[I, O any](fn func(context.Context, I) (O, error)) Handler {
	return func(ctx context.Context, payload json.RawMessage) (Result, error) {
		var input I
		if err := json.Unmarshal(payload, &input); err != nil {
			return Result{}, InvalidInput(fmt.Errorf("decode input: %w", err))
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
			return Result{}, InvalidInput(fmt.Errorf("decode input: %w", err))
		}
		if len(args) != 2 {
			return Result{}, InvalidInput(errors.New("expected two step arguments"))
		}
		return encode(fn(ctx, a, b))
	}
}

func encode[O any](output O, err error) (Result, error) {
	if err != nil {
		return Result{}, err
	}
	data, err := json.Marshal(output)
	if err != nil {
		return Result{}, protocolError{"invalid-result", err}
	}
	return Result{Output: data}, nil
}

type Command struct {
	Options  *scheduler.Options
	Retry    *Retry
	Recovery string `json:"recovery,omitempty"`
	attempt  int
	ID       ID
	Input    json.RawMessage
}

func (c Command) restartable() bool { return c.Options != nil && c.Options.Preemption == "restart" }

func (c Command) mayRetry() bool { return c.Retry != nil || c.restartable() || c.Recovery == "repeat" }

const PreviewLimit = 16 << 10

// Checkpoint describes private recovery data without exposing its contents.
type Checkpoint struct {
	Hash string `json:"hash"`
	Size int    `json:"size"`
}

type Result struct {
	Attempt    int         `json:"attempt,omitempty"`
	RetryAt    int64       `json:"retryAt,omitempty"`
	Checkpoint *Checkpoint `json:"checkpoint,omitempty"`
	// Set by the engine, regardless of what the handler returns.
	Invocation ID              `json:"invocation"`
	Handler    string          `json:"-"` // trusted output provenance for storage adapters
	Output     json.RawMessage `json:"-"` // stored separately in the checkpoint
	Error      string          `json:"error,omitempty"`
	Cache      *CacheInfo      `json:"cache,omitempty"`
	Usage      *resource.Usage `json:"usage,omitempty"`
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
	// Latest measurement per pipeline. Kept out of Changes and the journal.
	Progress map[ID]Progress `json:"-"`
}

// Advance is called first with nil, then with one or more newly completed
// results in delivery order, identified by invocation rather than position.
type Advance func([]Result) (Turn, error)

// RunPolicy is evaluated once with the entry's validated arguments. Unlike
// the static launch limits, the group can depend on the input.
type RunPolicy struct {
	Queue, Priority, Group, Policy string
	QueueTimeoutMs                 int64
}

var ErrGroupTimeout = errors.New("queue timeout waiting for run group")

// Run describes a single execution. Definition pins the code, input and
// execution profile supplied by the adapter. History is optional.
type Run struct {
	// ResolveEnvironment pins an authored environment on first use. Grants
	// apply to all live work, including work delegated to remote agents.
	ResolveEnvironment func(context.Context, environment.Spec, scheduler.Requirements) (environment.Pin, error)
	Container          bool
	Network            bool
	ContainerOnly      bool
	Bindings           []binding.Capability
	// Locality is an optional placement hint, independent of validation.
	Locality         func(handler string, input json.RawMessage) string
	Reconcile        Reconcile
	Scheduler        *scheduler.Scheduler
	local            *localAgent
	Offer            func(context.Context, Assignment) (Reservation, error)
	CloseRemoteScope func(agent, run string, scope ID) error
	ApplyPolicy      func(RunPolicy) error
	ID               string
	Definition       string
	StartData        []byte          // optional private adapter checkpoint committed with Started
	Input            json.RawMessage // transient adapter input for the start commit
	History          History
	Rerun            *Rerun
	// Source reads bypass this execution's recorder and telemetry clocks.
	Source     RerunReader
	rerun      *rerunState
	Signals    SignalReader // Defaults to History if it implements SignalReader.
	ChildDepth int          // Root runs are at depth zero.
	// Children starts or checks outstanding children without waiting for
	// completion. Return the ready subset in delivery order, or none.
	// The requests and their inputs are read-only.
	// A child failure is a Result; an error means the check itself failed.
	Children      func(ctx context.Context, pending []ChildRequest) ([]Result, error)
	ChildrenReady <-chan struct{} // optional wake hint; Children owns delivery
	Resume        bool
	// ExpectedVersion pins an automatic wake to a specific waiting prefix.
	ExpectedVersion int
	// ResumeKey routes a suspension to a matching host. ResumeData holds
	// opaque adapter state, serialized privately only when suspending.
	ResumeKey  string
	ResumeData func() ([]byte, error)
	Private    bool // suppress inspection previews
	Steps      Registry
	// Optional factories keyed by pipeline handler, local to one execution.
	Scopes      map[string]func() *Scope
	active      scopes
	Parallelism int
	Observe     func(Observation)
	// OnAttempt is inherited by standalone children, unlike the run-local
	// log recorder. Workers call it concurrently and report their own outcome.
	OnAttempt func(name string, attempt int) func(status string)
	// OnProgress is a standalone display hook. Attempt zero denotes a pipeline.
	OnProgress func(name string, attempt int, p Progress)
	// Verify checks recorded results that reference external state before replay.
	Verify func(context.Context, string, json.RawMessage) error
	// VerifyChild checks returned references by child ID, never by handler name.
	VerifyChild func(context.Context, string, json.RawMessage) error
}

var digestPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	var buf [sha256.Size * 2]byte
	hex.Encode(buf[:], sum[:])
	return string(buf[:])
}

// Execute advances orchestration only on the calling goroutine. Each dispatch
// is committed before the workers see it; each delivery is committed before
// next sees it. Neither waits for unrelated outstanding attempts.
func (r Run) Execute(ctx context.Context, next Advance) (output json.RawMessage, err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Verify a fresh selection before claiming its ID. Recovery instead
	// takes the selection from the checked Started event below.
	if !r.Resume && r.Rerun != nil {
		next, err = r.prepareRerun(ctx, r.Rerun, nil, next)
		if err != nil {
			return nil, err
		}
	}
	j, err := r.open(ctx)
	if err != nil {
		return nil, err
	}
	if r.Resume && j.trace.Rerun != nil {
		next, err = r.prepareRerun(ctx, j.trace.Rerun, j.past, next)
		if err != nil {
			return nil, err
		}
	}
	if len(r.Scopes) != 0 {
		r.active = make(scopes)
		defer func() {
			if cleanup := r.active.close(); cleanup != nil {
				output, err = nil, errors.Join(err, cleanup)
			}
		}()
	}
	s := execution{journal: j, run: r}
	defer func() {
		if s.pool != nil {
			s.pool.stop()
		}
		if s.localID != "" {
			s.run.Scheduler.End(s.localID)
		}
	}()
	var results []Result
	for ctx.Err() == nil {
		turn, err := next(results)
		if ctx.Err() != nil {
			break
		}
		if j.version == len(j.past) && (len(turn.Commands) != 0 || j.trace.hasWaits() || j.trace.queued != 0) {
			if err := s.checkResume(turn.Settled); err != nil {
				return nil, err
			}
		}
		cleanup := j.releaseScopes(r.active, results, turn.Settled)
		var batch Event
		if err == nil && cleanup == nil {
			err = s.validate(ctx, &turn, &batch)
		}
		if err != nil || cleanup != nil || turn.Output != nil {
			// A rejected root (e.g. Promise.all) can leave other attempts
			// outstanding. Record their outcomes without resuming the VM.
			remaining := s.pool.drain()
			if ctx.Err() != nil {
				return nil, j.cancel(ctx, remaining)
			}
			return j.finish(ctx, turn, err, cleanup, remaining)
		}

		var commands []Command
		if len(turn.Commands) != 0 {
			commands, err = s.dispatch(ctx, turn.Commands, &batch)
			if err != nil {
				return nil, err
			}
		} else if len(turn.Invocations) != 0 || len(turn.Settled) != 0 || len(turn.Observations) != 0 {
			// A branch can settle without making another request.
			if err := j.commit(ctx, Event{Kind: Advanced, Changes: turn.Changes}); err != nil {
				return nil, err
			}
		}
		// Publish only from a live owner, after registering the graph. A
		// progress-only continuation must never add an Advanced event.
		if len(turn.Progress) != 0 && j.version > len(j.past) {
			r.publishProgress(j.trace.Nodes, turn.Progress)
		}
		results, err = s.await(ctx, commands, batch.Results)
		if err != nil {
			return nil, err
		}
	}
	return nil, j.cancel(ctx, s.pool.drain())
}

func (s *execution) validate(ctx context.Context, turn *Turn, batch *Event) error {
	j, r := s.journal, &s.run
	pending := j.trace.pending != 0 || j.trace.hasWaits()
	switch {
	case turn.Output != nil && (len(turn.Commands) != 0 || pending):
		return errors.New("pipeline returned with unjoined work")
	case turn.Output == nil && len(turn.Commands) == 0 && !pending:
		return errors.New("pipeline stalled: pending promise with no ready steps")
	case turn.Output != nil && !json.Valid(turn.Output):
		return errors.New("pipeline did not return JSON")
	}
	// Check the whole batch before dispatch. Replayed commands never need
	// live handlers, but must still match the original graph and input hashes.
	batch.Changes = turn.Changes
	var replay bool
	if j.replaying() {
		e := &j.past[j.version]
		replay = e.Kind == Dispatched || e.Kind == Ready
		if e.Kind == Finished && e.Issue != nil {
			// A failed preflight has no ready attempt. Replay the decision
			// without consulting today's registry or permissions.
			switch e.Issue.Kind {
			case "environment", "binding", "agent_access", "rerun":
				return errors.New(e.Failure)
			}
		}
	}
	var prepare bool
	var closed map[ID]bool
	var keys signalKeys
	for _, cmd := range turn.Commands {
		if !json.Valid(cmd.Input) {
			return fmt.Errorf("invocation %d: invalid JSON input", cmd.ID)
		}
		step := invocation(j.trace.Nodes, turn.Invocations, cmd.ID)
		if step == nil {
			return fmt.Errorf("unknown invocation %d", cmd.ID)
		}
		if cmd.Recovery != "" {
			if err := step.checkRecovery(cmd.Recovery); err != nil {
				return err
			}
		}
		if cmd.Options != nil {
			if err := cmd.Options.Validate(); err != nil {
				return fmt.Errorf("invocation %d: %w", cmd.ID, err)
			}
			if requests := cmd.Options.Bindings; len(requests) != 0 {
				if step.Kind != "step" || !binding.Supports(step.target()) {
					return fmt.Errorf("invocation %d: handler %q does not support bindings", cmd.ID, step.target())
				}
				if !replay {
					if err := s.checkBindings(step.target(), requests); err != nil {
						return protocolError{"binding", fmt.Errorf("invocation %d: %w", cmd.ID, err)}
					}
				}
				prepare = true
			}
			if env := cmd.Options.Environment; env != nil {
				if env.Pin != nil {
					return fmt.Errorf("invocation %d: orchestration cannot supply an environment pin", cmd.ID)
				}
				if step.Kind != "step" || !scheduler.SupportsEnvironment(step.target()) {
					return fmt.Errorf("invocation %d: handler %q does not support execution environments", cmd.ID, step.target())
				}
				if !replay && r.ResolveEnvironment == nil && j.trace.bindings().environments[env.Name] == nil {
					return protocolError{"environment", fmt.Errorf("environment %q: container execution is not enabled", env.Name)}
				}
				prepare = true
			}
		}
		if step.isWait() {
			if batch.At == 0 {
				batch.At = s.timestamp()
			}
			switch step.Kind {
			case "timer":
				var delay int64
				if err := json.Unmarshal(cmd.Input, &delay); err != nil || delay < 0 || delay > maxDelayMs {
					return fmt.Errorf("invalid sleep duration for invocation %d", cmd.ID)
				}
				batch.Timers = append(batch.Timers, Timer{cmd.ID, batch.At + 1000*delay})
			case "signal":
				wait, err := r.signalWait(cmd, step.Name, batch.At)
				if err != nil {
					return fmt.Errorf("invocation %d: %w", cmd.ID, err)
				}
				if err := keys.add(wait, j.trace.bindings().signalKeys); err != nil {
					return err
				}
				batch.Signals = append(batch.Signals, wait)
			case "child":
				if r.ChildDepth < 0 || r.ChildDepth >= MaxChildDepth {
					return fmt.Errorf("invocation %d: maximum child depth of %d exceeded", cmd.ID, MaxChildDepth)
				}
				if cmd.Options != nil || cmd.Retry != nil || cmd.Recovery != "" {
					return fmt.Errorf("invocation %d: child runs do not support step scheduling, retries or recovery", cmd.ID)
				}
				batch.Children = append(batch.Children, ChildRequest{
					Invocation: cmd.ID, ID: ChildID(r.ID, cmd.ID), Name: step.Name, InputHash: digest(cmd.Input), Input: cmd.Input,
				})
			}
			continue
		}
		if replay {
			continue
		}
		if r.ContainerOnly && (cmd.Options == nil || cmd.Options.Environment == nil) {
			grants := r.grants()
			if err := grants.CheckGrants(step.target(), nil); err != nil {
				return protocolError{"environment", fmt.Errorf("invocation %d: %w", cmd.ID, err)}
			}
		}
		if step.Parent != 0 {
			if err := j.trace.bindWorkspace(step, cmd.Options); err != nil {
				return err
			}
		}
		if r.Steps[step.target()] == nil {
			if cmd.Recovery == "repeat" {
				return fmt.Errorf("invocation %d: recovery repeat requires a registered, unscoped step", cmd.ID)
			}
			if cmd.restartable() {
				return fmt.Errorf("scoped operations cannot be restarted")
			}
			if cmd.Retry != nil {
				return fmt.Errorf("step %q is not registered for retries", step.target())
			}
			if closed == nil && len(turn.Settled) != 0 {
				closed = settledIDs(turn.Settled)
			}
			if err := r.bind(j.trace.Nodes, turn.Invocations, closed, step); err != nil {
				return err
			}
		}
	}
	if len(batch.Signals) != 0 && r.Signals == nil {
		r.Signals, _ = r.History.(SignalReader)
		if !replay && r.Signals == nil {
			return errSignalReader
		}
	}
	if len(batch.Children) != 0 && !replay && r.Children == nil {
		return errChildRunner
	}
	if prepare {
		// Resolve only after validating the whole turn, including handlers.
		if err := s.prepareOptions(ctx, turn); err != nil {
			return protocolError{"environment", err}
		}
	}
	if !j.replaying() && r.rerun != nil {
		if err := s.inherit(ctx, turn, batch); err != nil {
			return protocolError{"rerun", err}
		}
	}
	return nil
}

func execute(ctx context.Context, handler Handler, input json.RawMessage) Result {
	result, err := handler(ctx, input)
	switch {
	case err != nil:
		r := Result{Error: cmp.Or(err.Error(), "step failed"), Cache: result.Cache, Usage: result.Usage, Failure: classify(err)}
		r.Failure.lost = r.Failure.Kind == "indeterminate" && len(result.Output) == 0 &&
			result.Failure == nil && ctx.Err() == nil && outcomeLost(err)
		return r
	case !json.Valid(result.Output):
		return Result{Error: "invalid JSON result", Cache: result.Cache, Usage: result.Usage, Failure: &Failure{Kind: "invalid-result"}}
	default:
		return result
	}
}

func notStarted(id ID, err error) Result {
	return Result{Invocation: id, Error: err.Error(), Failure: classify(err)}
}

func (r *Run) work(ctx context.Context, cmd Command, name string, handler Handler) Result {
	if ctx.Err() != nil {
		return notStarted(cmd.ID, AttemptErr(ctx))
	}
	attempt := max(1, cmd.attempt)
	var timing *Timing
	if r.History != nil || r.Observe != nil {
		timing = &Timing{StartedAt: time.Now().UnixMicro()}
	}
	if r.Observe != nil {
		r.Observe(Observation{Attempt: attempt, ID: cmd.ID, At: timing.StartedAt, Status: "running"})
	}
	var finish func(string)
	if r.OnAttempt != nil {
		finish = r.OnAttempt(name, attempt)
	}
	// Named handlers need a stable invocation identity even without a
	// progress recorder. Leave anonymous, unobserved calls allocation-free.
	var o *observer
	if r.Observe != nil || r.ID != "" || r.OnProgress != nil {
		o = &observer{Context: ctx, run: r.ID, attempt: attempt, id: cmd.ID, emit: r.Observe}
		if r.OnProgress != nil {
			o.report = func(p Progress) { r.OnProgress(name, attempt, p) }
		}
		ctx = o
	}
	if cmd.mayRetry() {
		// A handler may use the input buffer as scratch space. Every
		// physical attempt must receive the original command bytes.
		cmd.Input = slices.Clone(cmd.Input)
	}
	if cmd.Options != nil {
		ctx = WithPlacement(ctx, *cmd.Options)
	}
	timed := cmd.Options != nil && cmd.Options.TimeoutMs > 0
	var skipped error
	if timed {
		// An observer or input copy may have consumed the remaining budget.
		skipped = AttemptErr(ctx)
	}
	var result Result
	if skipped != nil {
		result = notStarted(cmd.ID, skipped)
	} else {
		result = execute(ctx, handler, cmd.Input)
		// Wait for termination before releasing the lease. A handler may
		// translate cancellation into an ordinary error or a late success.
		if timed && AttemptErr(ctx) == ErrAttemptTimeout &&
			(result.Failure == nil || result.Failure.Kind != "indeterminate") {
			result.Output, result.Error, result.Failure = nil, ErrAttemptTimeout.Error(), &Failure{Kind: "timeout"}
		}
	}
	if o != nil {
		// Workers can reuse the parent context across attempts.
		o.finished.Store(true)
	}
	result.Invocation, result.Attempt, result.RetryAt = cmd.ID, attempt, 0
	result.Checkpoint = nil
	if timing != nil {
		timing.EndedAt = time.Now().UnixMicro()
		result.Timing = timing
	}
	if r.Observe != nil {
		status := "passed"
		if result.Error != "" {
			status = "failed"
		}
		r.Observe(Observation{Attempt: attempt, ID: cmd.ID, At: timing.EndedAt, Status: status})
	}
	if finish != nil {
		status := result.status()
		if status == "passed" && result.Cache != nil && result.Cache.Status == "hit" {
			status = "cached"
		}
		finish(status)
	}
	if skipped != nil {
		result.Attempt, result.Timing = 0, nil
	}
	return result
}
