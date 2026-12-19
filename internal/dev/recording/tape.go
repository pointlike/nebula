// Package recording projects a read-only journal snapshot into the requests
// and ordered result batches seen by the orchestration VM. It runs no code
// from the recording and never participates in recovery.
package recording

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strconv"
	"strings"

	"nebula/internal/engine"
	"nebula/internal/history"
)

// Tape contains private checkpoint values. Only the VM should see them.
type Tape struct {
	ID           string
	Input        json.RawMessage
	InputHash    string
	Status       string
	OutputHash   string
	Declarations []engine.Invocation // ID order, including pipelines and joins
	Calls        map[engine.ID]Call
	Order        []engine.ID // first dispatch only
	Turns        []Turn
	Deliveries   [][]engine.Result
}

// Turn counts changes since the previous delivery. An unfinished run can
// have a final turn with requests but no delivery. The journal stores four
// independent lists per dispatch. On a mixed turn Order preserves each list
// (steps, timers, signals, children), but their interleaving is unknown: a
// strict consumer must stop reuse at Ambiguous.
type Turn struct {
	Declared  int
	Requested int
	Ambiguous bool
}

var errInvalid = errors.New("invalid or unsupported recorded history")

// Load verifies checkpoints and engine transitions before exposing any
// delivery. Neither decoder nor trace errors are safe to print verbatim.
func Load(ctx context.Context, path, id string) (*Tape, error) {
	events, err := history.LoadReadOnly(ctx, path, id, inputHash)
	switch {
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case errors.Is(err, os.ErrNotExist):
		return nil, errors.New("history database not found")
	case err != nil:
		return nil, errors.New("cannot read recorded history or verify its checkpoints")
	case len(events) == 0:
		return nil, errors.New("recorded run not found")
	}
	t := &Tape{ID: id, Input: events[0].Input, InputHash: inputHash(events[0].Definition)}
	if strings.HasPrefix(events[0].Definition, "sobek:") && t.InputHash == "" {
		return nil, errInvalid
	}
	trace, err := engine.Inspect(events)
	if err != nil {
		return nil, errInvalid
	}
	t.Status = trace.Status
	if t.Status == "passed" {
		t.OutputHash = events[len(events)-1].OutputHash
		if !validDigest(t.OutputHash) {
			return nil, errInvalid
		}
	}
	t.Declarations = make([]engine.Invocation, len(trace.Nodes))
	for i := range trace.Nodes {
		t.Declarations[i] = trace.Nodes[i].Invocation
	}
	t.Calls = make(map[engine.ID]Call, len(trace.Nodes))
	for i := range events {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !t.record(&events[i], trace.Nodes) {
			return nil, errInvalid
		}
	}
	return t, nil
}

// Sobek fingerprints pin depth, bundle, exact input bytes and host profile.
// Only the input must match: editing the program is the point of dev.
func inputHash(definition string) string {
	p := strings.SplitN(definition, ":", 5)
	if len(p) != 5 || p[0] != "sobek" || !validDigest(p[2]) || !validDigest(p[3]) || !validDigest(p[4]) {
		return ""
	}
	depth, err := strconv.Atoi(p[1])
	if err != nil || depth < 0 || depth > engine.MaxChildDepth {
		return ""
	}
	return p[3]
}

func validDigest(s string) bool {
	if len(s) != 2*sha256.Size {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// Inspect validates transitions but need not consume every field when
// projecting public metadata. Don't interpret unvalidated fields as commands.
func validFields(e *engine.Event) bool {
	dispatch := e.Kind == engine.Dispatched || e.Kind == engine.Ready
	if !dispatch && e.Kind != engine.Fired && (len(e.Attempts) != 0 || len(e.Timers) != 0) {
		return false
	}
	if !dispatch && e.Kind != engine.Advanced && e.Kind != engine.Finished && (len(e.Invocations) != 0 || len(e.Settled) != 0) {
		return false
	}
	if e.Kind == engine.Finished {
		return (e.FailureHash != "") == (e.Failure != "") && (e.OutputHash != "") == (e.Failure == "")
	}
	return e.OutputHash == "" && e.FailureHash == "" && (e.Failure == "" || e.Kind == engine.Canceled)
}

func (t *Tape) record(e *engine.Event, nodes []engine.Node) bool {
	if !validFields(e) {
		return false
	}
	var batch []engine.Result
	switch e.Kind {
	case engine.Dispatched, engine.Ready, engine.Advanced:
		if len(t.Turns) != len(t.Deliveries) {
			return false // two orchestration turns without a delivery
		}
		if !t.turn(e, nodes) {
			return false
		}
		if len(e.Reused) == 0 {
			return true
		}
		batch = e.Results
	case engine.Completed, engine.ChildCompleted:
		// Physical failures with a retry deadline never settle a promise.
		batch = slices.DeleteFunc(e.Results, func(r engine.Result) bool { return r.RetryAt != 0 })
		for i := range batch {
			if batch[i].Error == "" && !json.Valid(batch[i].Output) {
				return false
			}
		}
	case engine.Fired:
		if len(e.Attempts) != 0 {
			a := e.Attempts[0]
			return t.Calls[a.Invocation].InputHash == a.InputHash
		}
		batch = []engine.Result{{Invocation: e.Timers[0].Invocation, Output: json.RawMessage("null")}}
	case engine.Signaled:
		batch = []engine.Result{{Invocation: e.Signal.Invocation, Output: signalOutput(e.Signal)}}
	default:
		// In particular, Finished and Canceled can carry drained sibling
		// outcomes. Those were never delivered to the VM.
		return true
	}
	if len(batch) == 0 {
		return true
	}
	if e.Joined {
		// Recovery can extend the previous batch before its continuation.
		i := len(t.Deliveries) - 1
		t.Deliveries[i] = append(t.Deliveries[i], batch...)
		return true
	}
	if len(t.Turns) == len(t.Deliveries) {
		// A continuation that just awaits outstanding work writes no event.
		t.Turns = append(t.Turns, Turn{})
	}
	t.Deliveries = append(t.Deliveries, batch)
	return true
}

func (t *Tape) turn(e *engine.Event, nodes []engine.Node) bool {
	first := len(t.Order)
	for _, a := range e.StepCommands() {
		if a.Number != 1 || !validDigest(a.InputHash) {
			return false
		}
		n := &nodes[a.Invocation-1]
		t.add(Call{Invocation: n.Invocation, InputHash: a.InputHash, Attempts: n.Attempts,
			retry: a.Retry, recovery: a.Recovery, options: a.Options})
	}
	for _, timer := range e.Timers {
		if !t.wait(timer.Invocation, timer.Deadline-e.At, "") {
			return false
		}
	}
	for _, wait := range e.Signals {
		if !t.wait(wait.Invocation, wait.Deadline-e.At, wait.Key) {
			return false
		}
	}
	for _, child := range e.Children {
		if child.ID != engine.ChildID(t.ID, child.Invocation) {
			return false
		}
		t.add(Call{Invocation: t.Declarations[child.Invocation-1], InputHash: child.InputHash})
	}
	requested := len(t.Order) - first
	largest := max(len(e.Attempts)+len(e.Reused), len(e.Timers), len(e.Signals), len(e.Children))
	t.Turns = append(t.Turns, Turn{Declared: len(e.Invocations), Requested: requested, Ambiguous: requested > largest})
	return true
}

func (t *Tape) wait(id engine.ID, delayUs int64, key string) bool {
	if delayUs < 0 || delayUs%1000 != 0 {
		return false
	}
	t.add(Call{Invocation: t.Declarations[id-1], delayMs: delayUs / 1000, key: key})
	return true
}

func (t *Tape) add(c Call) {
	t.Calls[c.ID] = c
	t.Order = append(t.Order, c.ID)
}

// Preserve the signal's original JSON bytes, as engine.deliverSignal does.
func signalOutput(r *engine.SignalResolution) json.RawMessage {
	if r.ReceivedAt == 0 {
		return json.RawMessage(`{"status":"timeout"}`)
	}
	const prefix = `{"status":"received","data":`
	b := make(json.RawMessage, 0, len(prefix)+len(r.Data)+1)
	b = append(b, prefix...)
	b = append(b, r.Data...)
	return append(b, '}')
}
