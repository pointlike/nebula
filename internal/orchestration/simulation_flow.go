package orchestration

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"nebula/internal/engine"
	"nebula/internal/simulation"
)

type flowFixtures struct {
	Input json.RawMessage        `json:"input"`
	Steps map[string]stepFixture `json:"steps"`
}

type stepFixture struct {
	Duration *simulation.Duration `json:"duration"`
	Transfer simulation.Duration  `json:"transfer,omitempty"`
	Output   json.RawMessage      `json:"output,omitempty"`
}

// SimulationFlow compiles the local pipeline once. Each run gets a private VM
// and the same immutable fixtures. No engine execution, registry, artifact
// store or journal is involved. Run admission and policy belong to the workload.
func SimulationFlow(ctx context.Context, filename string, fixtures json.RawMessage) (simulation.Factory, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	mocks := flowFixtures{Steps: make(map[string]stepFixture)}
	if fixtures != nil {
		if err := decodeSimulationObject(fixtures, &mocks); err != nil {
			return nil, fmt.Errorf("invalid flow fixtures: %w", err)
		}
		if mocks.Steps == nil {
			return nil, errors.New("expected a steps object in flow fixtures")
		}
	}
	for name, mock := range mocks.Steps {
		if strings.TrimSpace(name) == "" || mock.Duration == nil || mock.Transfer > *mock.Duration {
			return nil, fmt.Errorf("invalid fixture %q: expected a step name and duration including transfer", name)
		}
		if len(mock.Output) == 0 {
			mock.Output = json.RawMessage("null")
			mocks.Steps[name] = mock
		}
	}
	p, err := compileFile(filename, "")
	if err != nil {
		return nil, err
	}
	if err := p.snapshot().checkSources(); err != nil {
		return nil, err
	}
	// Diagnose invalid fixtures once, rather than reporting a failed run at
	// every arrival. Leave the input bytes intact for the SDK's own defaults.
	check, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	metadata, err := p.describe(check)
	if err != nil {
		return nil, err
	}
	if _, err := metadata.Validate(mocks.Input); err != nil {
		return nil, fmt.Errorf("invalid flow input: %w", err)
	}
	return func(ctx context.Context, run simulation.Run) (simulation.Flow, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		vm, unhandled, stop := newVM(ctx)
		f := &simulationFlow{
			ctx: ctx, stop: stop, mocks: mocks.Steps, jobs: metadata.Jobs,
			declared: make(map[engine.ID]engine.Invocation), pending: make(map[int]flowReply),
		}
		profile := engine.Run{Input: mocks.Input, ApplyPolicy: f.checkPolicy}
		if p.events {
			profile.ID = fmt.Sprintf("simulation:%s:%d", run.Pipeline, run.AtUs)
		}
		next, err := p.bindVM(ctx, vm, unhandled, &profile)
		if err != nil {
			stop()
			return nil, err
		}
		f.next = next
		return f, nil
	}, nil
}

type flowReply struct {
	id     engine.ID
	output json.RawMessage
}

// Declarations can precede their requests by many turns (data dependencies).
// Only issued commands get a simulator index. Retain neither their arguments
// nor completed results; orders of declaration, request and delivery can differ.
type simulationFlow struct {
	jobs      int
	ctx       context.Context
	stop      func() bool
	next      engine.Advance
	mocks     map[string]stepFixture
	declared  map[engine.ID]engine.Invocation
	pending   map[int]flowReply
	nextStep  int
	terminal  string
	policyErr error
}

func (f *simulationFlow) Jobs() int { return f.jobs }

// Arrival times, queue and priority come from the simulated workload. A
// run-group policy would additionally require admission across distinct VMs.
func (f *simulationFlow) checkPolicy(policy engine.RunPolicy) error {
	if policy.Group != "" {
		f.policyErr = errors.New("simulation does not support run concurrency groups")
	}
	return f.policyErr
}

func (f *simulationFlow) Close() {
	if f.stop != nil {
		f.stop()
		*f = simulationFlow{}
	}
}

func (f *simulationFlow) Advance(index int, outcome simulation.Outcome) ([]simulation.Step, string, error) {
	if f.next == nil {
		return nil, "", errors.New("simulation flow is closed")
	}
	if err := f.ctx.Err(); err != nil {
		return nil, "", err
	}
	var delivery []engine.Result
	if f.nextStep == 0 {
		if index != 0 || outcome != (simulation.Outcome{}) {
			return nil, "", errors.New("start the simulation flow with Advance(0, Outcome{})")
		}
		f.nextStep = 1
	} else {
		reply, ok := f.pending[index]
		if !ok || outcome.Status == "" {
			return nil, "", fmt.Errorf("invalid result for simulated step %d", index)
		}
		delete(f.pending, index)
		if f.terminal != "" {
			// A rejected Promise.all can leave previously issued siblings.
			return nil, f.terminal, nil
		}
		delivery = []engine.Result{{Invocation: reply.id, Attempt: outcome.Attempt, Failure: outcome.Failure}}
		if outcome.Status == "passed" {
			delivery[0].Output = reply.output
		} else {
			delivery[0].Error = outcome.Status
		}
	}

	turn, err := f.next(delivery)
	if f.ctx.Err() != nil {
		return nil, "", f.ctx.Err()
	}
	if f.policyErr != nil {
		return nil, "", f.policyErr
	}
	if err != nil {
		// An uncaught rejection is a pipeline outcome, not a simulator error.
		f.terminal = "failed"
		return nil, f.terminal, nil
	}
	if turn.Output != nil {
		if len(turn.Commands) != 0 {
			return nil, "", errors.New("pipeline returned with unjoined work")
		}
		f.terminal = "passed"
		return nil, f.terminal, nil
	}
	for _, v := range turn.Invocations {
		if v.Kind != "pipeline" && v.Kind != "join" {
			f.declared[v.ID] = v
		}
	}
	for _, settled := range turn.Settled {
		delete(f.declared, settled.ID)
	}
	issued := make([]simulation.Step, 0, len(turn.Commands))
	for i, cmd := range turn.Commands {
		v, ok := f.declared[cmd.ID]
		if !ok {
			return nil, "", fmt.Errorf("unexpected request for invocation %d", cmd.ID)
		}
		delete(f.declared, cmd.ID)
		step, output, err := f.request(v, cmd)
		if err != nil {
			return nil, "", err
		}
		turn.Commands[i] = engine.Command{}
		issued = append(issued, step)
		f.pending[f.nextStep] = flowReply{cmd.ID, output}
		f.nextStep++
	}
	if len(f.pending) == 0 {
		return nil, "", errors.New("pipeline stalled: pending promise with no ready steps")
	}
	return issued, "", nil
}

func (f *simulationFlow) request(v engine.Invocation, cmd engine.Command) (simulation.Step, json.RawMessage, error) {
	step := simulation.Step{
		Name: v.Name, Handler: cmp.Or(v.Handler, v.Name),
		Options: cmd.Options, Retry: cmd.Retry, Recovery: cmd.Recovery,
	}
	if cmd.Options != nil && cmd.Options.Environment != nil {
		return step, nil, fmt.Errorf("simulation cannot resolve an execution environment for %q", v.Name)
	}
	switch v.Kind {
	case "timer":
		const maxTimerMs = int64(36500 * 24 * time.Hour / time.Millisecond)
		var ms int64
		if err := json.Unmarshal(cmd.Input, &ms); err != nil || ms < 0 || ms > maxTimerMs {
			return step, nil, errors.New("invalid simulation timer")
		}
		step.Wait, step.DurationUs = true, ms*1000
		return step, json.RawMessage("null"), nil
	case "step":
		if v.Handler == "workspace.exec" || v.Handler == "workspace.snapshot" {
			step.Workspace = int(v.Parent)
		}
	default:
		return step, nil, fmt.Errorf("simulation does not support %s %q", v.Kind, v.Name)
	}
	mock, ok := f.mocks[v.Name]
	if !ok {
		mock, ok = f.mocks[step.Handler]
	}
	if !ok {
		return step, nil, fmt.Errorf("missing simulation fixture for step %q", v.Name)
	}
	step.DurationUs = int64(*mock.Duration)
	step.TransferUs = int64(mock.Transfer)
	return step, mock.Output, nil
}
