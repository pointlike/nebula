package dev

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"

	"nebula/internal/dev/recording"
	"nebula/internal/engine"
	"nebula/internal/orchestration"
)

// Each edit or prompt command starts a fresh VM. Cursors, retry state and
// virtual time belong to this pass, never to the recording or fixture file.
type Options struct {
	Input      json.RawMessage
	Tape       *recording.Tape
	Fixtures   Fixtures
	Builtins   engine.Registry
	Overrides  map[engine.ID][]Reply
	ThroughMs  int64
	Auto       bool
	ShowValues bool
}

type Report struct {
	Status         string          `json:"status"`
	From           string          `json:"from,omitempty"`
	RecordedStatus string          `json:"recordedStatus,omitempty"`
	Calls          []*Call         `json:"calls"`
	Change         string          `json:"change,omitempty"`
	ChangedID      engine.ID       `json:"changedId,omitempty"`
	OutputMatch    *bool           `json:"outputMatch,omitempty"`
	Output         json.RawMessage `json:"output,omitempty"`
	NowMs          int64           `json:"nowMs"`
}

type Call struct {
	ID       engine.ID       `json:"id"`
	Name     string          `json:"name"`
	Handler  string          `json:"handler,omitempty"`
	Kind     string          `json:"kind"`
	File     string          `json:"file,omitempty"`
	Line     int             `json:"line,omitempty"`
	Column   int             `json:"column,omitempty"`
	Source   string          `json:"source,omitempty"`
	Status   string          `json:"status"`
	Attempts int             `json:"attempts,omitempty"`
	DueMs    int64           `json:"dueMs,omitempty"`
	Input    json.RawMessage `json:"input,omitempty"`
	Output   json.RawMessage `json:"output,omitempty"`
	Error    string          `json:"error,omitempty"`
}

type request struct {
	*Call
	cmd     engine.Command
	order   int
	reply   Reply
	failure *engine.Failure
}

type session struct {
	Options
	Report
	vm               *orchestration.DevVM
	nodes            []engine.Invocation
	pending          map[engine.ID]*request
	keys             map[[2]string]bool
	batch, requested int
	queue            deadlines
	cursors          map[key]int
}

var ErrInputUnavailable = errors.New("recorded input unavailable; pass --input with the original JSON or supply a new input to start from fixtures")

func Run(ctx context.Context, p *orchestration.Program, opt Options) (Report, error) {
	s := session{
		Options: opt, Report: Report{Status: "failed", Calls: []*Call{}},
		pending: map[engine.ID]*request{}, keys: map[[2]string]bool{}, cursors: map[key]int{},
	}
	id := "dev"
	input := opt.Input
	if len(input) == 0 {
		input = opt.Fixtures.Input
	}
	if t := opt.Tape; t != nil {
		id = t.ID
		s.From, s.RecordedStatus = id, t.Status
		if len(input) == 0 {
			input = t.Input
		}
	}
	vm, err := p.DevVM(ctx, id, input, 0)
	if err != nil {
		return s.Report, err
	}
	defer vm.Close()
	s.vm = vm
	if t := opt.Tape; t != nil && !matches(vm.Input(), t.InputHash) {
		if len(input) == 0 {
			return s.Report, ErrInputUnavailable
		}
		s.change(0, "pipeline input changed")
	}
	err = s.run(ctx)
	if err != nil && s.replaying() && s.Tape.Status == "passed" {
		s.change(0, "pipeline now fails")
	}
	return s.Report, err
}

func matches(raw []byte, hash string) bool { return fmt.Sprintf("%x", sha256.Sum256(raw)) == hash }

func (s *session) run(ctx context.Context) error {
	var results []engine.Result
	for {
		wasReplaying := s.replaying()
		turn, err := s.vm.Advance(results)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if len(s.nodes)+len(turn.Invocations) > 100000 {
			return errors.New("development run exceeded 100000 invocations")
		}
		for _, v := range turn.Invocations {
			if int(v.ID) != len(s.nodes)+1 {
				return errors.New("invalid invocation order")
			}
			s.nodes = append(s.nodes, v)
			s.compareNode(v)
		}
		for _, settled := range turn.Settled {
			if settled.Status == "blocked" && settled.ID > 0 && int(settled.ID) <= len(s.nodes) {
				s.describe(s.nodes[settled.ID-1], "blocked")
			}
		}
		if err != nil {
			return err
		}
		if turn.Output != nil {
			if len(turn.Commands) > 0 || len(s.pending) > 0 {
				return errors.New("pipeline returned with unjoined work; await every requested task")
			}
			s.finish(turn.Output)
			return nil
		}

		first := len(s.Calls)
		for _, cmd := range turn.Commands {
			if err := s.request(cmd); err != nil {
				return err
			}
		}
		if len(s.pending) == 0 {
			return errors.New("pipeline stalled: no pending steps; use a task, signal or sleep for asynchronous work")
		}
		if batch := s.recorded(turn); batch != nil {
			results = batch
			continue
		}
		// At the fork, all still-pending commands need independent fixtures,
		// including siblings requested before the first difference.
		if wasReplaying {
			first = 0
		}
		for _, call := range s.Calls[first:] {
			if r := s.pending[call.ID]; r != nil {
				s.schedule(ctx, r)
			}
		}
		results = s.next(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if len(results) == 0 {
			s.Status = "waiting"
			s.NowMs = max(s.NowMs, s.ThroughMs)
			return nil
		}
	}
}

func (s *session) describe(v engine.Invocation, status string) *Call {
	c := &Call{ID: v.ID, Name: v.Name, Handler: v.Handler, Kind: v.Kind, Status: status}
	if d := s.vm.Location(v.ID); d != nil {
		c.File, c.Line, c.Column = d.File, d.Line, d.Column
	}
	s.Calls = append(s.Calls, c)
	return c
}

func (s *session) request(cmd engine.Command) error {
	if cmd.ID < 1 || int(cmd.ID) > len(s.nodes) || s.pending[cmd.ID] != nil || !json.Valid(cmd.Input) {
		return fmt.Errorf("invalid request #%d", cmd.ID)
	}
	v := s.nodes[cmd.ID-1]
	if cmd.Retry != nil && (v.Kind != "step" || !cmd.Retry.ValidFor(cmp.Or(v.Handler, v.Name))) {
		return fmt.Errorf("invalid retry policy for request #%d", cmd.ID)
	}
	if s.replaying() {
		t := s.Tape
		call, ok := t.Calls[cmd.ID]
		switch {
		case !ok:
			s.change(cmd.ID, "new request")
		case s.requested >= len(t.Order) || t.Order[s.requested] != cmd.ID:
			s.change(cmd.ID, "request order changed")
		case len(s.Overrides[cmd.ID]) != 0:
			s.change(cmd.ID, "interactive override")
		default:
			if why := call.Difference(v, cmd); why != "" {
				s.change(cmd.ID, why)
			}
		}
	}
	s.requested++
	r := &request{Call: s.describe(v, "pending"), cmd: cmd, order: len(s.Calls)}
	s.pending[cmd.ID] = r
	if s.ShowValues && len(cmd.Input) <= engine.PreviewLimit {
		r.Input = cmd.Input
	}
	switch v.Kind {
	case "signal":
		var in struct {
			Key       string
			TimeoutMs int64
		}
		if json.Unmarshal(cmd.Input, &in) != nil || !engine.ValidSignalText(in.Key) || !engine.ValidSignalName(v.Name) || in.TimeoutMs < 0 || in.TimeoutMs > maxDelayMs {
			return fmt.Errorf("invalid signal #%d", cmd.ID)
		}
		k := [2]string{v.Name, in.Key}
		if s.keys[k] {
			return fmt.Errorf("duplicate signal wait #%d; choose a different key or reuse the original task", v.ID)
		}
		s.keys[k] = true
		r.DueMs = s.NowMs + in.TimeoutMs
	case "timer":
		var ms int64
		if json.Unmarshal(cmd.Input, &ms) != nil || ms < 0 || ms > maxDelayMs {
			return fmt.Errorf("invalid timer #%d", cmd.ID)
		}
		r.DueMs = s.NowMs + ms
	case "step", "child":
	default:
		return fmt.Errorf("unsupported request #%d", cmd.ID)
	}
	return nil
}

func (s *session) replaying() bool { return s.Tape != nil && s.Change == "" }

func (s *session) change(id engine.ID, reason string) {
	if s.replaying() {
		s.ChangedID, s.Change = id, reason
	}
}

func (s *session) compareNode(v engine.Invocation) {
	if !s.replaying() {
		return
	}
	if int(v.ID) > len(s.Tape.Declarations) {
		s.change(v.ID, "new invocation")
		return
	}
	prev := s.Tape.Declarations[v.ID-1]
	if why := recording.DeclarationDifference(prev, v); why != "" {
		if prev.Name != v.Name {
			why = fmt.Sprintf("%s: %q → %q", why, prev.Name, v.Name)
		}
		s.change(v.ID, why)
	}
}

func (s *session) recorded(turn engine.Turn) []engine.Result {
	if !s.replaying() {
		return nil
	}
	if s.batch == len(s.Tape.Deliveries) {
		s.change(0, "no more recorded deliveries")
		return nil
	}
	want := s.Tape.Turns[s.batch]
	if want.Ambiguous {
		s.change(0, "recording lacks ordering between different kinds of requests")
		return nil
	}
	if len(turn.Invocations) != want.Declared || len(turn.Commands) != want.Requested {
		s.change(0, "requests moved across a delivery")
		return nil
	}
	results := s.Tape.Deliveries[s.batch]
	for _, result := range results {
		if s.pending[result.Invocation] == nil {
			s.change(result.Invocation, "recorded completion is no longer pending")
			return nil
		}
	}
	for _, result := range results {
		r := s.pending[result.Invocation]
		r.Source, r.Attempts = "recorded", s.Tape.Calls[r.ID].Attempts
		s.complete(r, result)
	}
	s.batch++
	return results
}

func (s *session) complete(r *request, result engine.Result) {
	delete(s.pending, r.ID)
	if s.ShowValues && len(result.Output)+len(result.Error) <= engine.PreviewLimit {
		r.Output, r.Error = result.Output, result.Error
	}
	r.Status = "passed"
	if result.Error != "" {
		r.Status = "failed"
	}
	r.DueMs = 0
}

func (s *session) finish(out json.RawMessage) {
	s.Status = "passed"
	if s.ShowValues || s.Tape == nil {
		s.Output = out
	}
	if t := s.Tape; t != nil {
		if s.batch != len(t.Deliveries) || len(s.nodes) != len(t.Declarations) || s.requested != len(t.Order) {
			s.change(0, "pipeline finished before the recorded work")
		}
		if t.OutputHash != "" {
			s.OutputMatch = new(matches(out, t.OutputHash))
		} else if t.Status != "passed" {
			s.change(0, "terminal status changed")
		}
	}
}
